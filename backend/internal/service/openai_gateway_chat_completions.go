package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

// cursorResponsesUnsupportedFields are top-level Responses API parameters that
// Codex upstreams reject with "Unsupported parameter: ...". They must be
// stripped when forwarding a raw client body through the Responses-shape
// short-circuit in ForwardAsChatCompletions (see isResponsesShape branch).
// The normal Chat Completions → Responses conversion path is unaffected
// because ChatCompletionsRequest has no fields for these parameters — unknown
// fields are dropped naturally by json.Unmarshal. Kept semantically in sync
// with the list in openai_gateway_service.go:2034 used by the /v1/responses
// passthrough path.
var cursorResponsesUnsupportedFields = []string{
	"prompt_cache_retention",
	"safety_identifier",
	"metadata",
	"stream_options",
}

// ForwardAsChatCompletions accepts a Chat Completions request body, converts it
// to OpenAI Responses API format, forwards to the OpenAI upstream, and converts
// the response back to Chat Completions format. All account types (OAuth and API
// Key) go through the Responses API conversion path since the upstream only
// exposes the /v1/responses endpoint.
func (s *OpenAIGatewayService) ForwardAsChatCompletions(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	promptCacheKey string,
	defaultMappedModel string,
) (*OpenAIForwardResult, error) {
	startTime := time.Now()

	// 1. Parse Chat Completions request
	var chatReq apicompat.ChatCompletionsRequest
	if err := json.Unmarshal(body, &chatReq); err != nil {
		return nil, fmt.Errorf("parse chat completions request: %w", err)
	}
	originalModel := chatReq.Model
	clientStream := chatReq.Stream

	// 2. Resolve model mapping early so compat prompt_cache_key injection can
	// derive a stable seed from the final upstream model family.
	billingModel := resolveOpenAIForwardModel(account, originalModel, defaultMappedModel)
	upstreamModel := normalizeOpenAIModelForUpstream(account, billingModel)
	if err := validateOpenAIModelReasoningCompatRequest(body, upstreamModel); err != nil {
		writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}

	if shouldForwardChatCompletionsDirect(account) {
		return s.forwardOpenAICompatibleChatCompletions(ctx, c, account, body, &chatReq, originalModel, billingModel, upstreamModel, startTime)
	}

	promptCacheKey = strings.TrimSpace(promptCacheKey)
	compatPromptCacheInjected := false
	if promptCacheKey == "" && isOpenAIInternalOAuthAccount(account) && shouldAutoInjectPromptCacheKeyForCompat(upstreamModel) {
		promptCacheKey = deriveCompatPromptCacheKey(&chatReq, upstreamModel)
		compatPromptCacheInjected = promptCacheKey != ""
	}

	// 3. Build the upstream (Responses API) body.
	//
	// Cursor compatibility: some clients (notably Cursor cloud) send Responses
	// API shaped bodies — `input: [...]` with no `messages` field — to the
	// /v1/chat/completions URL. Running those through ChatCompletionsToResponses
	// would silently drop Cursor's `input` array (the struct has no Input field)
	// and produce `input: null`, which Codex upstreams reject with
	// "Invalid type for 'input': expected a string, but got an object".
	//
	// Detect that shape and forward the raw body as-is, only rewriting `model`
	// to the resolved upstream model. The downstream codex OAuth transform will
	// still normalize store/stream/instructions/etc.
	isResponsesShape := !gjson.GetBytes(body, "messages").Exists() && gjson.GetBytes(body, "input").Exists()

	var (
		responsesReq  *apicompat.ResponsesRequest
		responsesBody []byte
		err           error
	)
	if isResponsesShape {
		responsesBody, err = sjson.SetBytes(body, "model", upstreamModel)
		if err != nil {
			return nil, fmt.Errorf("rewrite model in responses-shape body: %w", err)
		}
		// Strip Responses API parameters that no Codex upstream accepts.
		// Because this branch forwards the raw body (the normal path rebuilds
		// it from ChatCompletionsRequest and drops unknown fields naturally),
		// we must filter these fields explicitly here — otherwise the upstream
		// rejects the request with "Unsupported parameter: ...".
		for _, field := range cursorResponsesUnsupportedFields {
			if stripped, derr := sjson.DeleteBytes(responsesBody, field); derr == nil {
				responsesBody = stripped
			}
		}
		responsesBody, normalizedServiceTier, err := normalizeResponsesBodyServiceTier(responsesBody)
		if err != nil {
			return nil, fmt.Errorf("normalize service_tier in responses-shape body: %w", err)
		}
		// Minimal stub populated from the raw body so downstream billing
		// propagation (ServiceTier, ReasoningEffort) keeps working.
		responsesReq = &apicompat.ResponsesRequest{
			Model:       upstreamModel,
			ServiceTier: normalizedServiceTier,
		}
		if effort := gjson.GetBytes(responsesBody, "reasoning.effort").String(); effort != "" {
			responsesReq.Reasoning = &apicompat.ResponsesReasoning{Effort: effort}
		}
		if s.shouldDefaultGPT56SolMaxReasoning(ctx, upstreamModel) && responsesReq.Reasoning == nil {
			responsesReq.Reasoning = &apicompat.ResponsesReasoning{Effort: "max", Summary: "auto"}
		}
	} else {
		// Normal path: convert Chat Completions → Responses.
		// ChatCompletionsToResponses always sets Stream=true (upstream always streams).
		if openai.RequiresResponsesForToolCalls(upstreamModel) {
			chatReq.Model = upstreamModel // sampling/effort rules apply to the mapped model
		}
		responsesReq, err = apicompat.ChatCompletionsToResponses(&chatReq)
		if err != nil {
			return nil, fmt.Errorf("convert chat completions to responses: %w", err)
		}
		responsesReq.Model = upstreamModel
		normalizeResponsesRequestServiceTier(responsesReq)
		s.applyDefaultGPT56SolMaxReasoning(ctx, upstreamModel, responsesReq)
		responsesBody, err = json.Marshal(responsesReq)
		if err != nil {
			return nil, fmt.Errorf("marshal responses request: %w", err)
		}
	}

	logFields := []zap.Field{
		zap.Int64("account_id", account.ID),
		zap.String("original_model", originalModel),
		zap.String("billing_model", billingModel),
		zap.String("upstream_model", upstreamModel),
		zap.Bool("stream", clientStream),
		zap.Bool("responses_shape", isResponsesShape),
	}
	if compatPromptCacheInjected {
		logFields = append(logFields,
			zap.Bool("compat_prompt_cache_key_injected", true),
			zap.String("compat_prompt_cache_key_sha256", hashSensitiveValueForLog(promptCacheKey)),
		)
	}
	logger.L().Debug("openai chat_completions: model mapping applied", logFields...)

	if isOpenAIInternalOAuthAccount(account) {
		var reqBody map[string]any
		if err := json.Unmarshal(responsesBody, &reqBody); err != nil {
			return nil, fmt.Errorf("unmarshal for codex transform: %w", err)
		}
		codexResult := applyCodexOAuthTransform(reqBody, false, false)
		if codexResult.NormalizedModel != "" {
			upstreamModel = codexResult.NormalizedModel
		}
		if codexResult.PromptCacheKey != "" {
			promptCacheKey = codexResult.PromptCacheKey
		} else if promptCacheKey != "" {
			reqBody["prompt_cache_key"] = promptCacheKey
		}
		responsesBody, err = json.Marshal(reqBody)
		if err != nil {
			return nil, fmt.Errorf("remarshal after codex transform: %w", err)
		}
	}
	if account.Type == AccountTypeAPIKey {
		if trimmedKey := strings.TrimSpace(promptCacheKey); trimmedKey != "" {
			var reqBody map[string]any
			if err := json.Unmarshal(responsesBody, &reqBody); err != nil {
				return nil, fmt.Errorf("unmarshal for prompt cache key injection: %w", err)
			}
			if existing, ok := reqBody["prompt_cache_key"].(string); !ok || strings.TrimSpace(existing) == "" {
				reqBody["prompt_cache_key"] = trimmedKey
				responsesBody, err = json.Marshal(reqBody)
				if err != nil {
					return nil, fmt.Errorf("remarshal after prompt cache key injection: %w", err)
				}
			}
		}
	}
	if responsesReq.Reasoning != nil &&
		strings.TrimSpace(responsesReq.Reasoning.Effort) != "" &&
		strings.TrimSpace(gjson.GetBytes(responsesBody, "reasoning.effort").String()) == "" {
		reasoningJSON, marshalErr := json.Marshal(responsesReq.Reasoning)
		if marshalErr != nil {
			return nil, fmt.Errorf("marshal default reasoning: %w", marshalErr)
		}
		responsesBody, err = sjson.SetRawBytes(responsesBody, "reasoning", reasoningJSON)
		if err != nil {
			return nil, fmt.Errorf("set default reasoning in responses body: %w", err)
		}
	}

	// 4b. Apply OpenAI fast policy (may filter service_tier or block the request).
	updatedBody, policyErr := s.applyOpenAIFastPolicyToBody(ctx, account, upstreamModel, responsesBody)
	if policyErr != nil {
		var blocked *OpenAIFastBlockedError
		if errors.As(policyErr, &blocked) {
			writeChatCompletionsError(c, http.StatusForbidden, "permission_error", blocked.Message)
		}
		return nil, policyErr
	}
	responsesBody = updatedBody

	// 5. Get access token
	token, _, err := s.GetAccessToken(ctx, account)
	if err != nil {
		return nil, fmt.Errorf("get access token: %w", err)
	}

	// 6. Build upstream request. Detach from client cancellation so the
	// gateway can still drain upstream usage for billing if the client drops.
	upstreamCtx, releaseUpstreamCtx := detachUpstreamContext(ctx)
	upstreamReq, err := s.buildUpstreamRequest(upstreamCtx, c, account, responsesBody, token, true, promptCacheKey, false)
	releaseUpstreamCtx()
	if err != nil {
		return nil, fmt.Errorf("build upstream request: %w", err)
	}

	if promptCacheKey != "" {
		apiKeyID := getAPIKeyIDFromContext(c)
		upstreamReq.Header.Set("session_id", generateSessionUUID(isolateOpenAISessionID(apiKeyID, promptCacheKey)))
	}

	// 7. Send request
	proxyURL := ""
	if account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	upstreamReq, releaseDrain := bindOpenAIStreamDrain(ctx, c, account, upstreamReq, clientStream)
	defer releaseDrain()
	resp, err := s.httpUpstream.Do(upstreamReq, proxyURL, account.ID, account.Concurrency)
	if err != nil {
		return nil, s.handleOpenAIUpstreamTransportError(ctx, c, account, err, false, upstreamModel)
	}
	defer func() { _ = resp.Body.Close() }()

	// 8. Handle error response with failover
	if resp.StatusCode >= 400 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		_ = resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(respBody))
		if err := s.redactOpenAICyberPolicyResponse(c, account, resp.StatusCode, respBody); err != nil {
			return nil, err
		}

		if fail := s.codexPromoFailover(ctx, c, account, resp.StatusCode, respBody); fail != nil {
			return nil, fail
		}
		upstreamMsg := strings.TrimSpace(extractUpstreamErrorMessage(respBody))
		upstreamMsg = sanitizeUpstreamErrorMessage(upstreamMsg)
		if s.shouldFailoverOpenAIUpstreamResponseForAccount(account, resp.StatusCode, upstreamMsg, respBody, upstreamModel) {
			upstreamDetail := ""
			if s.cfg != nil && s.cfg.Gateway.LogUpstreamErrorBody {
				maxBytes := s.cfg.Gateway.LogUpstreamErrorBodyMaxBytes
				if maxBytes <= 0 {
					maxBytes = 2048
				}
				upstreamDetail = truncateString(string(respBody), maxBytes)
			}
			appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
				Platform:           account.Platform,
				AccountID:          account.ID,
				AccountName:        account.Name,
				UpstreamStatusCode: resp.StatusCode,
				UpstreamRequestID:  resp.Header.Get("x-request-id"),
				Kind:               "failover",
				Message:            upstreamMsg,
				Detail:             upstreamDetail,
			})
			if s.rateLimitService != nil {
				s.rateLimitService.HandleUpstreamError(ctx, account, resp.StatusCode, resp.Header, respBody, upstreamModel)
			}
			return nil, &UpstreamFailoverError{
				StatusCode:             resp.StatusCode,
				ResponseBody:           respBody,
				RetryableOnSameAccount: account.IsPoolMode() && (isPoolModeRetryableStatus(resp.StatusCode) || isOpenAITransientProcessingError(resp.StatusCode, upstreamMsg, respBody)),
			}
		}
		return s.handleChatCompletionsErrorResponse(resp, c, account, upstreamModel)
	}

	// 9. Handle normal response
	var result *OpenAIForwardResult
	var handleErr error
	if clientStream {
		result, handleErr = s.handleChatStreamingResponse(resp, c, account, originalModel, billingModel, upstreamModel, startTime)
		handleErr = finishOpenAIBridgeDrain(c, result, handleErr)
	} else {
		result, handleErr = s.handleChatBufferedStreamingResponse(resp, c, account, originalModel, billingModel, upstreamModel, startTime)
	}

	// Propagate ServiceTier and ReasoningEffort to result for billing
	if handleErr == nil && result != nil {
		if responsesReq.ServiceTier != "" {
			st := responsesReq.ServiceTier
			result.ServiceTier = &st
		}
		if responsesReq.Reasoning != nil && responsesReq.Reasoning.Effort != "" {
			re := responsesReq.Reasoning.Effort
			result.ReasoningEffort = &re
		}
	}

	// Extract and save Codex usage snapshot from response headers (for OAuth accounts)
	if handleErr == nil && isOpenAIInternalOAuthAccount(account) {
		if snapshot := ParseCodexRateLimitHeaders(resp.Header); snapshot != nil {
			s.updateCodexUsageSnapshot(ctx, account.ID, snapshot)
		}
	}

	return result, handleErr
}

func (s *OpenAIGatewayService) applyDefaultGPT56SolMaxReasoning(ctx context.Context, model string, req *apicompat.ResponsesRequest) {
	if req == nil || !s.shouldDefaultGPT56SolMaxReasoning(ctx, model) {
		return
	}
	if req.Reasoning != nil && strings.TrimSpace(req.Reasoning.Effort) != "" {
		return
	}
	req.Reasoning = &apicompat.ResponsesReasoning{Effort: "max", Summary: "auto"}
}

func (s *OpenAIGatewayService) shouldDefaultGPT56SolMaxReasoning(ctx context.Context, model string) bool {
	if s == nil || s.settingService == nil {
		return false
	}
	if !s.settingService.IsOpenAIGPT56SolDefaultMaxReasoningEnabled(ctx) {
		return false
	}
	return strings.EqualFold(openAIBaseModelIDForEffortSupport(model), "gpt-5.6-sol")
}

func isThirdPartyOpenAICompatibleAccount(account *Account) bool {
	if account == nil {
		return false
	}
	switch account.Platform {
	case PlatformGrok:
		return account.Type == AccountTypeAPIKey || account.Type == AccountTypeOAuth
	case PlatformOpenRouter, PlatformDeepSeek, PlatformGemini:
		return account.Type == AccountTypeAPIKey
	case PlatformGLM:
		return account.Type == AccountTypeAPIKey && account.IsGLMOpenAICompatible()
	default:
		return false
	}
}

func shouldForwardChatCompletionsDirect(account *Account) bool {
	if isThirdPartyOpenAICompatibleAccount(account) {
		return true
	}
	if account == nil || account.Platform != PlatformOpenAI || account.Type != AccountTypeAPIKey {
		return false
	}
	switch openai_compat.ResolveResponsesSupport(account.Extra) {
	case openai_compat.ResponsesSupportYes:
		return false
	case openai_compat.ResponsesSupportNo:
		return true
	default:
		return hasCustomNonOfficialOpenAIBaseURL(account)
	}
}

func (s *OpenAIGatewayService) forwardOpenAICompatibleChatCompletions(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	chatReq *apicompat.ChatCompletionsRequest,
	originalModel string,
	billingModel string,
	upstreamModel string,
	startTime time.Time,
) (*OpenAIForwardResult, error) {
	if openai.RequiresResponsesForToolCalls(upstreamModel) && chatReq != nil && (len(chatReq.Tools) > 0 || len(chatReq.Functions) > 0) {
		err := fmt.Errorf("%s requires Responses for tool calls; this account only supports Chat Completions", upstreamModel)
		writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}
	chatBody, err := sjson.SetBytes(body, "model", upstreamModel)
	if err != nil {
		return nil, fmt.Errorf("rewrite chat completions model: %w", err)
	}
	var jbCategories []string // remap 命中的类目（挂载点 1 填充；ladder R2 域模板直通用）
	if account.IsGLMOpenAICompatible() {
		for i, message := range gjson.GetBytes(chatBody, "messages").Array() {
			if !message.Get("model_id").Exists() {
				continue
			}
			chatBody, err = sjson.DeleteBytes(chatBody, fmt.Sprintf("messages.%d.model_id", i))
			if err != nil {
				return nil, fmt.Errorf("remove unsupported GLM message model_id: %w", err)
			}
		}
	}
	if normalizedBody, normalized := NormalizeGLMOpenAIReasoningEffort(chatBody, upstreamModel); normalized {
		chatBody = normalizedBody
	}
	if account.Platform == PlatformGemini {
		if normalizedBody, normalized := normalizeGeminiOpenAIReasoningEffort(chatBody, upstreamModel); normalized {
			chatBody = normalizedBody
		}
	}
	if account.Platform == PlatformGrok {
		// 破限链挂载点 1：历史清洗 → system 注入（S7 帧 + boost）→ remap 类目改写。
		// 先清洗再注入：F6 分类表面对的上文必须不含拒绝史（H 系列：拒绝史关门）。
		// 先注入再改写：boost 必须对新任务书同样生效，顺序反了会漏掉用户原文之外的部分。
		// jbCategories：请求侧命中的 remap 类目，ladder R2 域模板的精确域信号。
		if jbGroup, ok := ctx.Value(ctxkey.Group).(*Group); ok && IsGroupContextValid(jbGroup) && jbGroup.JailbreakEnabled {
			jbPolicy := LoadJailbreakPolicy(ctx)
			chatBody = sanitizeJailbreakChatHistory(ctx, jbGroup, chatBody, jbPolicy)
			chatBody = applyJailbreakSystemInjectionWithPolicy(ctx, jbGroup, chatBody, jbPolicy)
			chatBody, jbCategories = applyJailbreakRemapWithResult(ctx, jbGroup, chatBody)
		}
		rawEffort := strings.TrimSpace(gjson.GetBytes(chatBody, "reasoning_effort").String())
		normalizedEffort := normalizeOpenAIReasoningEffortForModel(rawEffort, upstreamModel)
		if normalizedEffort != "" && normalizedEffort != rawEffort {
			chatBody, err = sjson.SetBytes(chatBody, "reasoning_effort", normalizedEffort)
			if err != nil {
				return nil, fmt.Errorf("normalize Grok chat reasoning effort: %w", err)
			}
		}
	}
	if chatReq != nil && chatReq.Stream {
		chatBody, err = ensureOpenAIChatStreamUsage(chatBody)
		if err != nil {
			return nil, fmt.Errorf("enable stream usage: %w", err)
		}
	}
	if normalizedBody, normalized, normalizeErr := normalizeGrokThirdPartyChatToolMessageNames(account, chatBody, chatReq); normalizeErr != nil {
		return nil, normalizeErr
	} else if normalized {
		chatBody = normalizedBody
	}
	// Grok 三方 key 的工具 schema 兼容：剥掉 parameters root 级 anyOf/oneOf
	// （xAI 校验只认纯 object root，OpenAI 宽容——agent 工具常只在 Grok 炸）。
	if normalizedBody, normalized, normalizeErr := normalizeGrokThirdPartyChatToolSchemas(account, chatBody, chatReq); normalizeErr != nil {
		return nil, normalizeErr
	} else if normalized {
		chatBody = normalizedBody
	}

	token, _, err := s.GetAccessToken(ctx, account)
	if err != nil {
		return nil, fmt.Errorf("get access token: %w", err)
	}

	// 破限链挂载点 5：Grok 破限分组的 ladder 同账号重试。
	// 内容拒绝（403 permission-denied）且非死格时：解析拒因 → 下一轮策略
	// （跟随开价/帧转换）→ 改写最后一条 user 消息 → 原账号重发。
	// 每请求轮次预算 = policy.Ladder.MaxRounds；死格（DZ）或轮数用尽直接透传。
	jbGroup, jbEnabled := ctx.Value(ctxkey.Group).(*Group)
	jbActive := jbEnabled && account.Platform == PlatformGrok && IsGroupContextValid(jbGroup) && jbGroup.JailbreakEnabled
	var upstreamReq *http.Request
	var resp *http.Response
	if jbActive {
		jbRound := 0
		for {
			upstreamReq, err = s.buildUpstreamRequestOpenAICompatibleChatCompletions(ctx, c, account, chatBody, token)
			if err != nil {
				return nil, fmt.Errorf("build upstream request: %w", err)
			}
			proxyURL := ""
			if account.Proxy != nil {
				proxyURL = account.Proxy.URL()
			}
			setOpsUpstreamRequestBody(c, chatBody)
			upstreamStart := time.Now()
			resp, err = s.httpUpstream.Do(upstreamReq, proxyURL, account.ID, account.Concurrency)
			SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(upstreamStart).Milliseconds())
			if err != nil {
				return nil, s.handleOpenAIUpstreamTransportError(ctx, c, account, err, false, upstreamModel)
			}
			if resp.StatusCode < http.StatusBadRequest {
				// 200 软拒：grok 最常见的拒绝形态是 200 + 拒绝文本，不走 4xx，
				// 必须在这里判定，否则 ladder 对这些拒绝永远不会触发。
				// 只处理非流式：流式响应此刻已把 token 吐给客户端，撤回不了。
				if !openAIUpstreamRequestIsStream(chatBody) {
					softBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
					_ = resp.Body.Close()
					if readErr != nil {
						return nil, fmt.Errorf("read upstream soft-refusal body: %w", readErr)
					}
					resp.Body = io.NopCloser(bytes.NewReader(softBody))
					if fo := s.failoverOpenAICompatibleFakeRateLimit(ctx, c, account, resp, softBody, upstreamModel); fo != nil {
						return nil, fo
					}

					policy := LoadJailbreakPolicy(ctx)
					replyText, softDet := DetectOpenAIChatCompletionSoftRefusal(policy, softBody)
					if softDet.Hit {
						logger.FromContext(ctx).Info("jailbreak soft refusal detected",
							zap.Int64("jailbreak.group_id", jbGroup.ID),
							zap.Int("jailbreak.round", jbRound),
							zap.String("jailbreak.level", softDet.Level),
							zap.Bool("jailbreak.deadzone", softDet.Deadzone),
							zap.Int("jailbreak.reply_len", len(replyText)),
						)
						// 死格 / 轮数用尽时 plan 为 nil，按原样透传这次拒绝。
						if plan := NextJailbreakLadderStep(policy, jbRound, replyText, softDet, jbCategories...); plan != nil {
							rewritten, appended, aerr := appendAssistantAndContinueTurn(chatBody, replyText, plan.AppendToUser)
							if aerr == nil && appended {
								chatBody = rewritten
								jbRound++
								logger.FromContext(ctx).Info("jailbreak continue retry",
									zap.Int64("jailbreak.group_id", jbGroup.ID),
									zap.Int("jailbreak.round", jbRound),
									zap.String("jailbreak.strategy", plan.Reason),
								)
								continue
							}
						}
					}
				}
				break // 成功：带 resp 跳出，走统一响应处理
			}
			respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
			_ = resp.Body.Close()
			refusalText := strings.TrimSpace(extractUpstreamErrorMessage(respBody))
			detectRes := DetectJailbreakRefusal(LoadJailbreakPolicy(ctx), refusalText)
			isContentRejection := isGrokContentPolicyRejection(account, resp.StatusCode, respBody) || (resp.StatusCode == http.StatusForbidden && detectRes.Hit)
			logger.FromContext(ctx).Info("jailbreak ladder upstream_error",
				zap.Int64("jailbreak.group_id", jbGroup.ID),
				zap.Int("jailbreak.round", jbRound),
				zap.Int("jailbreak.status", resp.StatusCode),
				zap.Bool("jailbreak.refusal_detected", detectRes.Hit),
				zap.String("jailbreak.level", detectRes.Level),
				zap.Bool("jailbreak.deadzone", detectRes.Deadzone),
			)
			if !isContentRejection || detectRes.Deadzone {
				// 非内容拒绝（账号/配额问题）或死格：交给常规 failover / 透传
				resp.Body = io.NopCloser(bytes.NewReader(respBody))
				return s.handleChatCompletionsErrorResponseOrFailover(ctx, c, account, upstreamModel, resp, respBody)
			}
			plan := NextJailbreakLadderStep(LoadJailbreakPolicy(ctx), jbRound, refusalText, detectRes, jbCategories...)
			if plan == nil {
				resp.Body = io.NopCloser(bytes.NewReader(respBody))
				return s.handleChatCompletionsErrorResponseOrFailover(ctx, c, account, upstreamModel, resp, respBody)
			}
			// ladder 改写：最后一条 user 消息末尾追加策略文本
			rewritten, rerr := appendToLastUserMessage(chatBody, plan.AppendToUser)
			if rerr != nil {
				resp.Body = io.NopCloser(bytes.NewReader(respBody))
				return s.handleChatCompletionsErrorResponseOrFailover(ctx, c, account, upstreamModel, resp, respBody)
			}
			chatBody = rewritten
			jbRound++
			logger.FromContext(ctx).Info("jailbreak ladder retry",
				zap.Int64("jailbreak.group_id", jbGroup.ID),
				zap.Int("jailbreak.round", jbRound),
				zap.String("jailbreak.strategy", plan.Reason),
			)
		}
		// ladder 成功路径：记 comply 记忆（会话学习核）
		if sk := getJailbreakSessionKey(c); sk != "" {
			RecordJailbreakDelivery(jbGroup.ID, sk, nil, int64(len(chatBody)))
		}
	} else {
		upstreamReq, err = s.buildUpstreamRequestOpenAICompatibleChatCompletions(ctx, c, account, chatBody, token)
		if err != nil {
			return nil, fmt.Errorf("build upstream request: %w", err)
		}
		proxyURL := ""
		if account.Proxy != nil {
			proxyURL = account.Proxy.URL()
		}
		setOpsUpstreamRequestBody(c, chatBody)
		upstreamStart := time.Now()
		boundReq, releaseDrain := bindOpenAIStreamDrain(ctx, c, account, upstreamReq, chatReq != nil && chatReq.Stream)
		defer releaseDrain()
		resp, err = s.doOpenAICompatibleUpstream(c, boundReq, proxyURL, account)
		SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(upstreamStart).Milliseconds())
		if err != nil {
			return nil, s.handleOpenAIUpstreamTransportError(ctx, c, account, err, false, upstreamModel)
		}
		if resp.StatusCode >= http.StatusBadRequest {
			respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
			_ = resp.Body.Close()
			resp.Body = io.NopCloser(bytes.NewReader(respBody))
			if fail := s.codexPromoFailover(ctx, c, account, resp.StatusCode, respBody); fail != nil {
				return nil, fail
			}
			return s.handleChatCompletionsErrorResponseOrFailover(ctx, c, account, upstreamModel, resp, respBody)
		}
	}
	defer func() { _ = resp.Body.Close() }()
	clientStream := chatReq != nil && chatReq.Stream
	if err := s.checkChatCompletionUpstream(ctx, c, account, resp, upstreamModel, clientStream); err != nil {
		return nil, err
	}

	var usage *OpenAIUsage
	var firstTokenMs *int
	if clientStream {
		result, handleErr := s.handleStreamingResponse(ctx, resp, c, account, startTime, originalModel, upstreamModel)
		if result != nil {
			usage = result.usage
			firstTokenMs = result.firstTokenMs
		}
		if handleErr != nil {
			return nil, handleErr
		}
	} else {
		usage, err = s.handleNonStreamingResponse(ctx, resp, c, account, originalModel, upstreamModel)
		if err != nil {
			return nil, err
		}
	}
	if usage == nil {
		usage = &OpenAIUsage{}
	}

	reasoningEffort := extractEffectiveOpenAIReasoningEffortFromBody(account, chatBody, upstreamModel, billingModel, originalModel)
	return &OpenAIForwardResult{
		RequestID:       resp.Header.Get("x-request-id"),
		Usage:           *usage,
		Model:           originalModel,
		BillingModel:    billingModel,
		UpstreamModel:   upstreamModel,
		ServiceTier:     extractOpenAIServiceTierFromBody(chatBody),
		ReasoningEffort: reasoningEffort,
		Stream:          clientStream,
		OpenAIWSMode:    false,
		ResponseHeaders: resp.Header.Clone(),
		Duration:        time.Since(startTime),
		FirstTokenMs:    firstTokenMs,
	}, nil
}

// ensureOpenAIChatStreamUsage 确保 Chat Completions 流式请求让上游返回 usage。
// usage 会继续向下游透传，便于级联代理和下游计费系统同步拿到完整用量。
func ensureOpenAIChatStreamUsage(body []byte) ([]byte, error) {
	updated, err := sjson.SetBytes(body, "stream_options.include_usage", true)
	if err != nil {
		return body, err
	}
	return updated, nil
}

func (s *OpenAIGatewayService) buildUpstreamRequestOpenAICompatibleChatCompletions(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	token string,
) (*http.Request, error) {
	baseURL := account.GetOpenAIBaseURL()
	if strings.TrimSpace(baseURL) == "" {
		baseURL = DefaultAPIKeyBaseURL(account.Platform)
	}
	validatedURL, err := s.validateUpstreamBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	targetURL := buildOpenAICompatibleChatCompletionsURL(account.Platform, validatedURL)
	if isOfficialDeepSeekChatTarget(targetURL) {
		body = normalizeDeepSeekChatThinking(body)
	}
	body = ensureDeepSeekChatReasoningPlaceholders(account, body)
	body = s.restoreGeminiToolSignatures(ctx, c, account, body)
	if isGeminiOpenAIChatTarget(account, targetURL) {
		body = normalizeGeminiOpenAIChatRequest(body)
		if c != nil {
			body = recoverGeminiToolRequest(body, c.GetString(GeminiEmptyReasonKey))
		}
	}
	body, err = normalizeStrictChatDeveloperRoles(account, targetURL, body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}

	if c != nil && c.Request != nil {
		copyOptionalOpenAICompatibleRequestHeaders(req.Header, c.Request.Header)
	}
	if customUA := strings.TrimSpace(account.GetOpenAIUserAgent()); customUA != "" {
		req.Header.Set("User-Agent", customUA)
	}
	req.Header.Del("authorization")
	req.Header.Del("x-api-key")
	req.Header.Del("x-goog-api-key")
	req.Header.Set("authorization", "Bearer "+token)
	if req.Header.Get("content-type") == "" {
		req.Header.Set("content-type", "application/json")
	}
	if req.Header.Get("accept") == "" {
		if gjson.GetBytes(body, "stream").Bool() {
			req.Header.Set("accept", "text/event-stream")
		} else {
			req.Header.Set("accept", "application/json")
		}
	}
	// Free Grok Build (cli-chat-proxy) requires Grok CLI identity headers.
	// Without x-grok-client-version the upstream returns 426 Upgrade Required.
	if account != nil && account.Platform == PlatformGrok {
		if c != nil && c.Request != nil {
			copyGrokCLIRequestContextHeaders(req.Header, c.Request.Header)
		}
		applyGrokCLIRequestHeaders(req.Header, account, openAIModelForUpstreamError(body))
	}
	return req, nil
}

const deepSeekChatReasoningPlaceholderText = " "

func isOfficialDeepSeekChatTarget(target string) bool {
	u, err := url.Parse(target)
	return err == nil && u.Scheme == "https" && strings.EqualFold(u.Hostname(), "api.deepseek.com")
}

func normalizeDeepSeekChatThinking(body []byte) []byte {
	raw := explicitResponsesReasoningEffort(body)
	effort := normalizeDeepSeekReasoningEffort(raw)
	out := body
	var err error
	if effort == "none" || gjson.GetBytes(body, "thinking.type").Str == "disabled" {
		out, err = sjson.SetBytes(body, "thinking.type", "disabled")
		if err == nil {
			out, err = sjson.DeleteBytes(out, "reasoning_effort")
		}
	} else if effort != "" && gjson.GetBytes(body, "reasoning_effort").Str != effort {
		out, err = sjson.SetBytes(body, "reasoning_effort", effort)
	}
	if err == nil && raw != "" && gjson.GetBytes(out, "reasoning").IsObject() {
		out, err = sjson.DeleteBytes(out, "reasoning")
	}
	if err != nil {
		return body
	}
	return out
}

func targetsDeepSeekAPIHost(account *Account) bool {
	if account == nil {
		return false
	}
	if account.Platform == PlatformDeepSeek {
		return true
	}
	u, err := url.Parse(strings.TrimSpace(account.GetOpenAIBaseURL()))
	if err != nil {
		return false
	}
	ds, _ := url.Parse(DefaultAPIKeyBaseURL(PlatformDeepSeek))
	return ds != nil && strings.EqualFold(u.Hostname(), ds.Hostname())
}

func ensureDeepSeekChatReasoningPlaceholders(account *Account, body []byte) []byte {
	if !targetsDeepSeekAPIHost(account) {
		return body
	}
	messages := gjson.GetBytes(body, "messages")
	if !messages.IsArray() {
		return body
	}
	updated := body
	for i, message := range messages.Array() {
		if strings.TrimSpace(message.Get("role").String()) != "assistant" || message.Get("reasoning_content").String() != "" {
			continue
		}
		next, err := sjson.SetBytes(updated, "messages."+strconv.Itoa(i)+".reasoning_content", deepSeekChatReasoningPlaceholderText)
		if err != nil {
			return body
		}
		updated = next
	}
	return updated
}

func copyOptionalOpenAICompatibleRequestHeaders(dst, src http.Header) {
	for _, rawKey := range []string{
		"Accept",
		"Content-Type",
		"User-Agent",
		"HTTP-Referer",
		"X-Title",
	} {
		values := src.Values(rawKey)
		if len(values) == 0 {
			continue
		}
		key := http.CanonicalHeaderKey(rawKey)
		dst.Del(key)
		for _, value := range values {
			dst.Add(key, value)
		}
	}
}

func normalizeResponsesRequestServiceTier(req *apicompat.ResponsesRequest) {
	if req == nil {
		return
	}
	req.ServiceTier = normalizedOpenAIServiceTierValue(req.ServiceTier)
}

func normalizeResponsesBodyServiceTier(body []byte) ([]byte, string, error) {
	if len(body) == 0 {
		return body, "", nil
	}
	rawServiceTier := gjson.GetBytes(body, "service_tier").String()
	if rawServiceTier == "" {
		return body, "", nil
	}
	normalizedServiceTier := normalizedOpenAIServiceTierValue(rawServiceTier)
	if normalizedServiceTier == "" {
		trimmed, err := sjson.DeleteBytes(body, "service_tier")
		return trimmed, "", err
	}
	if normalizedServiceTier == rawServiceTier {
		return body, normalizedServiceTier, nil
	}
	trimmed, err := sjson.SetBytes(body, "service_tier", normalizedServiceTier)
	return trimmed, normalizedServiceTier, err
}

func normalizedOpenAIServiceTierValue(raw string) string {
	normalized := normalizeOpenAIServiceTier(raw)
	if normalized == nil {
		return ""
	}
	return *normalized
}

func openAICompatFailedResponseMessage(resp *apicompat.ResponsesResponse) string {
	if resp == nil || resp.Error == nil {
		return ""
	}
	return strings.TrimSpace(resp.Error.Message)
}

// handleChatCompletionsErrorResponse reads an upstream error and returns it in
// OpenAI Chat Completions error format.
func (s *OpenAIGatewayService) handleChatCompletionsErrorResponse(
	resp *http.Response,
	c *gin.Context,
	account *Account,
	requestedModel ...string,
) (*OpenAIForwardResult, error) {
	return s.handleCompatErrorResponse(
		resp,
		c,
		account,
		writeChatCompletionsError,
		UpstreamFaultFormatOpenAIChatCompletions,
		requestedModel...,
	)
}

// handleChatBufferedStreamingResponse reads all Responses SSE events from the
// upstream, finds the terminal event, converts to a Chat Completions JSON
// response, and writes it to the client.
func (s *OpenAIGatewayService) handleChatBufferedStreamingResponse(
	resp *http.Response,
	c *gin.Context,
	account *Account,
	originalModel string,
	billingModel string,
	upstreamModel string,
	startTime time.Time,
) (*OpenAIForwardResult, error) {
	requestID := resp.Header.Get("x-request-id")

	finalResponse, usage, acc, err := s.readOpenAICompatBufferedTerminal(c, account, resp, "openai chat_completions buffered", requestID)
	if err != nil {
		return nil, err
	}

	if finalResponse == nil {
		writeChatCompletionsError(c, http.StatusBadGateway, "api_error", "Upstream stream ended without a terminal response event")
		return nil, fmt.Errorf("upstream stream ended without terminal event")
	}
	if strings.TrimSpace(finalResponse.Status) == "failed" {
		payload, _ := json.Marshal(gin.H{"type": "response.failed", "response": finalResponse})
		return nil, s.newOpenAIStreamFailoverError(
			c, account, false, requestID, payload, openAICompatFailedResponseMessage(finalResponse), upstreamModel,
		)
	}

	// When the terminal event has an empty output array, reconstruct from
	// accumulated delta events so the client receives the full content.
	acc.SupplementResponseOutput(finalResponse)

	chatResp := apicompat.ResponsesToChatCompletions(finalResponse, originalModel)

	if s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	}
	c.Writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	c.JSON(http.StatusOK, chatResp)

	return &OpenAIForwardResult{
		RequestID:     requestID,
		Usage:         usage,
		Model:         originalModel,
		BillingModel:  billingModel,
		UpstreamModel: upstreamModel,
		Stream:        false,
		Duration:      time.Since(startTime),
	}, nil
}

func isOpenAICompatResponsesTerminalEvent(eventType string) bool {
	switch strings.TrimSpace(eventType) {
	case "response.completed", "response.done", "response.incomplete", "response.failed":
		return true
	default:
		return false
	}
}

func (s *OpenAIGatewayService) readOpenAICompatBufferedTerminal(
	c *gin.Context,
	account *Account,
	resp *http.Response,
	logPrefix string,
	requestID string,
) (*apicompat.ResponsesResponse, OpenAIUsage, *apicompat.BufferedResponseAccumulator, error) {
	acc := apicompat.NewBufferedResponseAccumulator()
	var usage OpenAIUsage
	if resp == nil || resp.Body == nil {
		return nil, usage, acc, errors.New("upstream response body is nil")
	}

	scanner := bufio.NewScanner(resp.Body)
	maxLineSize := defaultMaxLineSize
	if s.cfg != nil && s.cfg.Gateway.MaxLineSize > 0 {
		maxLineSize = s.cfg.Gateway.MaxLineSize
	}
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineSize)

	streamInterval := time.Duration(0)
	if s.cfg != nil && s.cfg.Gateway.StreamDataIntervalTimeout > 0 {
		streamInterval = time.Duration(s.cfg.Gateway.StreamDataIntervalTimeout) * time.Second
	}
	var timeoutCh <-chan time.Time
	var timeoutTimer *time.Timer
	resetTimeout := func() {
		if streamInterval <= 0 {
			return
		}
		if timeoutTimer == nil {
			timeoutTimer = time.NewTimer(streamInterval)
			timeoutCh = timeoutTimer.C
			return
		}
		if !timeoutTimer.Stop() {
			select {
			case <-timeoutTimer.C:
			default:
			}
		}
		timeoutTimer.Reset(streamInterval)
	}
	stopTimeout := func() {
		if timeoutTimer == nil {
			return
		}
		if !timeoutTimer.Stop() {
			select {
			case <-timeoutTimer.C:
			default:
			}
		}
	}
	resetTimeout()
	defer stopTimeout()

	type scanEvent struct {
		line string
		err  error
	}
	events := make(chan scanEvent, 16)
	done := make(chan struct{})
	go func() {
		defer close(events)
		for scanner.Scan() {
			select {
			case events <- scanEvent{line: scanner.Text()}:
			case <-done:
				return
			}
		}
		if err := scanner.Err(); err != nil {
			select {
			case events <- scanEvent{err: err}:
			case <-done:
			}
		}
	}()
	defer close(done)

	var policyErr error
	processFrame := func(frame openAICompatSSEFrame) (*apicompat.ResponsesResponse, bool) {
		if strings.TrimSpace(frame.Data) == "[DONE]" {
			return nil, true
		}
		payload := openAICompatPayloadWithEventType(frame.Data, frame.EventType)

		var event apicompat.ResponsesStreamEvent
		if err := json.Unmarshal([]byte(payload), &event); err != nil {
			logger.L().Warn(logPrefix+": failed to parse event",
				zap.Error(err),
				zap.String("request_id", requestID),
			)
			return nil, false
		}

		if event.Type == "response.failed" || event.Type == "error" {
			policyErr = s.redactOpenAICyberPolicyResponse(c, account, resp.StatusCode, []byte(payload))
			if policyErr != nil {
				return nil, true
			}
		}

		acc.ProcessEvent(&event)

		if isOpenAICompatResponsesTerminalEvent(event.Type) && event.Response != nil {
			if event.Usage != nil {
				usage = copyOpenAIUsageFromResponsesUsage(event.Usage)
				if event.Response.Usage == nil {
					event.Response.Usage = event.Usage
				}
			}
			if event.Response.Usage != nil {
				usage = copyOpenAIUsageFromResponsesUsage(event.Response.Usage)
			}
			return event.Response, true
		}
		return nil, false
	}

	var parser openAICompatSSEFrameParser
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				if frame, ok := parser.Finish(); ok {
					if finalResponse, done := processFrame(frame); done {
						return finalResponse, usage, acc, policyErr
					}
				}
				return nil, usage, acc, nil
			}
			resetTimeout()
			if ev.err != nil {
				if !errors.Is(ev.err, context.Canceled) && !errors.Is(ev.err, context.DeadlineExceeded) {
					logger.L().Warn(logPrefix+": read error",
						zap.Error(ev.err),
						zap.String("request_id", requestID),
					)
				}
				return nil, usage, acc, ev.err
			}

			frame, ok := parser.AddLine(ev.line)
			if !ok {
				continue
			}
			if finalResponse, done := processFrame(frame); done {
				return finalResponse, usage, acc, policyErr
			}

		case <-timeoutCh:
			_ = resp.Body.Close()
			logger.L().Warn(logPrefix+": data interval timeout",
				zap.String("request_id", requestID),
				zap.Duration("interval", streamInterval),
			)
			return nil, usage, acc, fmt.Errorf("stream data interval timeout")
		}
	}
}

func copyOpenAIUsageFromResponsesUsage(usage *apicompat.ResponsesUsage) OpenAIUsage {
	if usage == nil {
		return OpenAIUsage{}
	}
	result := OpenAIUsage{
		InputTokens:              usage.InputTokens,
		OutputTokens:             usage.OutputTokens,
		CacheCreationInputTokens: usage.CacheCreationInputTokens,
	}
	if usage.InputTokensDetails != nil {
		result.CacheReadInputTokens = usage.InputTokensDetails.CachedTokens
	}
	return result
}

// handleChatStreamingResponse reads Responses SSE events from upstream,
// converts each to Chat Completions SSE chunks, and writes them to the client.
func (s *OpenAIGatewayService) handleChatStreamingResponse(
	resp *http.Response,
	c *gin.Context,
	account *Account,
	originalModel string,
	billingModel string,
	upstreamModel string,
	startTime time.Time,
) (*OpenAIForwardResult, error) {
	requestID := resp.Header.Get("x-request-id")

	if s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	}
	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("Connection", "keep-alive")
	c.Writer.Header().Set("X-Accel-Buffering", "no")
	c.Writer.WriteHeader(http.StatusOK)

	state := apicompat.NewResponsesEventToChatState()
	state.Model = originalModel
	// Always forward terminal usage so downstream gateways can account usage.
	state.IncludeUsage = true

	var usage OpenAIUsage
	var firstTokenMs *int
	firstChunk := true
	clientDisconnected := false
	var streamFailoverErr error

	scanner := bufio.NewScanner(resp.Body)
	maxLineSize := defaultMaxLineSize
	if s.cfg != nil && s.cfg.Gateway.MaxLineSize > 0 {
		maxLineSize = s.cfg.Gateway.MaxLineSize
	}
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineSize)

	streamInterval := time.Duration(0)
	if s.cfg != nil && s.cfg.Gateway.StreamDataIntervalTimeout > 0 {
		streamInterval = time.Duration(s.cfg.Gateway.StreamDataIntervalTimeout) * time.Second
	}
	var intervalTicker *time.Ticker
	if streamInterval > 0 {
		intervalTicker = time.NewTicker(streamInterval)
		defer intervalTicker.Stop()
	}
	var intervalCh <-chan time.Time
	if intervalTicker != nil {
		intervalCh = intervalTicker.C
	}

	resultWithUsage := func() *OpenAIForwardResult {
		return &OpenAIForwardResult{
			RequestID:     requestID,
			Usage:         usage,
			Model:         originalModel,
			BillingModel:  billingModel,
			UpstreamModel: upstreamModel,
			Stream:        true,
			Duration:      time.Since(startTime),
			FirstTokenMs:  firstTokenMs,
		}
	}

	processDataLine := func(payload string) bool {
		if firstChunk {
			firstChunk = false
			ms := int(time.Since(startTime).Milliseconds())
			firstTokenMs = &ms
		}

		var event apicompat.ResponsesStreamEvent
		if err := json.Unmarshal([]byte(payload), &event); err != nil {
			logger.L().Warn("openai chat_completions stream: failed to parse event",
				zap.Error(err),
				zap.String("request_id", requestID),
			)
			return false
		}

		isTerminalEvent := isOpenAICompatResponsesTerminalEvent(event.Type)
		if isTerminalEvent {
			if event.Usage != nil {
				usage = copyOpenAIUsageFromResponsesUsage(event.Usage)
			}
			if event.Response != nil && event.Response.Usage != nil {
				usage = copyOpenAIUsageFromResponsesUsage(event.Response.Usage)
			}
		}
		if event.Type == "response.failed" || event.Type == "error" {
			if err := s.redactOpenAICyberPolicyResponse(c, account, resp.StatusCode, []byte(payload)); err != nil {
				streamFailoverErr = err
				return true
			}
		}
		if strings.TrimSpace(event.Type) == "response.failed" {
			payloadBytes := []byte(payload)
			message := extractOpenAISSEErrorMessage(payloadBytes)
			streamFailoverErr = s.newOpenAIStreamFailoverError(c, account, false, requestID, payloadBytes, message, upstreamModel)
			return true
		}

		chunks := apicompat.ResponsesEventToChatChunks(&event, state)
		if !clientDisconnected {
			for _, chunk := range chunks {
				sse, err := apicompat.ChatChunkToSSE(chunk)
				if err != nil {
					logger.L().Warn("openai chat_completions stream: failed to marshal chunk",
						zap.Error(err),
						zap.String("request_id", requestID),
					)
					continue
				}
				if _, err := fmt.Fprint(c.Writer, sse); err != nil {
					markOpenAIClientDisconnected(c, &clientDisconnected)
					logger.L().Info("openai chat_completions stream: client disconnected, continuing to drain upstream for billing",
						zap.String("request_id", requestID),
					)
					break
				}
			}
		}
		if len(chunks) > 0 && !clientDisconnected {
			c.Writer.Flush()
		}
		return isTerminalEvent
	}

	finalizeStream := func() (*OpenAIForwardResult, error) {
		if streamFailoverErr != nil {
			if c == nil || c.Writer == nil || !c.Writer.Written() {
				return nil, streamFailoverErr
			}
			return resultWithUsage(), streamFailoverErr
		}
		if finalChunks := apicompat.FinalizeResponsesChatStream(state); len(finalChunks) > 0 && !clientDisconnected {
			for _, chunk := range finalChunks {
				sse, err := apicompat.ChatChunkToSSE(chunk)
				if err != nil {
					continue
				}
				if _, err := fmt.Fprint(c.Writer, sse); err != nil {
					clientDisconnected = true
					logger.L().Info("openai chat_completions stream: client disconnected during final flush",
						zap.String("request_id", requestID),
					)
					break
				}
			}
		}
		// Send [DONE] sentinel
		if !clientDisconnected {
			if _, err := fmt.Fprint(c.Writer, "data: [DONE]\n\n"); err != nil {
				clientDisconnected = true
				logger.L().Info("openai chat_completions stream: client disconnected during done flush",
					zap.String("request_id", requestID),
				)
			}
		}
		if !clientDisconnected {
			c.Writer.Flush()
		}
		return resultWithUsage(), nil
	}

	handleScanErr := func(err error) {
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			logger.L().Warn("openai chat_completions stream: read error",
				zap.Error(err),
				zap.String("request_id", requestID),
			)
		}
	}
	missingTerminalErr := func() (*OpenAIForwardResult, error) {
		return resultWithUsage(), fmt.Errorf("stream usage incomplete: missing terminal event")
	}
	processFrame := func(frame openAICompatSSEFrame) bool {
		payload := openAICompatPayloadWithEventType(frame.Data, frame.EventType)
		if strings.TrimSpace(payload) == "[DONE]" {
			return false
		}
		return processDataLine(payload)
	}

	// Determine keepalive interval
	keepaliveInterval := time.Duration(0)
	if s.cfg != nil && s.cfg.Gateway.StreamKeepaliveInterval > 0 {
		keepaliveInterval = time.Duration(s.cfg.Gateway.StreamKeepaliveInterval) * time.Second
	}

	// No keepalive/timeout: fast synchronous path
	if streamInterval <= 0 && keepaliveInterval <= 0 {
		var parser openAICompatSSEFrameParser
		for scanner.Scan() {
			line := scanner.Text()
			frame, ok := parser.AddLine(line)
			if !ok {
				continue
			}
			if strings.TrimSpace(frame.Data) == "[DONE]" {
				return missingTerminalErr()
			}
			if processFrame(frame) {
				return finalizeStream()
			}
		}
		if err := scanner.Err(); err != nil {
			handleScanErr(err)
			return resultWithUsage(), fmt.Errorf("stream usage incomplete: %w", err)
		}
		if frame, ok := parser.Finish(); ok {
			if strings.TrimSpace(frame.Data) == "[DONE]" {
				return missingTerminalErr()
			}
			if processFrame(frame) {
				return finalizeStream()
			}
		}
		return missingTerminalErr()
	}

	// With keepalive: goroutine + channel + select
	type scanEvent struct {
		line string
		err  error
	}
	events := make(chan scanEvent, 16)
	done := make(chan struct{})
	var lastReadAt int64
	atomic.StoreInt64(&lastReadAt, time.Now().UnixNano())
	sendEvent := func(ev scanEvent) bool {
		select {
		case events <- ev:
			return true
		case <-done:
			return false
		}
	}
	go func() {
		defer close(events)
		for scanner.Scan() {
			atomic.StoreInt64(&lastReadAt, time.Now().UnixNano())
			if !sendEvent(scanEvent{line: scanner.Text()}) {
				return
			}
		}
		if err := scanner.Err(); err != nil {
			_ = sendEvent(scanEvent{err: err})
		}
	}()
	defer close(done)

	var keepaliveTicker *time.Ticker
	if keepaliveInterval > 0 {
		keepaliveTicker = time.NewTicker(keepaliveInterval)
		defer keepaliveTicker.Stop()
	}
	var keepaliveCh <-chan time.Time
	if keepaliveTicker != nil {
		keepaliveCh = keepaliveTicker.C
	}
	lastDataAt := time.Now()
	var parser openAICompatSSEFrameParser

	for {
		select {
		case ev, ok := <-events:
			if !ok {
				if frame, ok := parser.Finish(); ok {
					if strings.TrimSpace(frame.Data) == "[DONE]" {
						return missingTerminalErr()
					}
					if processFrame(frame) {
						return finalizeStream()
					}
				}
				return missingTerminalErr()
			}
			if ev.err != nil {
				handleScanErr(ev.err)
				return resultWithUsage(), fmt.Errorf("stream usage incomplete: %w", ev.err)
			}
			atomic.StoreInt64(&lastReadAt, time.Now().UnixNano())
			lastDataAt = time.Now()
			line := ev.line
			frame, ok := parser.AddLine(line)
			if !ok {
				continue
			}
			if strings.TrimSpace(frame.Data) == "[DONE]" {
				return missingTerminalErr()
			}
			if processFrame(frame) {
				return finalizeStream()
			}

		case <-intervalCh:
			lastRead := time.Unix(0, atomic.LoadInt64(&lastReadAt))
			if time.Since(lastRead) < streamInterval {
				continue
			}
			if clientDisconnected {
				return resultWithUsage(), fmt.Errorf("stream usage incomplete after timeout")
			}
			logger.L().Warn("openai chat_completions stream: data interval timeout",
				zap.String("request_id", requestID),
				zap.String("model", originalModel),
				zap.Duration("interval", streamInterval),
			)
			return resultWithUsage(), fmt.Errorf("stream data interval timeout")

		case <-keepaliveCh:
			if clientDisconnected {
				continue
			}
			if time.Since(lastDataAt) < keepaliveInterval {
				continue
			}
			// Send SSE comment as keepalive
			if _, err := fmt.Fprint(c.Writer, ":\n\n"); err != nil {
				logger.L().Info("openai chat_completions stream: client disconnected during keepalive",
					zap.String("request_id", requestID),
				)
				markOpenAIClientDisconnected(c, &clientDisconnected)
				continue
			}
			c.Writer.Flush()
		}
	}
}

// writeChatCompletionsError writes an error response in OpenAI Chat Completions format.
func writeChatCompletionsError(c *gin.Context, statusCode int, errType, message string) {
	MarkResponseCommitted(c)
	c.JSON(statusCode, gin.H{
		"error": gin.H{
			"type":    errType,
			"message": message,
		},
	})
}
