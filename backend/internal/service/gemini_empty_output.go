package service

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// 原生 Gemini 与 OpenAI 兼容接口可能将思考用量、正文和结束原因拆在不同帧。
type geminiOutputState struct {
	ctx           context.Context
	thought       bool
	finish        string
	sawPayload    bool
	candidates    int
	textBytes     int
	toolCalls     int
	thoughtTokens int
	outputTokens  int
}

func isGemini4Model(model string) bool {
	id := strings.ToLower(lastSegment(strings.TrimSpace(model)))
	return isGeminiHelium(id) || id == "gemini-4" || strings.HasPrefix(id, "gemini-4-") || strings.HasPrefix(id, "gemini-4.")
}

// 返回 true 表示已出现有效产出或其他明确的结束语义，停止检查并原样转发。
func (s *geminiOutputState) observe(data []byte) bool {
	root := gjson.ParseBytes(data)
	if inner := root.Get("response"); inner.IsObject() {
		root = inner
	}
	if len(bytes.TrimSpace(data)) == 0 || (root.IsObject() && strings.TrimSpace(root.Raw[1:]) == "}") {
		return false
	}
	s.sawPayload = true
	if root.Get("error").IsObject() || root.Get("totalTokens").Exists() {
		return true
	}
	if usage := root.Get("usageMetadata"); usage.IsObject() {
		s.thoughtTokens = max(s.thoughtTokens, int(usage.Get("thoughtsTokenCount").Int()))
		s.outputTokens = max(s.outputTokens, int(usage.Get("candidatesTokenCount").Int()))
	} else if usage := root.Get("usage"); usage.IsObject() {
		s.thoughtTokens = max(s.thoughtTokens, int(usage.Get("completion_tokens_details.reasoning_tokens").Int()))
		s.outputTokens = max(s.outputTokens, int(usage.Get("completion_tokens").Int()))
	}
	if root.Get("promptFeedback.blockReason").String() != "" {
		return s.preserve("BLOCKED")
	}
	candidates, choices := root.Get("candidates").Array(), root.Get("choices").Array()
	s.candidates = max(s.candidates, max(len(candidates), len(choices)))
	for _, candidate := range candidates {
		for _, part := range candidate.Get("content.parts").Array() {
			if s.observeTool(part.Get("functionCall")) || part.Get("inlineData.data").String() != "" ||
				part.Get("fileData.fileUri").String() != "" || part.Get("executableCode").IsObject() || part.Get("codeExecutionResult").IsObject() {
				return true
			}
			if part.Get("thought").Bool() {
				s.thought = true
			} else if s.observeText(part.Get("text").String()) {
				return true
			}
		}
		if s.observeFinish(candidate.Get("finishReason").String()) {
			return true
		}
	}
	for _, choice := range choices {
		msg := choice.Get("delta")
		if !msg.IsObject() {
			msg = choice.Get("message")
		}
		// 首帧可能只有调用 ID；等到收到函数名再放行，预读字节会完整回放。
		for _, call := range msg.Get("tool_calls").Array() {
			if s.observeTool(call.Get("function")) || call.Get("custom.name").String() != "" {
				return true
			}
		}
		if s.observeTool(msg.Get("function_call")) ||
			msg.Get("refusal").String() != "" || msg.Get("audio.data").String() != "" || msg.Get("images.0").Exists() {
			return true
		}
		content := msg.Get("content")
		if content.Type == gjson.String && s.observeText(content.Str) {
			return true
		}
		if content.IsArray() {
			for _, part := range content.Array() {
				switch part.Get("type").String() {
				case "thinking", "reasoning":
					s.thought = true
				case "text", "output_text":
					if s.observeText(part.Get("text").String()) {
						return true
					}
				default:
					return true
				}
			}
		}
		if msg.Get("reasoning_content").String() != "" || msg.Get("reasoning").String() != "" {
			s.thought = true
		}
		if s.observeFinish(choice.Get("finish_reason").String()) {
			return true
		}
	}
	return false
}

func (s *geminiOutputState) observeTool(fn gjson.Result) bool {
	if !fn.IsObject() {
		return false
	}
	s.toolCalls++
	return strings.TrimSpace(fn.Get("name").String()) != ""
}

func (s *geminiOutputState) observeText(text string) bool {
	s.textBytes += len(text)
	return strings.TrimSpace(text) != ""
}

func (s *geminiOutputState) observeFinish(reason string) bool {
	reason = strings.ToUpper(strings.TrimSpace(reason))
	switch reason {
	case "", "FINISH_REASON_UNSPECIFIED":
		return false
	case "STOP", "TOOL_CALLS", "FUNCTION_CALL":
		if s.finish == "" {
			s.finish = reason
		}
	case "LENGTH", "MAX_TOKENS":
		return s.preserve(reason)
	default:
		// 兼容接口可能将无效产出包装为 content_filter，不能把真正的安全拦截当作重试。
		reason = strings.TrimSpace(strings.TrimPrefix(reason, "CONTENT_FILTER:"))
		switch reason {
		case "MALFORMED_RESPONSE", "MALFORMED_FUNCTION_CALL", "UNEXPECTED_TOOL_CALL", "TOO_MANY_TOOL_CALLS", "OTHER":
			s.finish = reason
		case "CONTENT_FILTER", "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII":
			return s.preserve(reason)
		default:
			return s.preserve("UNRECOGNIZED")
		}
	}
	return false
}

// 仅记录白名单原因和计数，禁止记录正文、思考、工具参数或原始结束原因。
func (s *geminiOutputState) log(event, reason string) {
	logger.FromContext(s.ctx).Warn(event, zap.String("finish_reason", reason),
		zap.Int("thought_tokens", s.thoughtTokens), zap.Int("output_tokens", s.outputTokens),
		zap.Int("text_bytes", s.textBytes), zap.Int("tool_calls", s.toolCalls),
		zap.Int("candidates", s.candidates))
}

func (s *geminiOutputState) preserve(reason string) bool {
	s.log("gemini_no_output_passthrough", reason)
	return true
}

func (s *geminiOutputState) err() error {
	// 只有在未看到任何有效产出、拒答或限长信号时，才会走到流尾或完整 JSON 的此处。
	reason := s.finish
	if reason == "" {
		reason = "NO_FINISH_REASON"
		if s.candidates == 0 {
			reason = "NO_CANDIDATES"
		}
	}
	message := "Gemini returned " + reason + " with no usable output"
	if s.thought || s.thoughtTokens > 0 {
		message += " (only thinking tokens)"
	}
	s.log("gemini_empty_output", reason)
	return &UpstreamFailoverError{
		GeminiEmptyOutput:      true,
		GeminiEmptyReason:      reason,
		StatusCode:             http.StatusBadGateway,
		ResponseBody:           []byte(`{"error":{"type":"upstream_error","message":"` + message + `"}}`),
		RetryableOnSameAccount: true,
	}
}

func checkGeminiOutput(ctx context.Context, model string, body []byte) error {
	if !isGemini4Model(model) {
		return nil
	}
	state := geminiOutputState{ctx: ctx}
	// 非流式请求也可能收到 SSE；按帧判断，不能把单独的 usage 当作空响应。
	body = bytes.TrimSpace(body)
	if len(body) > 0 && body[0] != '{' && bodyHasSSEFraming(body) {
		for line := range bytes.Lines(body) {
			if done, err := state.observeLine(line); done {
				return err
			}
		}
	} else if state.observe(body) {
		return nil
	}
	return state.err()
}

func (s *geminiOutputState) observeLine(line []byte) (bool, error) {
	data, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok {
		return false, nil
	}
	data = bytes.TrimSpace(data)
	if bytes.Equal(data, []byte("[DONE]")) {
		return true, s.err()
	}
	return s.observe(data), nil
}

func (s *AntigravityGatewayService) checkGeminiStream(model string, resp *http.Response) error {
	var cfg *config.Config
	if s.settingService != nil {
		cfg = s.settingService.cfg
	}
	return checkGeminiStreamOutput(model, resp, cfg)
}

// 在提交下游首帧前检查上游前缀；一旦有正文或工具就立即回放，不等待流结束。
// TeeReader 保留读缓冲区预取的字节，避免重编码 SSE、丢失签名或重复发送首帧。
func checkGeminiStreamOutput(model string, resp *http.Response, cfg *config.Config) error {
	if !isGemini4Model(model) {
		return nil
	}
	var prefix bytes.Buffer
	var ctx context.Context
	if resp.Request != nil {
		ctx = resp.Request.Context()
	}
	return readGeminiStreamPrefix(ctx, resp, cfg, &prefix)
}

func readGeminiStreamPrefix(ctx context.Context, resp *http.Response, cfg *config.Config, prefix *bytes.Buffer) error {
	state := geminiOutputState{ctx: ctx}
	original := resp.Body
	// 只限制尚未确认有可用输出的前缀；超限不能跳过校验并返回空成功。
	limited := &io.LimitedReader{R: original, N: resolveUpstreamResponseReadLimit(cfg) + 1}
	reader := bufio.NewReader(io.TeeReader(limited, prefix))
	// 预读阶段还没进入常规流读取循环，沿用同一上游空闲超时，收到数据后重新计时。
	var timer *time.Timer
	var closed chan struct{}
	var interval time.Duration
	if cfg != nil && cfg.Gateway.StreamDataIntervalTimeout > 0 {
		interval = time.Duration(cfg.Gateway.StreamDataIntervalTimeout) * time.Second
		closed = make(chan struct{})
		timer = time.AfterFunc(interval, func() {
			_ = original.Close()
			close(closed)
		})
	}
	for {
		line, err := reader.ReadBytes('\n')
		if timer != nil && !timer.Stop() {
			<-closed
			return context.DeadlineExceeded
		}
		if err != nil && err != io.EOF {
			return err
		}
		if limited.N == 0 && reader.Buffered() == 0 {
			return ErrUpstreamResponseBodyTooLarge
		}
		if done, failure := state.observeLine(line); done {
			if failure != nil {
				return failure
			}
			break
		}
		if err == io.EOF {
			// 部分上游即使请求流式也只返回一份完整 JSON。
			if raw := bytes.TrimSpace(prefix.Bytes()); !state.sawPayload && bytes.HasPrefix(raw, []byte("{")) && state.observe(raw) {
				break
			}
			return state.err()
		}
		if timer != nil {
			timer.Reset(interval)
		}
	}
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(prefix, original), original}
	return nil
}
