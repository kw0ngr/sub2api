package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const (
	geminiHeaderWaitTimeout = 60 * time.Second
	geminiHeaderWaitBudget  = 90 * time.Second
	geminiTimeoutBackoff    = 30 * time.Second
	geminiHeaderBudgetKey   = "gemini_header_wait_started"
)

var (
	errGeminiHeaderTimeout      = errors.New("Gemini timed out waiting for upstream response headers")
	errGeminiFirstOutputTimeout = errors.New("Gemini timed out waiting for first usable stream output")
	errGeminiWaitBudget         = errors.New("Gemini upstream wait budget exhausted")
)

type geminiCancelBody struct {
	io.ReadCloser
	cancel              context.CancelFunc
	firstOutputDeadline time.Time
}

// GeminiWaitBudgetExpired 在累计等待耗尽后终止调度，避免逐个选中未实际请求的账号。
func GeminiWaitBudgetExpired(c *gin.Context) bool {
	if c == nil {
		return false
	}
	raw, _ := c.Get(geminiHeaderBudgetKey)
	started, ok := raw.(time.Time)
	if !ok {
		return false
	}
	_, budget := geminiHeaderLimits(c)
	return time.Since(started) >= budget
}

func (body *geminiCancelBody) Close() error {
	defer body.cancel()
	return body.ReadCloser.Close()
}

// 收到响应头即停止本地计时，将剩余时限交给首帧检查，不限制健康流的总时长。
func doGeminiWithHeaderTimeout(upstream HTTPUpstream, req *http.Request, proxy string, account *Account, timeout time.Duration) (*http.Response, error) {
	ctx, cancel := context.WithCancel(req.Context())
	deadline := time.Now().Add(timeout)
	var mu sync.Mutex
	finished, timedOut := false, false
	timer := time.AfterFunc(timeout, func() {
		mu.Lock()
		defer mu.Unlock()
		if !finished {
			timedOut = true
			cancel()
		}
	})
	resp, err := upstream.Do(req.Clone(ctx), proxy, account.ID, account.Concurrency)
	mu.Lock()
	finished = true
	expired := timedOut
	mu.Unlock()
	timer.Stop()
	if expired && req.Context().Err() == nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		cancel()
		return nil, errGeminiHeaderTimeout
	}
	if err != nil {
		cancel()
		return resp, err
	}
	if err := req.Context().Err(); err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		cancel()
		return nil, err
	}
	if resp == nil || resp.Body == nil {
		cancel()
		return resp, err
	}
	resp.Body = &geminiCancelBody{ReadCloser: resp.Body, cancel: cancel, firstOutputDeadline: deadline}
	return resp, nil
}

func (s *OpenAIGatewayService) doOpenAICompatibleUpstream(c *gin.Context, req *http.Request, proxy string, account *Account) (*http.Response, error) {
	if account.Platform != PlatformGemini {
		return s.httpUpstream.Do(req, proxy, account.ID, account.Concurrency)
	}
	wait, budget := geminiHeaderLimits(c)
	if c != nil {
		started, exists := c.Get(geminiHeaderBudgetKey)
		start, ok := started.(time.Time)
		if !exists || !ok {
			start = time.Now()
			c.Set(geminiHeaderBudgetKey, start)
		}
		remaining := budget - time.Since(start)
		if remaining <= 0 {
			return nil, errGeminiWaitBudget
		}
		if remaining < wait {
			wait = remaining
		}
	}
	return doGeminiWithHeaderTimeout(s.httpUpstream, req, proxy, account, wait)
}

func geminiHeaderLimits(c *gin.Context) (time.Duration, time.Duration) {
	if c != nil {
		raw, _ := c.Get(OpsUpstreamRequestBodyKey)
		body, _ := raw.([]byte)
		effort := gjson.GetBytes(body, "reasoning_effort").String()
		if effort == "" {
			effort = gjson.GetBytes(body, "extra_body.google.thinking_config.thinking_level").String()
		}
		if effort == "high" || effort == "xhigh" {
			// Large agent histories need more prefill/thinking time, not a lower effort.
			if len(body) >= 256*1024 {
				return 180 * time.Second, 210 * time.Second
			}
			// High-thinking tool calls can legitimately take over a minute before headers.
			return 90 * time.Second, 120 * time.Second
		}
	}
	return geminiHeaderWaitTimeout, geminiHeaderWaitBudget
}

func (s *OpenAIGatewayService) backoffGeminiTimeout(ctx context.Context, account *Account, model string) {
	if s.accountRepo == nil || model == "" {
		return
	}
	bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), openAIAccountStateUpdateTimeout)
	defer cancel()
	until := time.Now().Add(geminiTimeoutBackoff)
	if old := account.modelRateLimitResetAt(model); old != nil && old.After(until) {
		until = *old
	}
	if err := s.accountRepo.SetModelRateLimit(bg, account.ID, model, until); err != nil {
		slog.Warn("gemini_header_timeout_backoff_failed", "account_id", account.ID, "model", model, "error", err)
		return
	}
	slog.Warn("gemini_header_timeout_model_backoff", "account_id", account.ID, "model", model, "until", until)
}
