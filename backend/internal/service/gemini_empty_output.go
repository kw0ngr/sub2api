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
	"github.com/tidwall/gjson"
)

// 原生 Gemini 与 OpenAI 兼容接口可能将思考用量、正文和结束原因拆在不同帧。
type geminiOutputState struct {
	thought   bool
	stop      bool
	malformed bool
}

func isGemini4Model(model string) bool {
	id := strings.ToLower(lastSegment(strings.TrimSpace(model)))
	return id == "gemini-4" || strings.HasPrefix(id, "gemini-4-") || strings.HasPrefix(id, "gemini-4.")
}

// 返回 true 表示已出现有效产出或其他明确的结束语义，停止检查并原样转发。
func (s *geminiOutputState) observe(data []byte) bool {
	root := gjson.ParseBytes(data)
	if inner := root.Get("response"); inner.IsObject() {
		root = inner
	}
	if root.Get("promptFeedback.blockReason").String() != "" || root.Get("error").IsObject() {
		return true
	}
	if root.Get("usageMetadata.thoughtsTokenCount").Int() > 0 || root.Get("usage.completion_tokens_details.reasoning_tokens").Int() > 0 {
		s.thought = true
	}
	for _, candidate := range root.Get("candidates").Array() {
		for _, part := range candidate.Get("content.parts").Array() {
			if part.Get("functionCall.name").String() != "" || part.Get("inlineData.data").String() != "" ||
				part.Get("fileData.fileUri").String() != "" || part.Get("executableCode").IsObject() || part.Get("codeExecutionResult").IsObject() {
				return true
			}
			if part.Get("thought").Bool() {
				s.thought = true
			} else if strings.TrimSpace(part.Get("text").String()) != "" {
				return true
			}
		}
		if s.observeFinish(candidate.Get("finishReason").String()) {
			return true
		}
	}
	for _, choice := range root.Get("choices").Array() {
		msg := choice.Get("delta")
		if !msg.IsObject() {
			msg = choice.Get("message")
		}
		if msg.Get("tool_calls.0").Exists() || msg.Get("function_call.name").String() != "" ||
			msg.Get("refusal").String() != "" || msg.Get("audio.data").String() != "" || msg.Get("images.0").Exists() {
			return true
		}
		content := msg.Get("content")
		if content.Type == gjson.String && strings.TrimSpace(content.Str) != "" {
			return true
		}
		if content.IsArray() {
			for _, part := range content.Array() {
				switch part.Get("type").String() {
				case "thinking", "reasoning":
					s.thought = true
				case "text", "output_text":
					if strings.TrimSpace(part.Get("text").String()) != "" {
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

func (s *geminiOutputState) observeFinish(reason string) bool {
	switch strings.ToUpper(strings.TrimSpace(reason)) {
	case "", "FINISH_REASON_UNSPECIFIED":
	case "STOP":
		s.stop = true
	case "MALFORMED_RESPONSE", "CONTENT_FILTER: MALFORMED_RESPONSE", "CONTENT_FILTER:MALFORMED_RESPONSE":
		s.malformed = true
	default:
		// 保留安全拦截、达到长度上限等原有语义。
		return true
	}
	return false
}

func (s *geminiOutputState) err() error {
	if !s.malformed && (!s.stop || !s.thought) {
		return nil
	}
	message := "Gemini returned STOP with only thinking tokens and no usable output"
	if s.malformed {
		message = "Gemini returned MALFORMED_RESPONSE with no usable output"
	}
	return &UpstreamFailoverError{
		StatusCode:             http.StatusBadGateway,
		ResponseBody:           []byte(`{"error":{"type":"upstream_error","message":"` + message + `"}}`),
		RetryableOnSameAccount: true,
	}
}

func checkGeminiOutput(model string, body []byte) error {
	var state geminiOutputState
	if !isGemini4Model(model) || state.observe(body) {
		return nil
	}
	return state.err()
}

func (s *OpenAIGatewayService) checkGeminiChatStream(account *Account, model string, resp *http.Response) error {
	if account == nil || account.Platform != PlatformGemini {
		return nil
	}
	return checkGeminiStreamOutput(model, resp, s.cfg)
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
	var state geminiOutputState
	original := resp.Body
	// 只限制尚未确认有可用输出的前缀；超限不能跳过校验并返回空成功。
	limited := &io.LimitedReader{R: original, N: resolveUpstreamResponseReadLimit(cfg) + 1}
	reader := bufio.NewReader(io.TeeReader(limited, &prefix))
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
		if data, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			data = bytes.TrimSpace(data)
			if bytes.Equal(data, []byte("[DONE]")) {
				break
			}
			if state.observe(data) {
				break
			}
			if failure := state.err(); failure != nil {
				return failure
			}
		}
		if err == io.EOF {
			break
		}
		if timer != nil {
			timer.Reset(interval)
		}
	}
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(&prefix, original), original}
	return nil
}
