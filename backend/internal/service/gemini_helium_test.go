package service

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGeminiHeliumPricing(t *testing.T) {
	billing := NewBillingService(nil, nil)
	tokens := UsageTokens{InputTokens: 1_000_000, CacheReadTokens: 1_000_000, OutputTokens: 1_000_000}
	for _, id := range []string{"gemini-helium", "gemini-4-helium"} {
		price := (&PricingService{}).GetModelPricing(id)
		require.NotNil(t, price)
		require.InDelta(t, 1.5e-6, price.InputCostPerToken, 1e-12)
		for _, tc := range []struct {
			tier, suffix          string
			input, cached, output float64
		}{
			{"", "", 1.5, .075, 7.5},
			{"priority", "-xhigh", 2.7, .135, 13.5},
			{"flex", "-minimal", .75, .0375, 3.75},
		} {
			cost, err := billing.CalculateCostWithServiceTier("models/"+id+tc.suffix, tokens, 1, tc.tier)
			require.NoError(t, err)
			require.InDelta(t, tc.input, cost.InputCost, 1e-9)
			require.InDelta(t, tc.cached, cost.CacheReadCost, 1e-9)
			require.InDelta(t, tc.output, cost.OutputCost, 1e-9)
		}
	}
}

func TestGeminiHeliumCompatibility(t *testing.T) {
	for _, id := range []string{"gemini-helium", "gemini-4-helium"} {
		require.True(t, isGemini4Model("models/"+id))
		for _, tc := range []struct{ effort, want string }{
			{"none", "minimal"}, {"minimal", "minimal"}, {"low", "low"}, {"medium", "medium"},
			{"high", "high"}, {"max", "xhigh"}, {"xhigh", "xhigh"},
		} {
			body, _ := normalizeGeminiOpenAIReasoningEffort([]byte(`{"reasoning":{"effort":"`+tc.effort+`"}}`), id)
			require.Equal(t, tc.want, gjson.GetBytes(body, "reasoning_effort").String())
			require.False(t, gjson.GetBytes(body, "reasoning").Exists())
			cfg := convertClaudeGenerationConfig(map[string]any{
				"output_config": map[string]any{"effort": tc.effort}, "temperature": .5, "top_p": .8,
			}, id)
			require.Equal(t, map[string]any{"thinkingLevel": tc.want}, cfg["thinkingConfig"])
			require.NotContains(t, cfg, "temperature")
			require.NotContains(t, cfg, "topP")
		}
		disabled := map[string]any{"thinking": map[string]any{"type": "disabled"}}
		require.Equal(t, map[string]any{"thinkingLevel": "minimal"}, convertClaudeGenerationConfig(disabled, id)["thinkingConfig"])
		follow := []byte(strings.ReplaceAll(signatureTestFollow, "gemini-3.8-flash", id))
		require.Equal(t, follow, normalizeGeminiOpenAIChatRequest(follow))
	}
	require.False(t, isGemini4Model("gemini-helium-unknown"))
}
