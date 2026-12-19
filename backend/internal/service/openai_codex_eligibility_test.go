package service

import (
	"context"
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

type codexEligibilityRepo struct {
	AccountRepository
	scope string
	until time.Time
}

func (r *codexEligibilityRepo) SetModelRateLimit(_ context.Context, _ int64, scope string, until time.Time) error {
	r.scope, r.until = scope, until
	return nil
}

func TestOpenAICodexPromoRestriction(t *testing.T) {
	const body = `{"model":"gpt-6.3-astra","input":"hi","stream":true}`
	const rejection = `{"error":{"code":"codex_byok_restricted_by_api_credit_promo","type":"invalid_request_error"}}`
	for _, tc := range []struct {
		name, payload string
		status        int
		retry         bool
	}{
		{"promo", rejection, 400, true},
		{"ordinary", `{"error":{"code":"invalid_request_error","message":"codex_byok_restricted_by_api_credit_promo"}}`, 400, false},
		{"failed", "data: {\"type\":\"response.failed\",\"response\":" + rejection + "}\n\n", 200, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))
			c.Request.Header.Set("User-Agent", "codex_cli_rs/1.0")
			repo := &codexEligibilityRepo{}
			up := &httpUpstreamRecorder{resp: &http.Response{StatusCode: tc.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(tc.payload))}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, accountRepo: repo, httpUpstream: up}
			a := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "test"}}
			_, err := svc.Forward(c.Request.Context(), c, a, []byte(body))
			var fail *UpstreamFailoverError
			if !tc.retry {
				require.NotErrorAs(t, err, &fail)
				require.Empty(t, repo.scope)
				require.Equal(t, 400, rec.Code)
				return
			}
			require.ErrorAs(t, err, &fail)
			require.False(t, fail.RetryableOnSameAccount)
			require.False(t, c.Writer.Written())
			require.Equal(t, "codex_byok", repo.scope)
			require.WithinDuration(t, time.Now().Add(6*time.Hour), repo.until, time.Second)
		})
	}
}

func TestOpenAICodexEligibility(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	c.Request.Header.Set("Originator", "codex_cli_rs")
	plain := context.Background()
	codex := WithOpenAICodexClient(plain, c)
	a := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true}
	scheduler := &defaultOpenAIAccountScheduler{}
	for _, tc := range []struct {
		ctx     context.Context
		expires time.Duration
		allowed bool
	}{
		{plain, time.Hour, true},
		{codex, time.Hour, false},
		{codex, -time.Minute, true},
	} {
		a.Extra = map[string]any{"model_rate_limits": map[string]any{"codex_byok": map[string]any{
			"rate_limit_reset_at": time.Now().Add(tc.expires).Format(time.RFC3339),
		}}}
		for _, model := range []string{"gpt-6.3-astra", "gpt-6.2-sol"} {
			require.Equal(t, tc.allowed, isSchedulableOpenAICompatibleAccountForRequest(tc.ctx, a, PlatformOpenAI, model))
			require.Equal(t, tc.allowed, scheduler.isAccountRequestCompatible(tc.ctx, a, OpenAIAccountScheduleRequest{RequestedModel: model}))
		}
	}
}

func TestOpenAICodexEligibilityGuardrails(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	repo := &codexEligibilityRepo{}
	s := &OpenAIGatewayService{accountRepo: repo}
	a := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	body := []byte(`{"error":{"code":"codex_byok_restricted_by_api_credit_promo"}}`)
	check := func() { require.Nil(t, s.codexPromoFailover(context.Background(), c, a, 400, body)) }
	check()
	c.Request.Header.Set("User-Agent", "codex_cli_rs/1.0")
	a.Credentials = map[string]any{"base_url": "https://example.org"}
	check()
	a.Credentials = nil
	a.Type = AccountTypeOAuth
	check()
	require.Empty(t, repo.scope)
	a.Type = AccountTypeAPIKey
	c.Writer.WriteHeaderNow()
	check()
	require.Equal(t, "codex_byok", repo.scope)
}
