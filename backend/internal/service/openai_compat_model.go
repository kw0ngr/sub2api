package service

import (
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/tidwall/gjson"
)

func isOpenAIGPT6EffortSuffix(suffix string) bool {
	switch suffix {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max":
		return true
	default:
		return false
	}
}

func NormalizeOpenAICompatRequestedModel(model string) string {
	if base := openai.GPT63ModelID(model); base != "" {
		canonical := strings.ToLower(lastOpenAIModelSegment(model))
		canonical = strings.ReplaceAll(canonical, "_", "-")
		if suffix, ok := strings.CutPrefix(canonical, base+"-"); ok && !isOpenAIGPT6EffortSuffix(suffix) && suffix != "openai-compact" {
			return canonical
		}
		return base
	}
	if openai.IsGPT62ModelSpelling(model) {
		return normalizeKnownOpenAICodexModel(model)
	}
	if openai.IsGPT61TerraModelSpelling(model) {
		return "gpt-6.1-terra"
	}
	if openai.IsGPT61SolModelSpelling(model) {
		return "gpt-6.1-sol"
	}
	trimmed := strings.TrimSpace(model)
	if trimmed == "" {
		return ""
	}

	normalized, _, ok := splitOpenAICompatReasoningModel(trimmed)
	if !ok || normalized == "" {
		return trimmed
	}
	return normalized
}

func applyOpenAICompatModelNormalization(req *apicompat.AnthropicRequest) {
	if req == nil {
		return
	}
	if openai.RequiresResponsesForToolCalls(req.Model) {
		canonical := strings.ToLower(lastOpenAIModelSegment(req.Model))
		canonical = strings.ReplaceAll(canonical, "_", "-")
		baseModel := NormalizeOpenAICompatRequestedModel(req.Model)
		if effort, ok := strings.CutPrefix(canonical, baseModel+"-"); ok && isOpenAIGPT6EffortSuffix(effort) {
			req.Model = baseModel
			if req.OutputConfig == nil {
				req.OutputConfig = &apicompat.AnthropicOutputConfig{}
			}
			if req.OutputConfig.Effort == "" {
				req.OutputConfig.Effort = effort
			}
			return
		}
	}

	originalModel := strings.TrimSpace(req.Model)
	if originalModel == "" {
		return
	}

	normalizedModel, derivedEffort, hasReasoningSuffix := splitOpenAICompatReasoningModel(originalModel)
	if hasReasoningSuffix && normalizedModel != "" {
		req.Model = normalizedModel
	}

	if req.OutputConfig != nil && strings.TrimSpace(req.OutputConfig.Effort) != "" {
		return
	}

	claudeEffort := openAIReasoningEffortToClaudeOutputEffort(derivedEffort)
	if claudeEffort == "" {
		return
	}

	if req.OutputConfig == nil {
		req.OutputConfig = &apicompat.AnthropicOutputConfig{}
	}
	req.OutputConfig.Effort = claudeEffort
}

// validateOpenAIModelReasoningCompatRequest runs before any compatibility conversion can
// silently replace or discard an explicit no-reasoning request.
func validateOpenAIModelReasoningCompatRequest(body []byte, upstreamModel string) error {
	if !openai.IsGPT63ModelSpelling(upstreamModel) && !openai.IsGPT62ModelSpelling(upstreamModel) && !openai.IsGPT61SolModelSpelling(upstreamModel) && !openai.IsChatLatestModelSpelling(upstreamModel) {
		return nil
	}
	for _, path := range []string{"reasoning.effort", "reasoning_effort", "output_config.effort"} {
		if err := openai.ValidateModelReasoningEffort(upstreamModel, gjson.GetBytes(body, path).String()); err != nil {
			return err
		}
	}
	if strings.EqualFold(gjson.GetBytes(body, "thinking.type").String(), "disabled") {
		return openai.ValidateModelReasoningEffort(upstreamModel, "none")
	}
	requestedModel := strings.ToLower(strings.TrimSpace(gjson.GetBytes(body, "model").String()))
	for _, effort := range []string{"none", "minimal"} {
		if strings.HasSuffix(requestedModel, "-"+effort) {
			return openai.ValidateModelReasoningEffort(upstreamModel, effort)
		}
	}
	return nil
}

func applyMappedAnthropicReasoningEffort(reasoning *apicompat.ResponsesReasoning, model string, req *apicompat.AnthropicRequest) {
	if reasoning == nil {
		return
	}
	if !strings.HasPrefix(strings.ToLower(lastSegment(model)), "deepseek-") {
		if req.OutputConfig != nil && normalizeEffortToken(req.OutputConfig.Effort) == "max" && openAIModelSupportsMaxReasoning(model) {
			reasoning.Effort = "max"
		}
		return
	}
	if req.Thinking != nil && req.Thinking.Type == "disabled" {
		reasoning.Effort = "none"
		return
	}
	if req.OutputConfig != nil && strings.TrimSpace(req.OutputConfig.Effort) != "" {
		// The generic Anthropic converter has already changed max to xhigh.
		reasoning.Effort = req.OutputConfig.Effort
	}
	// DeepSeek's Messages bridge must not inherit the generic "medium" default.
	reasoning.Effort = normalizeDeepSeekReasoningEffort(reasoning.Effort)
}

func normalizeDeepSeekReasoningEffort(effort string) string {
	switch normalizeEffortToken(effort) {
	case "medium", "high", "xhigh", "extrahigh":
		return "high"
	case "max", "ultra":
		return "max"
	case "low", "minimal":
		return "low"
	case "none":
		return "none"
	default:
		return effort
	}
}

func splitOpenAICompatReasoningModel(model string) (normalizedModel string, reasoningEffort string, ok bool) {
	trimmed := strings.TrimSpace(model)
	if trimmed == "" {
		return "", "", false
	}

	modelID := trimmed
	if strings.Contains(modelID, "/") {
		parts := strings.Split(modelID, "/")
		modelID = parts[len(parts)-1]
	}
	modelID = strings.TrimSpace(modelID)
	if !strings.HasPrefix(strings.ToLower(modelID), "gpt-") {
		return trimmed, "", false
	}

	parts := strings.FieldsFunc(strings.ToLower(modelID), func(r rune) bool {
		switch r {
		case '-', '_', ' ':
			return true
		default:
			return false
		}
	})
	if len(parts) == 0 {
		return trimmed, "", false
	}

	last := strings.NewReplacer("-", "", "_", "", " ", "").Replace(parts[len(parts)-1])
	switch last {
	case "none", "minimal":
	case "low", "medium", "high":
		reasoningEffort = last
	case "xhigh", "extrahigh":
		reasoningEffort = "xhigh"
	default:
		return trimmed, "", false
	}

	return normalizeCodexModel(modelID), reasoningEffort, true
}

func openAIReasoningEffortToClaudeOutputEffort(effort string) string {
	switch strings.TrimSpace(effort) {
	case "low", "medium", "high":
		return effort
	case "xhigh":
		return "max"
	default:
		return ""
	}
}
