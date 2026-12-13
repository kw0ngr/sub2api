package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResponsesToAnthropic_RaisesMaxTokensAboveThinkingBudget(t *testing.T) {
	for _, tc := range []struct {
		name       string
		effort     string
		maxOut     *int
		wantBudget int
		wantMaxTok int
	}{
		{
			name:       "high effort raises default 8192 above 10240 budget",
			effort:     "high",
			wantBudget: 10240,
			wantMaxTok: 11240,
		},
		{
			name:       "max effort raises default 8192 above 32768 budget",
			effort:     "max",
			wantBudget: 32768,
			wantMaxTok: 33768,
		},
		{
			name:       "medium effort keeps default 8192 above 4096 budget",
			effort:     "medium",
			wantBudget: 4096,
			wantMaxTok: 8192,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := ResponsesToAnthropicRequest(&ResponsesRequest{
				Model:           "claude-sonnet-4-5-20250929",
				Input:           json.RawMessage(`"hello"`),
				MaxOutputTokens: tc.maxOut,
				Reasoning:       &ResponsesReasoning{Effort: tc.effort},
			})
			require.NoError(t, err)
			require.NotNil(t, out.Thinking)
			require.Equal(t, "enabled", out.Thinking.Type)
			require.Equal(t, tc.wantBudget, out.Thinking.BudgetTokens)
			require.Equal(t, tc.wantMaxTok, out.MaxTokens)
		})
	}
}
