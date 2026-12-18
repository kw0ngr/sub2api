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
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGemini4EmptyOutputFailover(t *testing.T) {
	for _, path := range []string{"/v1beta/models/client:generateContent", "/v1/messages", "/v1/chat/completions", "/v1/responses"} {
		for _, stream := range []bool{false, true} {
			for _, reason := range []string{"STOP", "MALFORMED_RESPONSE"} {
				t.Run(fmt.Sprintf("%s/%t/%s", path, stream, reason), func(t *testing.T) {
					account := &Account{ID: 1, Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: map[string]any{
						"api_key": "test", "model_mapping": map[string]any{"client": "gemini-4-argon"},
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
		{"chat thought part", `{"choices":[{"finish_reason":"stop","message":{"content":[{"type":"thinking","thinking":"plan"},{"type":"text","text":""}]}}]}`, true},
		{"safety", `{"candidates":[{"finishReason":"SAFETY"}],"usageMetadata":{"thoughtsTokenCount":7}}`, false},
		{"blocked", `{"promptFeedback":{"blockReason":"SAFETY"},"candidates":[{"finishReason":"MALFORMED_RESPONSE"}]}`, false},
		{"limit", `{"candidates":[{"finishReason":"MAX_TOKENS"}],"usageMetadata":{"thoughtsTokenCount":7}}`, false},
		{"ordinary stop", `{"candidates":[{"finishReason":"STOP"}]}`, false},
		{"nonempty candidate", `{"candidates":[{"finishReason":"MALFORMED_RESPONSE"},{"content":{"parts":[{"text":"answer"}]}}]}`, false},
		{"image", `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"inlineData":{"data":"AQ=="}}]}}],"usageMetadata":{"thoughtsTokenCount":7}}`, false},
		{"tool", `{"candidates":[{"finishReason":"MALFORMED_RESPONSE","content":{"parts":[{"functionCall":{"name":"read_file","args":{}}}]}}]}`, false},
		{"chat refusal", `{"choices":[{"finish_reason":"stop","message":{"reasoning":"plan","refusal":"refusal"}}]}`, false},
		{"chat length", `{"choices":[{"finish_reason":"length","message":{"reasoning":"plan"}}]}`, false},
		{"chat safety", `{"choices":[{"finish_reason":"content_filter: SAFETY","message":{"reasoning":"plan"}}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.fail, checkGeminiOutput("models/gemini-4-carbon", []byte(tc.body)) != nil)
			require.NoError(t, checkGeminiOutput("gemini-3.8-flash", []byte(tc.body)))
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
