package service

import (
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/tidwall/gjson"
)

func claude56FastTier(body []byte, model, responseSpeed string) *string {
	if claude.Claude56ModelID(model) != "claude-opus-5-6" || gjson.GetBytes(body, "speed").String() != "fast" {
		return nil
	}
	// 上游可降级为标准速度；不能仅凭响应或 beta 头提高用户费率。
	if responseSpeed != "" && responseSpeed != "fast" {
		return nil
	}
	tier := "fast"
	return &tier
}

func (s *BillingService) claude56FastMultiplier(model string) float64 {
	if s.pricingService != nil {
		if p := s.pricingService.GetModelPricing(model); p != nil && p.FastMultiplier > 0 {
			return p.FastMultiplier
		}
	}
	return 2
}

func claude56PricingID(model string) string {
	id := lastSegment(strings.ToLower(strings.TrimSpace(model)))
	for _, tier := range []string{"-low", "-medium", "-high", "-xhigh", "-max"} {
		if base, ok := strings.CutSuffix(id, tier); ok {
			id = base
			break
		}
	}
	return claude.Claude56ModelID(id)
}

func currentClaudePricing(model string) *LiteLLMModelPricing {
	id := claude56PricingID(model)
	var input, output, read, write, hour float64
	switch {
	case claude.IsFable52(model), claude.IsMythos52(model):
		input, output, read, write, hour = 8, 40, .2, 10, 16
	case id == "claude-opus-5-6", claude.IsOpus55(model):
		input, output, read, write, hour = 4, 20, .2, 5, 8
	case id == "claude-sonnet-5-6", claude.IsSonnet55(model):
		input, output, read, write, hour = 2, 10, .1, 2.5, 4
	case claude.IsHaiku55(model):
		input, output, read, write, hour = .1, .5, .01, .125, .2
	default:
		return nil
	}
	p := &LiteLLMModelPricing{
		InputCostPerToken: input / 1e6, OutputCostPerToken: output / 1e6,
		CacheReadInputTokenCost: read / 1e6, CacheCreationInputTokenCost: write / 1e6,
		CacheCreationInputTokenCostAbove1hr: hour / 1e6,
		LiteLLMProvider:                     "anthropic", Mode: "chat", SupportsPromptCaching: true,
	}
	if claude.IsHaiku55(model) {
		p.LongContextInputTokenThreshold = 100000
		p.LongContextInputCostMultiplier = 5
		p.LongContextOutputCostMultiplier = 5
	}
	return p
}

func currentClaudeBillingPricing(model string) *ModelPricing {
	p := currentClaudePricing(model)
	if p == nil {
		return nil
	}
	return &ModelPricing{
		InputPricePerToken: p.InputCostPerToken, OutputPricePerToken: p.OutputCostPerToken,
		CacheReadPricePerToken: p.CacheReadInputTokenCost, CacheCreationPricePerToken: p.CacheCreationInputTokenCost,
		CacheCreation5mPrice: p.CacheCreationInputTokenCost, CacheCreation1hPrice: p.CacheCreationInputTokenCostAbove1hr,
		SupportsCacheBreakdown: true, LongContextInputThreshold: p.LongContextInputTokenThreshold,
		LongContextInputMultiplier: p.LongContextInputCostMultiplier, LongContextOutputMultiplier: p.LongContextOutputCostMultiplier,
	}
}
