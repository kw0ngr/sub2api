package service

import (
	"context"
	"net/http"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const (
	codexBYOKScope = "codex_byok"
	codexPromoCode = "codex_byok_restricted_by_api_credit_promo"
)

type codexClientKey struct{}

func isCodexClient(c *gin.Context) bool {
	return c != nil && c.Request != nil && openai.IsCodexOfficialClientByHeaders(c.GetHeader("User-Agent"), c.GetHeader("originator"))
}

// WithOpenAICodexClient 只标记真实客户端，不按模型名推断，也不改写上游请求头。
func WithOpenAICodexClient(ctx context.Context, c *gin.Context) context.Context {
	if isCodexClient(c) {
		return context.WithValue(ctx, codexClientKey{}, true)
	}
	return ctx
}

func codexBYOKUnavailable(ctx context.Context, a *Account) bool {
	return ctx != nil && ctx.Value(codexClientKey{}) == true && a != nil && a.Platform == PlatformOpenAI &&
		a.Type == AccountTypeAPIKey && a.isRateLimitActiveForKey(codexBYOKScope)
}

// 赠送额度限制仅适用于 Codex BYOK，不能据此判定整把密钥失效。
func (s *OpenAIGatewayService) codexPromoFailover(ctx context.Context, c *gin.Context, a *Account, status int, body []byte) *UpstreamFailoverError {
	if status != http.StatusBadRequest || a == nil || a.Platform != PlatformOpenAI || a.Type != AccountTypeAPIKey ||
		!isCodexClient(c) || extractUpstreamErrorCode(body) != codexPromoCode || hasCustomNonOfficialOpenAIBaseURL(a) ||
		OpenAIResponseBodyLooksCyberSafetyBlocked(body) {
		return nil
	}
	if s.accountRepo != nil {
		if err := s.accountRepo.SetModelRateLimit(ctx, a.ID, codexBYOKScope, time.Now().Add(6*time.Hour)); err != nil {
			logger.FromContext(ctx).Warn("codex_byok_cooldown_failed", zap.Int64("account_id", a.ID))
		}
	}
	if IsResponseCommitted(c) || c.Writer.Written() || ctx.Err() != nil {
		return nil
	}
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		Platform: a.Platform, AccountID: a.ID, UpstreamStatusCode: status, Kind: "failover", Message: codexPromoCode,
	})
	return &UpstreamFailoverError{StatusCode: status, ResponseBody: []byte(`{"error":{"code":"` + codexPromoCode + `","message":"Codex requires eligible API billing"}}`)}
}
