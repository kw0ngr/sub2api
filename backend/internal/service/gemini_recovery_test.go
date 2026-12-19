package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGeminiToolRecoveryGuards(t *testing.T) {
	const base = `{"model":"gemini-4-neon","reasoning_effort":"medium","tools":[{"type":"function","function":{"name":"write_file"}}],"tool_choice":{"type":"function","function":{"name":"write_file"}}}`
	for _, reason := range []string{"SAFETY", "LENGTH", "STOP", "", "NO_CANDIDATES"} {
		require.Equal(t, base, string(recoverGeminiToolRequest([]byte(base), reason)))
	}
	for _, body := range []string{
		strings.Replace(base, "gemini-4-neon", "gemini-helium", 1),
		strings.Replace(base, `"tools":`, `"other":`, 1),
		strings.Replace(base, `"medium"`, `"none"`, 1),
		strings.Replace(base, `"tools":`, `"extra_body":{"google":{"thinking_config":{"thinking_budget":1234}}},"tools":`, 1),
	} {
		require.Equal(t, body, string(recoverGeminiToolRequest([]byte(body), "OTHER")))
	}
	converted := recoverGeminiToolRequest([]byte(base), "MALFORMED_RESPONSE")
	require.JSONEq(t, gjson.Get(base, "tool_choice").Raw, gjson.GetBytes(converted, "tool_choice").Raw)
	require.Equal(t, "medium", gjson.GetBytes(converted, "extra_body.google.thinking_config.thinking_level").String())
	require.Equal(t, converted, recoverGeminiToolRequest(converted, "OTHER"))
}

func TestGeminiIPCooldown(t *testing.T) {
	const blocked = `{"error":{"code":403,"status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"API_KEY_IP_ADDRESS_BLOCKED","domain":"googleapis.com"}]}}`
	for _, tc := range []struct {
		name, body, base string
		extended         bool
	}{
		{"wrapped", "[" + blocked + "]", "https://generativelanguage.googleapis.com/", true},
		{"direct", blocked, "", true},
		{"message", `{"error":{"message":"API_KEY_IP_ADDRESS_BLOCKED"}}`, "", false},
		{"different reason", strings.ReplaceAll(blocked, "IP_ADDRESS", "SERVICE"), "", false},
		{"custom", blocked, "https://example.org", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &Account{ID: 1, Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": tc.base}}
			repo := &grokQuotaAccountRepoStub{account: a}
			s := &RateLimitService{accountRepo: repo}
			s.HandleUpstreamError(t.Context(), a, http.StatusForbidden, nil, []byte(tc.body), "gemini-4-neon")
			require.Zero(t, repo.setErrorCalls)
			require.Zero(t, repo.setSchedulableN)
			if tc.extended {
				require.NotNil(t, repo.tempUnschedUntil)
				require.WithinDuration(t, time.Now().Add(24*time.Hour), *repo.tempUnschedUntil, time.Second)
				require.Contains(t, repo.tempUnschedReason, "API_KEY_IP_ADDRESS_BLOCKED")
			} else if repo.tempUnschedUntil != nil {
				require.Less(t, time.Until(*repo.tempUnschedUntil), 2*time.Hour)
			}
		})
	}
}

func TestGeminiFirstOutputBudget(t *testing.T) {
	for _, mode := range []string{"silent", "thinking", "healthy", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			a := signatureTestAccount()
			repo := &grokQuotaAccountRepoStub{account: a}
			up := &geminiTimeoutUpstream{do: func(req *http.Request) (*http.Response, error) {
				r, w := io.Pipe()
				context.AfterFunc(req.Context(), func() { _ = w.CloseWithError(req.Context().Err()) })
				go func() {
					defer w.Close()
					if mode == "cancel" {
						cancel()
						return
					}
					if mode == "healthy" {
						_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"OK\"}}]}\n\n")
					}
					for range 18 {
						select {
						case <-req.Context().Done():
							return
						case <-time.After(10 * time.Millisecond):
						}
						if mode == "thinking" {
							_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"thinking\"}}]}\n\n")
						}
					}
					_, _ = io.WriteString(w, "data: [DONE]\n\n")
				}()
				return &http.Response{StatusCode: 200, Body: r, Request: req}, nil
			}}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequestWithContext(ctx, "POST", "/v1/chat/completions", nil)
			req := httptest.NewRequestWithContext(ctx, "POST", "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions", nil)
			s := &OpenAIGatewayService{accountRepo: repo, httpUpstream: up}
			start := time.Now()
			resp, err := doGeminiWithHeaderTimeout(up, req, "", a, 70*time.Millisecond)
			if err == nil {
				defer resp.Body.Close()
				err = s.checkChatCompletionUpstream(ctx, c, a, resp, "gemini-4-neon", true)
			}
			require.False(t, c.Writer.Written())
			switch mode {
			case "healthy":
				require.NoError(t, err)
				body, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				require.Contains(t, string(body), "OK")
				require.Contains(t, string(body), "[DONE]")
				require.Zero(t, repo.modelRateLimitN)
			case "cancel":
				require.ErrorIs(t, err, context.Canceled)
				require.Zero(t, repo.modelRateLimitN)
			default:
				var fo *UpstreamFailoverError
				require.ErrorAs(t, err, &fo)
				require.True(t, fo.LocalTimeout)
				require.Equal(t, 504, fo.StatusCode)
				require.Equal(t, "gemini-4-neon", repo.modelRateLimitKey)
				require.Nil(t, repo.tempUnschedUntil)
				require.Less(t, time.Since(start), 160*time.Millisecond)
			}
		})
	}
}
