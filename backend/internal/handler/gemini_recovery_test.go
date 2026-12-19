package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type geminiRecoveryUpstream struct {
	service.HTTPUpstream
	ids    []int64
	bodies [][]byte
	failAt int
	reason string
}

func TestGeminiMixedNativeFailuresStayBounded(t *testing.T) {
	fs := NewFailoverState(50, false)
	mock := &mockTempUnscheduler{}
	empty := &service.UpstreamFailoverError{StatusCode: 502, GeminiEmptyOutput: true, RetryableOnSameAccount: true}
	busy := &service.UpstreamFailoverError{StatusCode: 503, RetryableOnSameAccount: true}
	require.Equal(t, FailoverContinue, fs.HandleFailoverError(t.Context(), mock, 1, service.PlatformGemini, empty))
	require.Equal(t, FailoverContinue, fs.HandleFailoverError(t.Context(), mock, 1, service.PlatformGemini, busy))
	require.Equal(t, FailoverExhausted, fs.HandleFailoverError(t.Context(), mock, 2, service.PlatformGemini, busy))
	require.Equal(t, FailoverExhausted, fs.HandleSelectionExhausted(t.Context()))
	require.Empty(t, mock.calls)
}

func (u *geminiRecoveryUpstream) Do(req *http.Request, _ string, id int64, _ int) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	u.ids = append(u.ids, id)
	u.bodies = append(u.bodies, body)
	if len(u.ids) == u.failAt {
		return &http.Response{StatusCode: 429, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"quota exceeded"}}`))}, nil
	}
	payload := `{"choices":[{"delta":{},"finish_reason":"content_filter: ` + u.reason + `"}],"usage":{"completion_tokens":0}}`
	if u.failAt == 0 && gjson.GetBytes(body, "extra_body.google.thinking_config.thinking_level").String() == "high" {
		payload = `{"choices":[{"delta":{"content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: " + payload + "\n\ndata: [DONE]\n\n"))}, nil
}

func TestGeminiToolRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		failAt       int
	}{
		{"other", "OTHER", 0}, {"malformed", "MALFORMED_RESPONSE", 0}, {"quota after switch", "OTHER", 3}, {"quota on retry", "OTHER", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := &geminiRecoveryUpstream{reason: tc.reason, failAt: tc.failAt}
			r := geminiRouterWithUpstream(t, u)
			rec := httptest.NewRecorder()
			const body = `{"model":"gemini-4-hydrogen","stream":true,"reasoning_effort":"high","messages":[{"role":"user","content":"test"},{"role":"assistant","tool_calls":[{"type":"function","id":"1","function":{"name":"read_file","arguments":"{}"},"extra_content":{"google":{"thought_signature":"sig"}}}]},{"role":"tool","tool_call_id":"1","content":"ok"},{"role":"user","content":"next"}],"tools":[{"type":"function","function":{"name":"read_file","parameters":{"type":"object"}}}]}`
			r.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body)))
			if tc.failAt == 0 {
				require.Equal(t, 200, rec.Code)
				require.Len(t, u.ids, 2)
				require.Contains(t, rec.Body.String(), "OK")
				require.Equal(t, 1, strings.Count(rec.Body.String(), "[DONE]"))
			} else {
				require.Len(t, u.ids, 3)
				require.NotEqual(t, u.ids[1], u.ids[2])
				require.GreaterOrEqual(t, rec.Code, 400)
			}
			require.Equal(t, u.ids[0], u.ids[1])
			require.Equal(t, "high", gjson.GetBytes(u.bodies[0], "reasoning_effort").String())
			require.False(t, gjson.GetBytes(u.bodies[1], "reasoning_effort").Exists())
			require.Equal(t, "high", gjson.GetBytes(u.bodies[1], "extra_body.google.thinking_config.thinking_level").String())
			require.Equal(t, "auto", gjson.GetBytes(u.bodies[1], "tool_choice").String())
			for _, path := range []string{"messages", "tools", "model", "stream"} {
				require.JSONEq(t, gjson.Get(body, path).Raw, gjson.GetBytes(u.bodies[1], path).Raw)
			}
		})
	}
}
