package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestGemini4EmptyOutputFailover(t *testing.T) {
	for _, model := range []string{"gemini-4-argon", "gemini-helium", "gemini-4-helium"} {
		t.Run(model, func(t *testing.T) { testGeminiEmptyOutputFailover(t, model) })
	}
}

func testGeminiEmptyOutputFailover(t *testing.T, model string) {
	for _, path := range []string{"/v1beta/models/client:generateContent", "/v1/messages", "/v1/chat/completions", "/v1/responses"} {
		for _, stream := range []bool{false, true} {
			for _, reason := range []string{"STOP", "MALFORMED_RESPONSE", "MALFORMED_FUNCTION_CALL", "UNEXPECTED_TOOL_CALL", "TOO_MANY_TOOL_CALLS"} {
				t.Run(fmt.Sprintf("%s/%t/%s", path, stream, reason), func(t *testing.T) {
					account := &Account{ID: 1, Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: map[string]any{
						"api_key": "test", "model_mapping": map[string]any{"client": model},
					}}
					chat := path == "/v1/chat/completions" || path == "/v1/responses"
					payload := `{"candidates":[{"content":{"role":"model","parts":[{"text":"","thoughtSignature":"sig"}]},"finishReason":"` + reason + `"}],"usageMetadata":{"thoughtsTokenCount":12,"candidatesTokenCount":0}}`
					if chat {
						payload = `{"choices":[{"message":{"role":"assistant","content":null},"finish_reason":"` + strings.ToLower(reason) + `"}],"usage":{"completion_tokens":12,"completion_tokens_details":{"reasoning_tokens":12}}}`
					}
					contentType := "application/json"
					if stream {
						contentType = "text/event-stream"
						payload = "data: " + `{"candidates":[{"content":{"parts":[{"thought":true,"text":"thinking"}]}}]}` + "\n\ndata: " + payload + "\n\n"
						if chat {
							payload = "data: " + `{"choices":[{"delta":{"role":"assistant"}}]}` + "\n\ndata: " +
								`{"choices":[{"delta":{},"finish_reason":"` + strings.ToLower(reason) + `"}]}` + "\n\ndata: " +
								`{"choices":[],"usage":{"completion_tokens":12,"completion_tokens_details":{"reasoning_tokens":12}}}` + "\n\ndata: [DONE]\n\n"
						}
					}
					resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(strings.NewReader(payload))}
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, path, nil)
					ctx := context.Background()
					body := []byte(fmt.Sprintf(`{"model":"client","max_tokens":100,"stream":%t,"messages":[{"role":"user","content":"hi"}]}`, stream))
					var err error
					if chat {
						svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: &httpUpstreamRecorder{resp: resp}}
						if path == "/v1/responses" {
							body = []byte(fmt.Sprintf(`{"model":"client","input":"hi","stream":%t}`, stream))
							_, err = svc.Forward(ctx, c, account, body)
						} else {
							_, err = svc.ForwardAsChatCompletions(ctx, c, account, body, "", "")
						}
					} else {
						svc := &GeminiMessagesCompatService{cfg: &config.Config{}, httpUpstream: &geminiCompatHTTPUpstreamStub{response: resp}}
						if path == "/v1/messages" {
							_, err = svc.Forward(ctx, c, account, body)
						} else {
							action := "generateContent"
							if stream {
								action = "streamGenerateContent"
							}
							_, err = svc.ForwardNative(ctx, c, account, "client", action, stream, []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
						}
					}
					var failover *UpstreamFailoverError
					require.ErrorAs(t, err, &failover)
					require.Equal(t, http.StatusBadGateway, failover.StatusCode)
					require.True(t, failover.RetryableOnSameAccount)
					require.True(t, failover.GeminiEmptyOutput)
					require.Contains(t, string(failover.ResponseBody), reason)
					require.False(t, c.Writer.Written())
					require.Empty(t, rec.Body.String())
				})
			}
		}
	}
}

func TestGemini4OutputClassification(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		fail bool
	}{
		{"hidden thoughts", `{"candidates":[{"finishReason":"STOP"}],"usageMetadata":{"thoughtsTokenCount":7}}`, true},
		{"thought part", `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"thought":true,"text":"plan"},{"text":"  "}]}}]}`, true},
		{"wrapped signature", `{"response":{"candidates":[{"finishReason":"MALFORMED_RESPONSE","content":{"parts":[{"thoughtSignature":"sig"}]}}]}}`, true},
		{"chat reasoning", `{"choices":[{"finish_reason":"stop","message":{"reasoning_content":"plan","content":" "}}]}`, true},
		{"chat filter malformed", `{"choices":[{"finish_reason":"content_filter: MALFORMED_RESPONSE","message":{}}]}`, true},
		{"chat invalid tool", `{"choices":[{"finish_reason":"content_filter:  malformed_function_call","message":{}}]}`, true},
		{"no choices", `{"choices":[],"usage":{"prompt_tokens":0,"completion_tokens":0}}`, true},
		{"empty body", ` `, true},
		{"empty envelope", `{"response":{}}`, true},
		{"provider error", `{"error":{"code":429}}`, false},
		{"count tokens", `{"totalTokens":23}`, false},
		{"no candidates", `{"response":{"candidates":[],"usageMetadata":{"thoughtsTokenCount":3}}}`, true},
		{"empty blocked", `{"candidates":[],"promptFeedback":{"blockReason":"SAFETY"}}`, false},
		{"valid zero usage", `{"choices":[{"message":{"content":"OK"}}],"usage":{"prompt_tokens":0,"completion_tokens":0}}`, false},
		{"tool before failure", `{"choices":[{"message":{"tool_calls":[{"function":{"name":"fetch"}}]},"finish_reason":"unexpected_tool_call"}]}`, false},
		{"filter is not stop", `{"choices":[{"finish_reason":"content_filter: STOP","message":{"reasoning":"plan"}}]}`, false},
		{"chat thought part", `{"choices":[{"finish_reason":"stop","message":{"content":[{"type":"thinking","thinking":"plan"},{"type":"text","text":""}]}}]}`, true},
		{"safety", `{"candidates":[{"finishReason":"SAFETY"}],"usageMetadata":{"thoughtsTokenCount":7}}`, false},
		{"blocked", `{"promptFeedback":{"blockReason":"SAFETY"},"candidates":[{"finishReason":"MALFORMED_RESPONSE"}]}`, false},
		{"limit", `{"candidates":[{"finishReason":"MAX_TOKENS"}],"usageMetadata":{"thoughtsTokenCount":7}}`, false},
		{"bare empty stop", `{"candidates":[{"finishReason":"STOP"}]}`, true},
		{"unclassified completion tokens", `{"choices":[{"finish_reason":"stop","message":{"content":null}}],"usage":{"completion_tokens":48}}`, true},
		{"usage only", `{"usage":{"completion_tokens":48}}`, true},
		{"native usage only", `{"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2}}`, true},
		{"empty role", `{"choices":[{"message":{"role":"assistant"}}]}`, true},
		{"unnamed tool", `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"id":"x","function":{"arguments":"{}"}}]}}]}`, true},
		{"tool finish only", `{"choices":[{"finish_reason":"function_call","message":{}}]}`, true},
		{"other empty", `{"choices":[{"finish_reason":"content_filter: OTHER","message":{}}]}`, true},
		{"valid old tool", `{"choices":[{"finish_reason":"function_call","message":{"function_call":{"name":"ok"}}}]}`, false},
		{"ordinary answer", `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"ok"}]}}]}`, false},
		{"filter", `{"choices":[{"finish_reason":"content_filter","message":{}}]}`, false},
		{"audio", `{"choices":[{"finish_reason":"stop","message":{"audio":{"data":"audio"}}}]}`, false},
		{"nonempty candidate", `{"candidates":[{"finishReason":"MALFORMED_RESPONSE"},{"content":{"parts":[{"text":"answer"}]}}]}`, false},
		{"image", `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"inlineData":{"data":"AQ=="}}]}}],"usageMetadata":{"thoughtsTokenCount":7}}`, false},
		{"tool", `{"candidates":[{"finishReason":"MALFORMED_RESPONSE","content":{"parts":[{"functionCall":{"name":"read_file","args":{}}}]}}]}`, false},
		{"chat refusal", `{"choices":[{"finish_reason":"stop","message":{"reasoning":"plan","refusal":"refusal"}}]}`, false},
		{"chat length", `{"choices":[{"finish_reason":"length","message":{"reasoning":"plan"}}]}`, false},
		{"chat safety", `{"choices":[{"finish_reason":"content_filter: SAFETY","message":{"reasoning":"plan"}}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.fail, checkGeminiOutput(t.Context(), "models/gemini-4-carbon", []byte(tc.body)) != nil)
			require.NoError(t, checkGeminiOutput(t.Context(), "gemini-3.8-flash", []byte(tc.body)))
		})
	}
}

func TestGemini4EmptyOutputDiagnostics(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	ctx := logger.IntoContext(t.Context(), zap.New(core).With(zap.String("request_id", "trace")))
	stream := `data: {"choices":[{"delta":{"reasoning_content":"private-reasoning","tool_calls":[{"function":{"arguments":"private-args"}}]},"finish_reason":"stop"}]}`
	stream += "\n\ndata: " + `{"choices":[],"usage":{"completion_tokens":48,"completion_tokens_details":{"reasoning_tokens":43}}}` + "\n\ndata: [DONE]\n\n"
	require.Error(t, checkGeminiOutput(ctx, "gemini-4-neon", []byte(stream)))
	require.NoError(t, checkGeminiOutput(ctx, "gemini-4-neon", []byte(`{"choices":[{"finish_reason":"content_filter: private-string"}]}`)))
	require.Equal(t, 2, logs.Len())
	entry := logs.All()[0]
	require.Equal(t, "gemini_empty_output", entry.Message)
	require.Equal(t, map[string]any{"request_id": "trace", "finish_reason": "STOP", "output_tokens": int64(48), "thought_tokens": int64(43), "text_bytes": int64(0), "tool_calls": int64(1), "candidates": int64(1)}, entry.ContextMap())
	require.Equal(t, "UNRECOGNIZED", logs.All()[1].ContextMap()["finish_reason"])
	require.NotContains(t, fmt.Sprint(logs.All()), "private-")
}

func TestGemini4StreamEmptyOrLateChoice(t *testing.T) {
	const usage = "data: {\"choices\":[],\"usage\":{\"completion_tokens\":0}}\n\n"
	const answer = "data: {\"choices\":[{\"index\":1,\"delta\":{\"content\":\"OK\"}}]}\n\n"
	const invalid = "data: {\"choices\":[{\"index\":0,\"finish_reason\":\"malformed_response\"}]}\n\n"
	const thinking = "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"plan\"}}]}\n\n"
	const done = "data: [DONE]\n\n"
	const stop = "data: {\"choices\":[{\"finish_reason\":\"stop\"}]}\n\n"
	const role = "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n"
	const placeholder = "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call\"}]}}]}\n\n"
	const name = "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"name\":\"read_file\"}}]}}]}\n\n"
	const tokens = "data: {\"choices\":[],\"usage\":{\"completion_tokens\":48}}\n\n"
	for _, stream := range []string{done, usage + done, thinking + done, thinking, stop + usage + done, role + stop + tokens + done, placeholder + tokens + done, role + tokens} {
		resp := &http.Response{Body: io.NopCloser(strings.NewReader(stream))}
		var failure *UpstreamFailoverError
		require.ErrorAs(t, checkGeminiStreamOutput("gemini-4-neon", resp, nil), &failure)
	}
	for _, stream := range []string{usage + answer + done, invalid + answer + usage + done, role + placeholder + name + stop + tokens + done} {
		resp := &http.Response{Body: io.NopCloser(strings.NewReader(stream))}
		require.NoError(t, checkGeminiStreamOutput("gemini-4-neon", resp, nil))
		got, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, stream, string(got))
	}
}

func TestGemini4ChatPreflight(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stream bool
		frame  string
		status int
	}{
		{"buffered SSE", false, `{"choices":[{"finish_reason":"malformed_response"}]}`, 502},
		{"short stream", true, `{"choices":[{"finish_reason":"malformed_response"}]}`, 502},
		{"rate limit", true, `{"id":"chatcmpl-freeblock-test","choices":[{"delta":{"content":"blocked"}}]}`, 429},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := "data: " + tc.frame + "\n\ndata: [DONE]\n\n"
			resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(data))}
			if tc.stream {
				body := newOpenAIChatBlockingReadCloser([]byte(data))
				resp.Body = body
				timer := time.AfterFunc(2*time.Second, func() { _ = body.Close() })
				defer timer.Stop()
			}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: &httpUpstreamRecorder{resp: resp}}
			account := &Account{ID: 1, Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "test"}}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			req := fmt.Sprintf(`{"model":"gemini-4-neon","stream":%t,"messages":[{"role":"user","content":"hi"}]}`, tc.stream)
			start := time.Now()
			_, err := svc.ForwardAsChatCompletions(context.Background(), c, account, []byte(req), "", "")
			require.Less(t, time.Since(start), time.Second)
			var failure *UpstreamFailoverError
			require.ErrorAs(t, err, &failure)
			require.Equal(t, tc.status, failure.StatusCode)
			require.False(t, c.Writer.Written())
		})
	}
}

func TestGemini4StreamPreservesVisibleOutput(t *testing.T) {
	for _, chunk := range []string{
		`{"response":{"candidates":[{"content":{"parts":[{"text":"OK"}]}}]}}`,
		`{"choices":[{"delta":{"tool_calls":[{"id":"call_1","function":{"name":"write_file"},"extra_content":{"google":{"thought_signature":"sig"}}}]}}]}`,
	} {
		stream := ": ping\r\n\r\ndata: " + chunk + "\r\n\r\ndata: " + `{"choices":[{"finish_reason":"malformed_response"}]}` + "\n\ndata: [DONE]\n\n"
		resp := &http.Response{Body: io.NopCloser(strings.NewReader(stream))}
		require.NoError(t, checkGeminiStreamOutput("gemini-4-argon", resp, nil))
		got, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, stream, string(got))
	}
}

func TestGemini4MessagesThoughtBeforeAnswer(t *testing.T) {
	first := `{"response":{"candidates":[{"content":{"parts":[{"thought":true,"text":"hidden plan"}]}}]}}`
	last := `{"response":{"candidates":[{"content":{"parts":[{"text":"answer"}]},"finishReason":"STOP"}],"usageMetadata":{"thoughtsTokenCount":7,"candidatesTokenCount":1}}}`
	stream := "data: " + first + "\n\ndata: " + last + "\n\n"
	svc := &GeminiMessagesCompatService{}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	resp := &http.Response{Body: io.NopCloser(strings.NewReader(stream))}
	require.NoError(t, checkGeminiStreamOutput("gemini-4-hydrogen", resp, nil))
	result, err := svc.handleStreamingResponse(c, resp, time.Now(), "gemini-4-hydrogen")
	require.NoError(t, err)
	require.Equal(t, 8, result.usage.OutputTokens)
	require.NotContains(t, rec.Body.String(), "hidden plan")
	require.Contains(t, rec.Body.String(), `"text":"answer"`)
	require.Equal(t, 1, strings.Count(rec.Body.String(), "event: message_stop"))
	collected, usage, err := collectGeminiSSE(strings.NewReader(stream), true)
	require.NoError(t, err)
	require.Equal(t, 8, usage.OutputTokens)
	require.Equal(t, "answer", extractGeminiParts(collected)[0]["text"])
}

func TestGemini4StreamFirstAnswerAndTimeout(t *testing.T) {
	cfg := &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: 1}}
	const first = "data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\n"
	body := newOpenAIChatBlockingReadCloser([]byte(first))
	resp := &http.Response{Body: body}
	defer body.Close()
	require.NoError(t, checkGeminiStreamOutput("gemini-4-neon", resp, cfg))
	got := make([]byte, len(first))
	_, err := io.ReadFull(resp.Body, got)
	require.NoError(t, err)
	require.Equal(t, first, string(got))
	require.NoError(t, resp.Body.Close())
	resp.Body = newOpenAIChatBlockingReadCloser([]byte(": ping\n\n"))
	require.ErrorIs(t, checkGeminiStreamOutput("gemini-4-neon", resp, cfg), context.DeadlineExceeded)
}

func TestGemini4StreamLongThinkingPrefix(t *testing.T) {
	const stop = "data: {\"choices\":[{\"finish_reason\":\"stop\"}]}\n\n"
	const answer = "data: {\"choices\":[{\"delta\":{\"content\":\"OK\"}}]}\n\n"
	thinking := strings.Repeat(`data: {"choices":[{"delta":{"reasoning_content":"`+strings.Repeat("x", 1024)+`"}}]}`+"\n\n", 1024)
	resp := &http.Response{Body: io.NopCloser(strings.NewReader(thinking + stop))}
	var failover *UpstreamFailoverError
	require.ErrorAs(t, checkGeminiStreamOutput("gemini-4-argon", resp, nil), &failover)

	stream := thinking + answer + stop
	cfg := &config.Config{}
	// 首个可见 data 行结束即停止预读，后面的 SSE 分隔空行不计入前缀。
	firstLineEnd := len(thinking) + strings.IndexByte(answer, '\n') + 1
	cfg.Gateway.UpstreamResponseReadMaxBytes = int64(firstLineEnd - 1)
	resp.Body = io.NopCloser(strings.NewReader(stream))
	require.ErrorIs(t, checkGeminiStreamOutput("gemini-4-argon", resp, cfg), ErrUpstreamResponseBodyTooLarge)
	cfg.Gateway.UpstreamResponseReadMaxBytes++
	resp.Body = io.NopCloser(strings.NewReader(stream))
	require.NoError(t, checkGeminiStreamOutput("gemini-4-argon", resp, cfg))
	got, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, stream, string(got))
}
