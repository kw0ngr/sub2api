package service

import (
	"os"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestCurrentClaudePricingFallbacksAndOverrides(t *testing.T) {
	for _, tc := range []struct {
		model                            string
		input, output, read, write, hour float64
	}{
		{"claude-fable-5-2", 8, 40, .2, 10, 16},
		{"claude-mythos-5-2", 8, 40, .2, 10, 16},
		{"claude-opus-5-6", 4, 20, .2, 5, 8},
		{"claude-sonnet-5-6", 2, 10, .1, 2.5, 4},
		{"claude-opus-5-5", 4, 20, .2, 5, 8},
		{"claude-sonnet-5-5", 2, 10, .1, 2.5, 4},
		{"claude-haiku-5-5", .1, .5, .01, .125, .2},
	} {
		t.Run(tc.model, func(t *testing.T) {
			for _, prefix := range []string{"", "models/", "anthropic/", "global.anthropic."} {
				for _, catalog := range []*PricingService{nil, {pricingData: map[string]*LiteLLMModelPricing{}}} {
					p, err := NewBillingService(&config.Config{}, catalog).GetModelPricing(prefix + tc.model)
					require.NoError(t, err)
					require.InDelta(t, tc.input/1e6, p.InputPricePerToken, 1e-12)
					require.InDelta(t, tc.output/1e6, p.OutputPricePerToken, 1e-12)
					require.InDelta(t, tc.read/1e6, p.CacheReadPricePerToken, 1e-12)
					require.InDelta(t, tc.write/1e6, p.CacheCreation5mPrice, 1e-12)
					require.InDelta(t, tc.hour/1e6, p.CacheCreation1hPrice, 1e-12)
					require.True(t, p.SupportsCacheBreakdown)
				}
			}
			custom := &LiteLLMModelPricing{OutputCostPerToken: 7e-6}
			catalog := &PricingService{pricingData: map[string]*LiteLLMModelPricing{tc.model: custom}}
			require.Same(t, custom, catalog.GetModelPricing(tc.model))
		})
	}
	for _, model := range []string{"claude-fable-5-20", "claude-fable-5-2-preview", "claude-sonnet-5-5-preview", "gpt-5.6-sol"} {
		require.Nil(t, currentClaudePricing(model), model)
	}
	p := currentClaudeBillingPricing("claude-haiku-5-5")
	require.Equal(t, 100000, p.LongContextInputThreshold)
	require.Equal(t, 5.0, p.LongContextInputMultiplier)
	require.Equal(t, 5.0, p.LongContextOutputMultiplier)
	require.Zero(t, currentClaudeBillingPricing("claude-fable-5-2").LongContextInputThreshold)
}

func TestClaude56CatalogAndFallback(t *testing.T) {
	data, err := os.ReadFile("../../resources/model-pricing/model_prices_and_context_window.json")
	require.NoError(t, err)
	s := &PricingService{}
	s.pricingData, err = s.parsePricingData(data)
	require.NoError(t, err)
	for model, input := range map[string]float64{"claude-opus-5-6": 4e-6, "claude-sonnet-5-6": 2e-6} {
		entry := s.pricingData[model]
		require.NotNil(t, entry)
		require.Equal(t, input, entry.InputCostPerToken)
		require.InDelta(t, input/20, entry.CacheReadInputTokenCost, 1e-15)
		require.Same(t, entry, s.GetModelPricing("publishers/anthropic/models/"+model+"-high"))
	}
	require.Same(t, s.pricingData["claude-opus-5-6"], s.GetModelPricing("anthropic/claude-opus-5.6"))
	require.Equal(t, 2.0, s.pricingData["claude-opus-5-6"].FastMultiplier)
	s.pricingData = map[string]*LiteLLMModelPricing{
		"claude-opus-5": {InputCostPerToken: 9}, "claude-opus-5-5": {InputCostPerToken: 8},
		"claude-sonnet-5-5": {InputCostPerToken: 7},
	}
	for _, catalog := range []*PricingService{nil, s} {
		billing := NewBillingService(&config.Config{}, catalog)
		for model, input := range map[string]float64{"claude-opus-5-6-medium": 4e-6, "anthropic/claude-sonnet-5.6-low": 2e-6} {
			p, err := billing.GetModelPricing(model)
			require.NoError(t, err)
			require.Equal(t, input, p.InputPricePerToken)
		}
	}
}
