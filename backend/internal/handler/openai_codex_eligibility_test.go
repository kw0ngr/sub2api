package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type codexAccountRepo struct{ *openAIWSFailoverAccountRepo }

func (r *codexAccountRepo) SetModelRateLimit(_ context.Context, id int64, scope string, until time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.accounts {
		if r.accounts[i].ID == id {
			r.accounts[i].Extra = map[string]any{"model_rate_limits": map[string]any{scope: map[string]any{
				"rate_limit_reset_at": until.Format(time.RFC3339),
			}}}
		}
	}
	return nil
}

type codexPromoUpstream struct {
	service.HTTPUpstream
	hits []int64
}

func (u *codexPromoUpstream) Do(_ *http.Request, _ string, id int64, _ int) (*http.Response, error) {
	u.hits = append(u.hits, id)
	body := `{"error":{"code":"invalid_request_error","message":"ordinary request error"}}`
	if len(u.hits) == 1 {
		body = `{"error":{"code":"codex_byok_restricted_by_api_credit_promo","message":"restricted"}}`
	}
	return &http.Response{StatusCode: 400, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestOpenAICodexResponsesSwitchOnlyForPromo(t *testing.T) {
	repo := &codexAccountRepo{&openAIWSFailoverAccountRepo{}}
	for i := 1; i <= 2; i++ {
		repo.accounts = append(repo.accounts, service.Account{
			ID: int64(i), Type: service.AccountTypeAPIKey, Platform: service.PlatformOpenAI,
			Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: i,
			Credentials: map[string]any{"api_key": "test"},
		})
	}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Gateway.MaxAccountSwitches = 3
	upstream := &codexPromoUpstream{}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, cfg)
	t.Cleanup(billing.Stop)
	gateway := service.NewOpenAIGatewayService(repo, nil, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), service.NewRateLimitService(repo, nil, cfg, nil, nil), billing,
		upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil)
	cache := &concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	}
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(cache), billing, &service.APIKeyService{}, nil, nil, cfg)
	for range 2 {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		groupID := int64(11)
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 1, GroupID: &groupID,
			User:  &service.User{ID: 1, Status: service.StatusActive},
			Group: &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive}})
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1, Concurrency: 1})
		c.Request = httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"gpt-6.3-astra","stream":true,"input":"hi"}`))
		c.Request.Header.Set("User-Agent", "codex_cli_rs/1.0")
		c.Request.Header.Set("Content-Type", "application/json")
		h.Responses(c)
		require.Equal(t, 400, w.Code)
		require.NotContains(t, w.Body.String(), "codex_byok_restricted")
	}
	require.Len(t, upstream.hits, 3)
	require.NotEqual(t, upstream.hits[0], upstream.hits[1])
	require.Equal(t, upstream.hits[1], upstream.hits[2])
}
