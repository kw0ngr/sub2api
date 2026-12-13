package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGPT63AstraRoutingMetadataReasoningAndPricing(t *testing.T) {
	model := "gpt-6.3-astra"
	for _, alias := range []string{model, "openai/" + model + "-max", strings.ToUpper(strings.ReplaceAll(model, "-", "_"))} {
		require.Equal(t, model, normalizeKnownOpenAICodexModel(alias))
		require.Equal(t, model, NormalizeOpenAICompatRequestedModel(alias))
		require.Equal(t, "max", normalizeOpenAIReasoningEffortForModel("max", alias))
		require.True(t, openai.RequiresResponsesForToolCalls(alias))
	}
	// Dated snapshots preserve their dated model ID on compat normalization while still
	// resolving to gpt-6.3-astra for pricing/metadata/effort validation.
	require.Equal(t, "gpt-6.3-astra-2026-12-10", NormalizeOpenAICompatRequestedModel("gpt-6.3-astra-2026-12-10"))
	require.Equal(t, "gpt-6.3-astra", openai.GPT63ModelID("gpt-6.3-astra-2026-12-10"))
	require.Empty(t, normalizeKnownOpenAICodexModel("gpt-6.3-astra-preview"))

	for _, effort := range []string{"low", "medium", "high", "xhigh", "max"} {
		require.NoError(t, openai.ValidateModelReasoningEffort(model, effort))
	}
	for _, effort := range []string{"none", "minimal"} {
		require.Error(t, openai.ValidateModelReasoningEffort(model, effort))
		require.Error(t, validateOpenAIModelReasoningCompatRequest([]byte(`{"thinking":{"type":"disabled"}}`), model))
	}

	meta := buildLocalCodexModelFromSpec(localCodexModelSpec{Slug: model, MetadataID: model, ForceAPIKey: true}, 0)
	require.Equal(t, model, meta.Slug)
	require.Equal(t, "GPT-6.3 Astra", meta.DisplayName)
	require.Equal(t, 1050000, meta.ContextWindow)
	require.Equal(t, "medium", meta.DefaultReasoningLevel)
	levels := make([]string, 0, len(meta.SupportedReasoningLevels))
	for _, l := range meta.SupportedReasoningLevels {
		levels = append(levels, l.Effort)
	}
	require.Equal(t, []string{"low", "medium", "high", "xhigh", "max"}, levels)
	require.True(t, meta.SupportsSearchTool)
	require.True(t, meta.SupportsImageDetailOriginal)
	require.Equal(t, "text_and_image", meta.WebSearchToolType)
	require.Equal(t, []string{"low", "max"}, normalizeSnapshotReasoningLevelsForModel(model, []string{"none", "max", "low"}))

	cc, err := apicompat.ChatCompletionsToResponses(&apicompat.ChatCompletionsRequest{
		Model:           model,
		ReasoningEffort: "max",
		Messages:        []apicompat.ChatMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	})
	require.NoError(t, err)
	require.Equal(t, "max", cc.Reasoning.Effort)

	anth, err := apicompat.AnthropicToResponses(&apicompat.AnthropicRequest{
		Model:        model,
		MaxTokens:    1024,
		Messages:     []apicompat.AnthropicMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		OutputConfig: &apicompat.AnthropicOutputConfig{Effort: "max"},
	})
	require.NoError(t, err)
	require.Equal(t, "max", anth.Reasoning.Effort)

	p := (&PricingService{}).GetModelPricing(model)
	require.NotNil(t, p)
	input, cached, write, output := 8e-6, .4e-6, 10e-6, 40e-6
	require.InDelta(t, input, p.InputCostPerToken, 1e-12)
	require.InDelta(t, cached, p.CacheReadInputTokenCost, 1e-12)
	require.InDelta(t, write, p.CacheCreationInputTokenCost, 1e-12)
	require.InDelta(t, output, p.OutputCostPerToken, 1e-12)

	billing := NewBillingService(nil, nil)
	b, err := billing.GetModelPricing(model)
	require.NoError(t, err)
	require.Equal(t, input, b.InputPricePerToken)
	require.Equal(t, 272000, b.LongContextInputThreshold)
	cost, err := billing.CalculateCost(model, UsageTokens{InputTokens: 300000, OutputTokens: 1000}, 1)
	require.NoError(t, err)
	require.InDelta(t, 300000*input*2, cost.InputCost, 1e-9)
	require.InDelta(t, 1000*output*1.5, cost.OutputCost, 1e-9)
}

func TestGPT63AstraChatToolCallsUseResponsesAndPreserveMax(t *testing.T) {
	model := "gpt-6.3-astra"
	cfg := &config.Config{}
	up := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: 200,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_test\",\"status\":\"completed\",\"model\":\"" + model + "\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"OK\"}]}],\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n")),
	}}
	svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: up}
	account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1, Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://example.com/v1"}, Extra: map[string]any{"openai_responses_mode": "force_responses"}}
	b := []byte(`{"model":"` + model + `","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"max","temperature":0.7,"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object","properties":{}}}}]}`)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(b)))
	_, err := svc.ForwardAsChatCompletions(context.Background(), c, account, b, "", "")
	require.NoError(t, err)
	require.True(t, strings.HasSuffix(up.lastReq.URL.Path, "/responses"))
	require.Equal(t, model, gjson.GetBytes(up.lastBody, "model").String())
	require.Equal(t, "max", gjson.GetBytes(up.lastBody, "reasoning.effort").String())
	require.False(t, gjson.GetBytes(up.lastBody, "temperature").Exists())
}

func TestOpenAIResponsesCompletedReasoningOnlyIsEmpty(t *testing.T) {
	// Reasoning-only output with usage and "error": null must be treated as empty silent refusal (#9224).
	reasoningOnly := []byte(`{"type":"response.completed","response":{"id":"resp_1","status":"completed","error":null,"output":[{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"thinking"}]}],"usage":{"input_tokens":10,"output_tokens":50}}}`)
	require.True(t, openAIResponsesCompletedEventIsEmpty(reasoningOnly, true))

	// Message with visible output_text is not empty.
	withMessage := []byte(`{"type":"response.completed","response":{"id":"resp_2","status":"completed","error":null,"output":[{"type":"reasoning","id":"rs_1"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}],"usage":{"input_tokens":10,"output_tokens":50}}}`)
	require.False(t, openAIResponsesCompletedEventIsEmpty(withMessage, true))

	// Non-null error object must not be classified as empty.
	withError := []byte(`{"type":"response.completed","response":{"id":"resp_3","status":"failed","error":{"message":"boom"},"output":[]}}`)
	require.False(t, openAIResponsesCompletedEventIsEmpty(withError, false))
}

func TestHandleNonStreamingResponseJSONWithEventStreamContentType(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := `{"id":"resp_json_sse","object":"response","status":"completed","model":"gpt-6.3-astra","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}],"usage":{"input_tokens":12,"output_tokens":5}}`

	t.Run("standard", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream; charset=utf-8"}},
			Body:       io.NopCloser(strings.NewReader(body)),
		}
		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		usage, err := svc.handleNonStreamingResponse(context.Background(), resp, c, &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}, "gpt-6.3-astra", "gpt-6.3-astra")
		require.NoError(t, err)
		require.Equal(t, 12, usage.InputTokens)
		require.Equal(t, 5, usage.OutputTokens)
		require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	})

	t.Run("passthrough", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(body)),
		}
		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		usage, err := svc.handleNonStreamingResponsePassthrough(context.Background(), resp, c, &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}, "gpt-6.3-astra", "gpt-6.3-astra")
		require.NoError(t, err)
		require.Equal(t, 12, usage.InputTokens)
		require.Equal(t, 5, usage.OutputTokens)
		require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	})
}

type panickingReadCloser struct{}

func (panickingReadCloser) Read([]byte) (int, error) { panic("simulated reader panic") }
func (panickingReadCloser) Close() error             { return nil }

func TestHandleStreamingResponseRecoversSSEPanic(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	cfg := &config.Config{}
	cfg.Gateway.StreamDataIntervalTimeout = 5
	svc := &OpenAIGatewayService{cfg: cfg}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       panickingReadCloser{},
	}
	account := &Account{ID: 99, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	_, err := svc.handleStreamingResponse(context.Background(), resp, c, account, time.Now(), "gpt-6.3-astra", "gpt-6.3-astra")
	require.True(t, errors.Is(err, errOpenAISSEPanic), "expected errOpenAISSEPanic, got %v", err)
}
