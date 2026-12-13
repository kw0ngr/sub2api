// Package openai provides helpers and types for OpenAI API integration.
package openai

import (
	_ "embed"
	"fmt"
	"strings"
)

// Model represents an OpenAI model
type Model struct {
	ID          string `json:"id"`
	Object      string `json:"object"`
	Created     int64  `json:"created"`
	OwnedBy     string `json:"owned_by"`
	Type        string `json:"type"`
	DisplayName string `json:"display_name"`
}

// DefaultModels OpenAI models list
var DefaultModels = []Model{
	{ID: "gpt-6.3-astra", Object: "model", Created: 1796947200, OwnedBy: "openai", Type: "model", DisplayName: "GPT-6.3 Astra"},
	{ID: "gpt-6.2-sol", Object: "model", Created: 1794931200, OwnedBy: "openai", Type: "model", DisplayName: "GPT-6.2 Sol"},
	{ID: "gpt-6.2-astra", Object: "model", Created: 1794931200, OwnedBy: "openai", Type: "model", DisplayName: "GPT-6.2 Astra"},
	{ID: "gpt-6-astra", Object: "model", Created: 1783555200, OwnedBy: "openai", Type: "model", DisplayName: "GPT-6 Astra"},
	{ID: "gpt-6.1-terra", Object: "model", Created: 1791908780, OwnedBy: "openai", Type: "model", DisplayName: "GPT-6.1 Terra"},
	{ID: "gpt-6.1-sol", Object: "model", Created: 1790640000, OwnedBy: "openai", Type: "model", DisplayName: "GPT-6.1 Sol"},
	{ID: "gpt-6-sol", Object: "model", Created: 1790035200, OwnedBy: "openai", Type: "model", DisplayName: "GPT-6 Sol"},
	{ID: "gpt-6-luna", Object: "model", Created: 1790035200, OwnedBy: "openai", Type: "model", DisplayName: "GPT-6 Luna"},
	{ID: "chat-latest", Object: "model", Created: 1791331200, OwnedBy: "openai", Type: "model", DisplayName: "Chat Latest"},
	{ID: "gpt-5.6-sol", Object: "model", Created: 1780876800, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5.6 Sol"},
	{ID: "gpt-5.6-terra", Object: "model", Created: 1780876800, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5.6 Terra"},
	{ID: "gpt-5.6-luna", Object: "model", Created: 1780876800, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5.6 Luna"},
	{ID: "gpt-5.5", Object: "model", Created: 1776873600, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5.5"},
	{ID: "gpt-5.4", Object: "model", Created: 1738368000, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5.4"},
	{ID: "gpt-5.4-mini", Object: "model", Created: 1738368000, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5.4 Mini"},
	{ID: "gpt-5.4-nano", Object: "model", Created: 1738368000, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5.4 Nano"},
	{ID: "gpt-5.3-codex", Object: "model", Created: 1735689600, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5.3 Codex"},
	{ID: "gpt-5.3-codex-spark", Object: "model", Created: 1735689600, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5.3 Codex Spark"},
	{ID: "codex-auto-review", Object: "model", Created: 1776902400, OwnedBy: "openai", Type: "model", DisplayName: "Codex Auto Review"},
	{ID: "gpt-5.2", Object: "model", Created: 1733875200, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5.2"},
	{ID: "gpt-5.2-codex", Object: "model", Created: 1733011200, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5.2 Codex"},
	{ID: "gpt-5.1-codex-max", Object: "model", Created: 1730419200, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5.1 Codex Max"},
	{ID: "gpt-5.1-codex", Object: "model", Created: 1730419200, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5.1 Codex"},
	{ID: "gpt-5.1", Object: "model", Created: 1731456000, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5.1"},
	{ID: "gpt-5.1-codex-mini", Object: "model", Created: 1730419200, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5.1 Codex Mini"},
	{ID: "gpt-5", Object: "model", Created: 1722988800, OwnedBy: "openai", Type: "model", DisplayName: "GPT-5"},
}

// DefaultModelIDs returns the default model ID list
func DefaultModelIDs() []string {
	ids := make([]string, len(DefaultModels))
	for i, m := range DefaultModels {
		ids[i] = m.ID
	}
	return ids
}

// DefaultTestModel is retained for ChatGPT/Codex OAuth probes.
const DefaultTestModel = "gpt-5.1-codex"

// API keys use a published API model, not a retired ChatGPT/Codex identifier.
const DefaultAPIKeyTestModel = "gpt-4o-mini"

// DefaultInstructions default instructions for non-Codex CLI requests
// Content loaded from instructions.txt at compile time
//
//go:embed instructions.txt
var DefaultInstructions string

// IsGPT61SolModelSpelling recognizes the published ID and supported local aliases.
func IsGPT61SolModelSpelling(model string) bool {
	model = strings.ToLower(strings.TrimSpace(model))
	if idx := strings.LastIndexByte(model, '/'); idx >= 0 {
		model = model[idx+1:]
	}
	model = strings.ReplaceAll(model, "_", "-")
	if model == "gpt-6.1-sol" {
		return true
	}
	suffix, ok := strings.CutPrefix(model, "gpt-6.1-sol-")
	if !ok {
		return false
	}
	switch suffix {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max", "openai-compact":
		return true
	default:
		return false
	}
}

// IsGPT61TerraModelSpelling recognizes the official ID and supported effort aliases.
func IsGPT61TerraModelSpelling(model string) bool {
	model = strings.ToLower(strings.TrimSpace(model))
	if idx := strings.LastIndexByte(model, '/'); idx >= 0 {
		model = model[idx+1:]
	}
	model = strings.ReplaceAll(model, "_", "-")
	if model == "gpt-6.1-terra" {
		return true
	}
	suffix, ok := strings.CutPrefix(model, "gpt-6.1-terra-")
	if !ok {
		return false
	}
	switch suffix {
	case "none", "low", "medium", "high", "xhigh", "max", "openai-compact":
		return true
	default:
		return false
	}
}

func RequiresResponsesForToolCalls(model string) bool {
	return IsGPT63ModelSpelling(model) || IsGPT62ModelSpelling(model) || IsGPT61SolModelSpelling(model) || IsGPT61TerraModelSpelling(model)
}

func isGPT6DateSuffix(suffix string) bool {
	if len(suffix) != 10 || suffix[4] != '-' || suffix[7] != '-' {
		return false
	}
	for i := 0; i < len(suffix); i++ {
		if i == 4 || i == 7 {
			continue
		}
		if suffix[i] < '0' || suffix[i] > '9' {
			return false
		}
	}
	return true
}

// GPT63ModelID returns the canonical published model ID for GPT-6.3 Astra
// including dated snapshots and local effort/compact spellings.
func GPT63ModelID(model string) string {
	model = strings.ToLower(strings.TrimSpace(model))
	if idx := strings.LastIndexByte(model, '/'); idx >= 0 {
		model = model[idx+1:]
	}
	model = strings.ReplaceAll(model, "_", "-")
	if model == "gpt-6.3-astra" {
		return "gpt-6.3-astra"
	}
	if suffix, ok := strings.CutPrefix(model, "gpt-6.3-astra-"); ok {
		switch suffix {
		case "none", "minimal", "low", "medium", "high", "xhigh", "max", "openai-compact":
			return "gpt-6.3-astra"
		}
		if isGPT6DateSuffix(suffix) {
			return "gpt-6.3-astra"
		}
	}
	return ""
}

func IsGPT63ModelSpelling(model string) bool {
	return GPT63ModelID(model) != ""
}

func IsGPT62ModelSpelling(model string) bool {
	model = strings.ToLower(strings.TrimSpace(model))
	if idx := strings.LastIndexByte(model, '/'); idx >= 0 {
		model = model[idx+1:]
	}
	model = strings.ReplaceAll(model, "_", "-")
	for _, base := range []string{"gpt-6.2-sol", "gpt-6.2-astra"} {
		if model == base {
			return true
		}
		if suffix, ok := strings.CutPrefix(model, base+"-"); ok {
			switch suffix {
			case "none", "minimal", "low", "medium", "high", "xhigh", "max", "openai-compact":
				return true
			}
		}
	}
	return false
}

// ValidateGPT61SolReasoningEffort keeps unsupported no-reasoning requests visible to callers.
func ValidateGPT61SolReasoningEffort(model, effort string) error {
	if IsGPT61SolModelSpelling(model) {
		switch strings.ToLower(strings.TrimSpace(effort)) {
		case "none", "minimal":
			return fmt.Errorf("gpt-6.1-sol does not support reasoning effort %q; use low, medium, high, xhigh or max", effort)
		}
	}
	return nil
}

func IsChatLatestModelSpelling(model string) bool {
	model = strings.ToLower(strings.TrimSpace(model))
	if idx := strings.LastIndexByte(model, '/'); idx >= 0 {
		model = model[idx+1:]
	}
	return strings.ReplaceAll(model, "_", "-") == "chat-latest"
}

func ValidateModelReasoningEffort(model, effort string) error {
	if base := GPT63ModelID(model); base != "" {
		switch strings.ToLower(strings.TrimSpace(effort)) {
		case "none", "minimal":
			return fmt.Errorf("%s does not support reasoning effort %q; use low, medium, high, xhigh or max", base, effort)
		}
	}
	if IsGPT62ModelSpelling(model) {
		switch strings.ToLower(strings.TrimSpace(effort)) {
		case "none", "minimal":
			return fmt.Errorf("%s does not support reasoning effort %q; use low, medium, high, xhigh or max", model, effort)
		}
	}
	if err := ValidateGPT61SolReasoningEffort(model, effort); err != nil {
		return err
	}
	if IsChatLatestModelSpelling(model) && strings.TrimSpace(effort) != "" && !strings.EqualFold(strings.TrimSpace(effort), "medium") {
		return fmt.Errorf("chat-latest only supports reasoning effort \"medium\"; omit reasoning to use the upstream default")
	}
	return nil
}
