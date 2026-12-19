package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type geminiCatalogRepo struct {
	service.AccountRepository
	accounts []service.Account
}

func (r *geminiCatalogRepo) ListSchedulableByGroupIDAndPlatforms(_ context.Context, _ int64, platforms []string) ([]service.Account, error) {
	var result []service.Account
	for _, a := range r.accounts {
		if slices.Contains(platforms, a.Platform) {
			result = append(result, a)
		}
	}
	return result, nil
}

func TestGeminiDeclaredCatalog(t *testing.T) {
	account := func(id int64, mapping map[string]any) service.Account {
		return service.Account{ID: id, Platform: service.PlatformGemini, Type: service.AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "test", "model_mapping": mapping}}
	}
	repo := &geminiCatalogRepo{accounts: []service.Account{
		account(1, map[string]any{"gemini-helium": "gemini-helium", "gemini-3.1-pro-preview": "target"}),
		account(2, map[string]any{"gemini-helium": "gemini-helium", "gemini-4-helium": "gemini-helium", "demo-*": "target"}),
	}}
	upstreamCalls := 0
	upstream := &geminiChatRegressionUpstream{do: func(req *http.Request) (*http.Response, error) {
		upstreamCalls++
		return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"code":403}}`))}, nil
	}}
	h := &GatewayHandler{geminiCompatService: service.NewGeminiMessagesCompatService(repo, nil, nil, nil, nil, nil, upstream, nil, &config.Config{})}
	get := func(model string, status int) gjson.Result {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		groupID := int64(17)
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{GroupID: &groupID, Group: &service.Group{Platform: service.PlatformGemini}})
		c.Request = httptest.NewRequest("GET", "/v1beta/models/"+model, nil)
		if model == "" {
			h.GeminiV1BetaListModels(c)
		} else {
			c.Params = gin.Params{{Key: "model", Value: model}}
			h.GeminiV1BetaGetModel(c)
		}
		require.Equal(t, status, w.Code)
		return gjson.ParseBytes(w.Body.Bytes())
	}
	require.JSONEq(t, `["models/demo-*","models/gemini-3.1-pro-preview","models/gemini-4-helium","models/gemini-helium"]`, get("", 200).Get("models.#.name").Raw)
	for _, id := range []string{"gemini-helium", "gemini-4-helium", "demo-test", "gemini-3.1-pro-preview-customtools"} {
		require.Equal(t, "models/"+id, get(id, 200).Get("name").String())
	}
	get("target", 404)
	ag := account(3, map[string]any{"gemini-mixed": "gemini-mixed", "claude-hidden": "claude-hidden"})
	ag.Platform = service.PlatformAntigravity
	repo.accounts = append(repo.accounts, ag)
	get("gemini-mixed", 404)
	repo.accounts[2].Extra = map[string]any{"mixed_scheduling": true}
	get("gemini-mixed", 200)
	get("claude-hidden", 404)
	require.Zero(t, upstreamCalls)
	repo.accounts = append(repo.accounts, account(4, nil))
	get("", 403)
	get("gemini-helium", 403)
	require.Equal(t, 2, upstreamCalls)
}
