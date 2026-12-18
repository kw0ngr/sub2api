package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type geminiChatRegressionUpstream struct {
	service.HTTPUpstream
	do func(*http.Request) (*http.Response, error)
}

func (upstream *geminiChatRegressionUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return upstream.do(req)
}

func geminiRegressionRouter(t *testing.T, do func(*http.Request) (*http.Response, error), platforms ...string) *gin.Engine {
	return geminiRouterWithUpstream(t, &geminiChatRegressionUpstream{do: do}, platforms...)
}

func geminiRouterWithUpstream(t *testing.T, upstream service.HTTPUpstream, platforms ...string) *gin.Engine {
	t.Helper()
	platform := service.PlatformGemini
	baseURL := "https://generativelanguage.googleapis.com"
	if len(platforms) > 0 {
		platform = platforms[0]
		if platform == service.PlatformGrok {
			baseURL = "https://api.x.ai/v1"
		}
	}
	groupID := int64(17)
	repo := &openAIWSFailoverAccountRepo{}
	for i := int64(1); i <= 6; i++ {
		repo.accounts = append(repo.accounts, service.Account{ID: i, Platform: platform,
			Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 1,
			Credentials: map[string]any{"api_key": "test", "base_url": baseURL}})
	}
	cfg := &config.Config{}
	cfg.RunMode = config.RunModeSimple
	cfg.Default.RateMultiplier = 1
	cfg.Gateway.MaxAccountSwitches = 50
	billing := service.NewBillingCacheService(nil, nil, nil, nil, cfg)
	t.Cleanup(billing.Stop)
	gateway := service.NewOpenAIGatewayService(repo, nil, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billing, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil)
	cache := &concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	}
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(cache), billing, &service.APIKeyService{}, nil, nil, cfg)
	key := &service.APIKey{ID: 33, GroupID: &groupID, User: &service.User{ID: 1, Status: service.StatusActive},
		Group: &service.Group{ID: groupID, Platform: platform, Status: service.StatusActive}}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1, Concurrency: 1})
		c.Next()
	})
	router.POST("/v1/chat/completions", h.ChatCompletions)
	router.POST("/v1/responses", h.Responses)
	return router
}

type geminiEmptyUpstream struct {
	service.HTTPUpstream
	ids       []int64
	recoverOn int
}

func (u *geminiEmptyUpstream) Do(_ *http.Request, _ string, id int64, _ int) (*http.Response, error) {
	u.ids = append(u.ids, id)
	data := `{"choices":[{"delta":{"role":"assistant"},"finish_reason":"stop"}],"usage":{"prompt_tokens":80,"completion_tokens":48}}`
	if len(u.ids) == u.recoverOn {
		data = `{"choices":[{"delta":{"content":"answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":80,"completion_tokens":1}}`
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader("data: " + data + "\n\ndata: [DONE]\n\n"))}, nil
}

func TestGemini4EmptyChatRetryBudget(t *testing.T) {
	for _, recoverOn := range []int{0, 2, 3} {
		up := &geminiEmptyUpstream{recoverOn: recoverOn}
		router := geminiRouterWithUpstream(t, up)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
			strings.NewReader(`{"model":"gemini-4-neon","messages":[{"role":"user","content":"hi"}],"stream":true}`)))
		want := recoverOn
		if want == 0 {
			want = 3
		}
		require.Len(t, up.ids, want)
		require.Equal(t, up.ids[0], up.ids[1])
		if want == 3 {
			require.NotEqual(t, up.ids[0], up.ids[2])
		}
		require.NotContains(t, rec.Body.String(), `"completion_tokens":48`)
		if recoverOn == 0 {
			require.Equal(t, http.StatusBadGateway, rec.Code)
		} else {
			require.Equal(t, http.StatusOK, rec.Code)
			require.Contains(t, rec.Body.String(), "answer")
			require.Equal(t, 1, strings.Count(rec.Body.String(), "[DONE]"))
		}
	}
}

func TestGemini4EmptyRetryGuards(t *testing.T) {
	failure := &service.UpstreamFailoverError{StatusCode: 502, RetryableOnSameAccount: true, GeminiEmptyOutput: true}
	require.Equal(t, 0, openAIEffectiveFailoverMaxSwitches(0, failure))
	require.Equal(t, 1, openAIEffectiveFailoverMaxSwitches(50, failure))
	for _, tc := range []string{"committed", "disabled", "cancelled", "real 502", "switched"} {
		t.Run(tc, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			account := &service.Account{ID: 1, Platform: service.PlatformGemini, Type: service.AccountTypeAPIKey}
			switches, calls := 0, 0
			err := *failure
			switch tc {
			case "committed":
				c.String(200, "first")
			case "disabled":
				account.Credentials = map[string]any{"pool_mode": true, "pool_mode_retry_count": 0}
			case "cancelled":
				cancel()
			case "real 502":
				err.GeminiEmptyOutput = false
			case "switched":
				switches = 1
			}
			_, got := forwardWithGeminiEmptyRetry(ctx, c, account, switches, func() (*service.OpenAIForwardResult, error) { calls++; return nil, &err })
			require.Error(t, got)
			require.Equal(t, 1, calls)
		})
	}
}

func TestGemini4NativeEmptyFailoverBound(t *testing.T) {
	fs := NewFailoverState(50, false)
	mock := &mockTempUnscheduler{}
	err := &service.UpstreamFailoverError{StatusCode: 502, RetryableOnSameAccount: true, GeminiEmptyOutput: true}
	require.Equal(t, FailoverContinue, fs.HandleFailoverError(t.Context(), mock, 1, service.PlatformGemini, err))
	require.Zero(t, fs.SwitchCount)
	require.Equal(t, FailoverContinue, fs.HandleFailoverError(t.Context(), mock, 1, service.PlatformGemini, err))
	require.Equal(t, 1, fs.SwitchCount)
	require.Equal(t, FailoverExhausted, fs.HandleFailoverError(t.Context(), mock, 2, service.PlatformGemini, err))
	require.Empty(t, mock.calls)
}

func TestGeminiExpiredToolHistoryUsesFallbackAndForwards(t *testing.T) {
	calls := 0
	router := geminiRegressionRouter(t, func(req *http.Request) (*http.Response, error) {
		calls++
		body, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		require.Contains(t, string(body), `"thought_signature":"skip_thought_signature_validator"`)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`))}, nil
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"gemini-3.8-flash","messages":[{"role":"user","content":"hi"},{"role":"assistant","tool_calls":[{"id":"call_old","type":"function","function":{"name":"lookup","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_old","content":"OK"}]}`))
	router.ServeHTTP(rec, req)
	require.Equal(t, 200, rec.Code)
	require.Contains(t, rec.Body.String(), "OK")
	require.Equal(t, 1, calls)
}

func TestGeminiCanceledClientIsNotReportedAs502(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	router := geminiRegressionRouter(t, func(req *http.Request) (*http.Response, error) {
		cancel()
		<-req.Context().Done()
		return nil, req.Context().Err()
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"gemini-3.8-flash","messages":[{"role":"user","content":"hi"}]}`)).WithContext(ctx)
	router.ServeHTTP(rec, req)
	require.Equal(t, 499, rec.Code)
	require.Empty(t, rec.Body.String())
}

func TestGemini503DoesNotSweepFiftyAccounts(t *testing.T) {
	calls := 0
	router := geminiRegressionRouter(t, func(req *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 503, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"error":{"message":"This model is currently experiencing high demand."}}`))}, nil
	})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"gemini-3.8-flash","messages":[{"role":"user","content":"hi"}]}`)))
	require.Equal(t, 3, calls, "one initial account plus at most two switches")
	require.GreaterOrEqual(t, rec.Code, 400)
}

func TestGeminiGatewayTimeoutDoesNotFabricateUpstreamHTTPStatus(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	(&OpenAIGatewayHandler{}).handleFailoverExhausted(c, &service.UpstreamFailoverError{LocalTimeout: true, StatusCode: 504}, false)
	require.Equal(t, 504, rec.Code)
	_, exists := c.Get(service.OpsUpstreamStatusCodeKey)
	require.False(t, exists)
	require.Equal(t, "upstream_timeout", normalizeOpsErrorType("upstream_timeout", ""))
	require.Equal(t, "network", classifyOpsPhase("upstream_timeout", "", ""))
}

func TestGeminiCancellationIsRecordedAsClientNotProviderFailure(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Set(service.OpsClientCanceledKey, true)
	entry := &service.OpsInsertErrorLogInput{StatusCode: 499, ErrorOwner: "provider", ErrorSource: "upstream_http", IsRetryable: true}
	applyOpsClientCancellation(c, entry)
	require.Equal(t, "client", entry.ErrorOwner)
	require.Equal(t, "client_request", entry.ErrorSource)
	require.Equal(t, "client_canceled", entry.ErrorType)
	require.False(t, entry.IsRetryable)
	require.Nil(t, entry.UpstreamStatusCode)
}
