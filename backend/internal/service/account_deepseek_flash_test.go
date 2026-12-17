package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOfficialDeepSeekFlashAliasesResolveToV41APIModel(t *testing.T) {
	for _, alias := range []string{
		DeepSeekFlash1214Alias, "deepseek-flash", "deepseek-v4.1-flash", "deepseek-v4-flash", "deepseek-v4-flash-vision-exp",
		"deepseek-v4.1-flash-1017", "deepseek-v4.1-flash-1217", "deepseek-v4-flash-0731", "DeepSeek-V4.1-Flash-1214",
		"deepseek-flash-1214", "deepseek-flash-20261214", "deepseek-v4.1-flash-2026-12-14", "ds-4.1-flash", "ds-4.1-flash-1017",
	} {
		for _, baseURL := range []string{"", "https://api.deepseek.com", "https://api.deepseek.com/v1"} {
			a := &Account{Platform: PlatformDeepSeek, Type: AccountTypeAPIKey,
				Credentials: map[string]any{"base_url": baseURL}}
			require.Equal(t, "deepseek-flash", a.GetMappedModel(alias), alias)
			a.Credentials["model_mapping"] = map[string]any{alias: alias}
			model, matched := a.ResolveMappedModel(alias)
			require.True(t, matched)
			require.Equal(t, "deepseek-flash", model)
		}
	}
	a := &Account{Platform: PlatformDeepSeek, Credentials: map[string]any{
		"model_mapping": map[string]any{"deepseek-flash": "deepseek-flash"},
	}}
	require.True(t, a.IsModelSupported("deepseek-v4.1-flash"))
	require.Equal(t, "deepseek-flash", a.GetMappedModel("deepseek-v4.1-flash"))
	require.True(t, a.OffersOfficialDeepSeekFlash1214())
	require.True(t, a.IsModelSupported("deepseek-v4.1-flash-1217"))
	for _, other := range []string{"deepseek-v4-pro", "deepseek-v4.1-flash-other", "deepseek-flash-1", "gemini-3.8-flash", "glm-5.3-flash"} {
		require.False(t, a.IsModelSupported(other))
		require.Equal(t, other, a.GetMappedModel(other))
	}
}

func TestDeepSeekFlashUpgradePreservesCustomProviderAndExplicitTargets(t *testing.T) {
	for _, platform := range []string{PlatformDeepSeek, PlatformOpenAI} {
		a := &Account{Platform: platform, Credentials: map[string]any{
			"base_url":      "https://custom.example/v1",
			"model_mapping": map[string]any{"deepseek-v4-flash": "deepseek-v4.1-flash"},
		}}
		require.Equal(t, "deepseek-v4.1-flash", a.GetMappedModel("deepseek-v4-flash"))
		require.False(t, a.OffersOfficialDeepSeekFlash1214())
		require.Equal(t, DeepSeekFlash1214Alias, a.GetMappedModel(DeepSeekFlash1214Alias))
	}
	a := &Account{Platform: PlatformDeepSeek, Credentials: map[string]any{
		"model_mapping": map[string]any{"deepseek-v4-flash": "custom-flash"},
	}}
	require.Equal(t, "custom-flash", a.GetMappedModel("deepseek-v4-flash"))
	require.Equal(t, "deepseek-v4-pro", a.GetMappedModel("deepseek-v4-pro"))
}

func TestDeepSeekFlash1214ForwardingUsesOfficialModelAndPreservesClientAlias(t *testing.T) {
	const response = `{"id":"chatcmpl_1214","model":"deepseek-flash","choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":1,"prompt_cache_hit_tokens":2}}`
	for _, path := range []string{"/v1/chat/completions", "/v1/responses"} {
		t.Run(path, func(t *testing.T) {
			input := `,"messages":[{"role":"user","content":"hi"}]`
			if path == "/v1/responses" {
				input = `,"input":"hi"`
			}
			body := []byte(`{"model":"` + DeepSeekFlash1214Alias + `"` + input + `}`)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, path, nil)
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(response)),
			}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			account := &Account{Platform: PlatformDeepSeek, Type: AccountTypeAPIKey, Credentials: map[string]any{
				"api_key": "test", "model_mapping": map[string]any{"deepseek-flash": "deepseek-flash"},
			}}
			var result *OpenAIForwardResult
			var err error
			if path == "/v1/responses" {
				result, err = svc.Forward(context.Background(), c, account, body)
			} else {
				result, err = svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "")
			}
			require.NoError(t, err)
			require.Equal(t, "https://api.deepseek.com/chat/completions", upstream.lastReq.URL.String())
			require.Equal(t, "deepseek-flash", gjson.GetBytes(upstream.lastBody, "model").Str)
			require.Equal(t, DeepSeekFlash1214Alias, gjson.Get(rec.Body.String(), "model").Str)
			require.Equal(t, "deepseek-flash", result.UpstreamModel)
			require.Equal(t, 2, result.Usage.CacheReadInputTokens)
		})
	}
}

func TestCustomDeepSeekOpenAIBaseDoesNotDuplicateAnthropicV1(t *testing.T) {
	a := &Account{Platform: PlatformDeepSeek, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"base_url": "https://custom.example/v1"}}
	require.Equal(t, "https://custom.example", anthropicCompatibleBaseURLForAccount(a))
	a.Credentials["base_url"] = "https://api.deepseek.com/v1"
	require.Equal(t, "https://api.deepseek.com/anthropic", anthropicCompatibleBaseURLForAccount(a))
}
