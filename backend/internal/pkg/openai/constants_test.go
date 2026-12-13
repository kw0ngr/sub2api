package openai

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDefaultModels_AdvertisesGPT6AstraExactlyOnce(t *testing.T) {
	// Given
	counts := map[string]int{}

	// When
	for _, model := range DefaultModels {
		counts[model.ID]++
	}

	// Then
	require.Equal(t, 1, counts["gpt-6-astra"])
	require.Zero(t, counts["gpt-6"])
}

func TestDefaultModels_AdvertisesGPT6SolAndLuna(t *testing.T) {
	counts := map[string]int{}
	for _, model := range DefaultModels {
		counts[model.ID]++
	}
	require.Equal(t, 1, counts["gpt-6-sol"])
	require.Equal(t, 1, counts["gpt-6-luna"])
}

func TestGPT61SolIdentityAndReasoning(t *testing.T) {
	counts := 0
	for _, model := range DefaultModels {
		if model.ID == "gpt-6.1-sol" {
			counts++
		}
	}
	require.Equal(t, 1, counts)
	for _, model := range []string{"gpt-6.1-sol", "openai/gpt-6.1-sol-max", "GPT_6.1_SOL", "gpt-6.1-sol-none"} {
		require.True(t, IsGPT61SolModelSpelling(model), model)
	}
	for _, model := range []string{"gpt-6.1", "gpt-6.1-solitude", "gpt-6-sol", "gpt-6.1-sol-preview"} {
		require.False(t, IsGPT61SolModelSpelling(model), model)
	}
	for _, effort := range []string{"", "low", "medium", "high", "xhigh", "max"} {
		require.NoError(t, ValidateGPT61SolReasoningEffort("gpt-6.1-sol", effort))
	}
	for _, effort := range []string{"none", "minimal"} {
		require.ErrorContains(t, ValidateGPT61SolReasoningEffort("gpt-6.1-sol", effort), "does not support")
		require.NoError(t, ValidateGPT61SolReasoningEffort("gpt-6-sol", effort))
	}
}

func TestChatLatestFixedReasoningDoesNotChangeSolMax(t *testing.T) {
	for _, model := range []string{"chat-latest", "openai/chat-latest", "CHAT_LATEST"} {
		require.True(t, IsChatLatestModelSpelling(model))
		require.NoError(t, ValidateModelReasoningEffort(model, ""))
		require.NoError(t, ValidateModelReasoningEffort(model, "medium"))
		require.ErrorContains(t, ValidateModelReasoningEffort(model, "max"), "only supports")
		require.ErrorContains(t, ValidateModelReasoningEffort(model, "none"), "only supports")
	}
	require.NoError(t, ValidateModelReasoningEffort("gpt-6.1-sol", "max"))
	require.NoError(t, ValidateModelReasoningEffort("gpt-5.6-sol", "max"))
	require.ErrorContains(t, ValidateModelReasoningEffort("gpt-6.1-sol", "none"), "does not support")
}

func TestGPT63AstraIdentityAndReasoning(t *testing.T) {
	counts := 0
	for _, model := range DefaultModels {
		if model.ID == "gpt-6.3-astra" {
			counts++
		}
	}
	require.Equal(t, 1, counts)
	for _, model := range []string{"gpt-6.3-astra", "openai/gpt-6.3-astra-max", "GPT_6.3_ASTRA", "gpt-6.3-astra-2026-12-10", "gpt-6.3-astra-openai-compact"} {
		require.Equal(t, "gpt-6.3-astra", GPT63ModelID(model), model)
		require.True(t, RequiresResponsesForToolCalls(model), model)
	}
	for _, model := range []string{"gpt-6.3", "gpt-6.3-sol", "gpt-6.3-aster", "gpt-6.3-astra-preview"} {
		require.Empty(t, GPT63ModelID(model), model)
	}
	for _, effort := range []string{"", "low", "medium", "high", "xhigh", "max"} {
		require.NoError(t, ValidateModelReasoningEffort("gpt-6.3-astra", effort))
	}
	for _, effort := range []string{"none", "minimal"} {
		require.ErrorContains(t, ValidateModelReasoningEffort("gpt-6.3-astra", effort), "does not support")
	}
}
