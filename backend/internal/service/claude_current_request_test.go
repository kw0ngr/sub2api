//go:build unit

package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCurrentClaudePreservesSignedThinkingOnFirstAttempt(t *testing.T) {
	for _, model := range []string{"claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5", "claude-fable-5-2", "claude-mythos-5-2", "claude-opus-5-6", "claude-sonnet-5-6"} {
		body := []byte(`{"model":"` + model + `","thinking":{"type":"adaptive"},"output_config":{"effort":"xhigh"},"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"upstream-signature"},{"type":"text","text":"progress"}]}]}`)
		require.Equal(t, body, FilterThinkingBlocksForModel(body, model), model)
		require.Equal(t, "xhigh", gjson.GetBytes(NormalizeClaudeOutputEffortInBody(body), "output_config.effort").String(), model)
		retry := gjson.ParseBytes(FilterThinkingBlocksForRetryModel(body, model))
		require.False(t, retry.Get("thinking").Exists(), model)
		require.JSONEq(t, `[{"type":"text","text":"progress"}]`, retry.Get("messages.0.content").Raw, model)
		require.Equal(t, "xhigh", retry.Get("output_config.effort").String(), model)
	}
}

func TestClaude56RequestSettings(t *testing.T) {
	for id, name := range map[string]string{"claude-opus-5-6": "Claude Opus 5.6", "claude-sonnet-5-6": "Claude Sonnet 5.6"} {
		model := buildLocalCodexModelFromSpec(localCodexModelSpec{Slug: "alias", MetadataID: id}, 1)
		require.Equal(t, name, model.DisplayName)
		require.Equal(t, 1000000, model.ContextWindow)
		require.Equal(t, "medium", model.DefaultReasoningLevel)
		require.Len(t, model.SupportedReasoningLevels, 5)
		payload, err := createTestPayload(id)
		require.NoError(t, err)
		require.NotContains(t, payload, "temperature")
		body, _ := normalizeClaudeOAuthRequestBody([]byte(`{"messages":[{"role":"user","content":"hi"}]}`), id, claudeOAuthNormalizeOptions{})
		require.False(t, gjson.GetBytes(body, "temperature").Exists())
		require.NoError(t, validateClaude56Request(body, id))
		require.NoError(t, validateClaude56Request([]byte(`{"temperature":null,"top_p":null,"top_k":null,"thinking":{"type":"adaptive","budget_tokens":null},"output_config":{"effort":"xhigh"}}`), id))
		for _, input := range []string{
			`{"thinking":{"type":"disabled"}}`, `{"thinking":{"type":"between_tools"}}`, `{"thinking":{"type":"enabled"}}`,
			`{"thinking":{"type":"adaptive","budget_tokens":10}}`, `{"tool_choice":{"type":"any"}}`, `{"output_config":{"effort":"none"}}`,
			`{"temperature":1}`, `{"temperature":0}`, `{"top_p":0.99}`, `{"top_k":1}`,
		} {
			require.Error(t, validateClaude56Request([]byte(input), id), input)
		}
		for _, tool := range []string{"computer_toolset_20260801", "browser_toolset_20260801"} {
			header := http.Header{"Anthropic-Beta": {"keep," + claude.BetaFineGrainedToolStreaming}}
			tools := []byte(`{"tools":[{"type":"` + tool + `"}]}`)
			filterClaude56ToolsetBeta(header, tools, id)
			require.Equal(t, "keep", getHeaderRaw(header, "anthropic-beta"))
			require.NotContains(t, ResolveBedrockBetaTokens(claude.BetaFineGrainedToolStreaming, tools, "global.anthropic."+id), claude.BetaFineGrainedToolStreaming)
			require.Contains(t, ResolveBedrockBetaTokens(claude.BetaFineGrainedToolStreaming, tools, "claude-opus-4-6"), claude.BetaFineGrainedToolStreaming)
		}
	}
}

func TestClaude56AliasReturns400WithoutUpstream(t *testing.T) {
	for _, model := range []string{"claude-opus-5-6", "claude-sonnet-5-6"} {
		account := &Account{Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{
			"model_mapping": map[string]any{"alias": model},
		}}
		for _, route := range deepSeekCompatTestRoutes() {
			body := strings.Replace(route.body, `"deepseek-v4-flash"`, `"alias","top_k":1`, 1)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			_, err := route.forward(&GatewayService{}, context.Background(), c, account, []byte(body), &ParsedRequest{})
			require.ErrorContains(t, err, "top_k")
			require.Equal(t, 400, rec.Code)
		}
		for _, passthrough := range []bool{false, true} {
			account.Extra = map[string]any{"anthropic_passthrough": passthrough}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
			body := []byte(`{"model":"alias","temperature":1,"messages":[{"role":"user","content":"hi"}]}`)
			_, err := (&GatewayService{}).Forward(context.Background(), c, account, &ParsedRequest{Model: "alias", Body: body})
			require.ErrorContains(t, err, "temperature")
			require.Equal(t, 400, rec.Code)
		}
	}
}

func TestClaude56Bedrock(t *testing.T) {
	for _, id := range []string{"claude-opus-5-6", "claude-sonnet-5-6"} {
		global := "global.anthropic." + id
		account := &Account{Platform: PlatformAnthropic, Type: AccountTypeBedrock, Credentials: map[string]any{"aws_region": "eu-west-1"}}
		for _, req := range []string{id, global, "us.anthropic." + id} {
			resolved, ok := ResolveBedrockModelID(account, req)
			require.True(t, ok)
			if req == id {
				req = global
			}
			require.Equal(t, req, resolved)
		}
		body := []byte(`{"model":"alias","messages":[{"role":"user","content":"hi"}],"thinking":{"type":"enabled","budget_tokens":2048},"output_config":{"effort":"medium","format":{"type":"json_schema","schema":{"type":"object"}}}}`)
		out, err := PrepareBedrockRequestBody(body, global, "")
		require.NoError(t, err)
		require.NoError(t, validateClaude56Request(out, global))
		require.JSONEq(t, `{"type":"adaptive"}`, gjson.GetBytes(out, "thinking").Raw)
		require.JSONEq(t, `{"effort":"medium"}`, gjson.GetBytes(out, "output_config").Raw)
		require.Contains(t, gjson.GetBytes(out, "messages.0.content.1.text").String(), `"type":"object"`)
		out, err = PrepareBedrockRequestBody([]byte(`{"thinking":{"type":"disabled"},"output_config":{"effort":null}}`), global, "")
		require.NoError(t, err)
		require.False(t, gjson.GetBytes(out, "output_config").Exists())
		require.Error(t, validateClaude56Request(out, global))
	}
}

func TestClaude56FastBilling(t *testing.T) {
	const opus = "claude-opus-5-6"
	body := []byte(`{"speed":"fast"}`)
	require.Nil(t, claude56FastTier(body, "claude-sonnet-5-6", "fast"))
	require.Nil(t, claude56FastTier(nil, opus, "fast"))
	require.Nil(t, claude56FastTier(body, opus, "standard"))
	s := &GatewayService{billingService: NewBillingService(&config.Config{}, nil)}
	for _, parse := range []func(string, *ClaudeUsage){s.parseSSEUsage, s.parseSSEUsagePassthrough} {
		var usage ClaudeUsage
		parse(`{"type":"message_start","message":{"usage":{"speed":"fast","input_tokens":100}}}`, &usage)
		parse(`{"type":"message_delta","usage":{"output_tokens":10}}`, &usage)
		require.Equal(t, "fast", usage.Speed)
		parse(`{"type":"message_delta","usage":{"speed":"standard"}}`, &usage)
		require.Equal(t, "standard", usage.Speed)
	}
	usage := parseClaudeUsageFromResponseBody([]byte(`{"usage":{"speed":"fast","input_tokens":100,"output_tokens":10,"cache_read_input_tokens":1000}}`))
	require.Equal(t, "fast", usage.Speed)
	result := &ForwardResult{UpstreamModel: opus, Usage: *usage, ServiceTier: claude56FastTier(body, opus, usage.Speed)}
	cost := s.calculateRecordUsageCost(context.Background(), result, &APIKey{}, opus, 1, &recordUsageOpts{})
	require.InDelta(t, 0.0016, cost.TotalCost, 1e-12)
	result.ServiceTier = claude56FastTier(body, opus, "standard")
	cost = s.calculateRecordUsageCost(context.Background(), result, &APIKey{}, opus, 1, &recordUsageOpts{})
	require.InDelta(t, 0.0008, cost.TotalCost, 1e-12)
}

func TestCurrentClaudeSignatureRetry(t *testing.T) {
	const model = "claude-sonnet-5-5"
	const user = `{"role":"user","content":"Reply with OK only."}`
	const thought = `{"type":"thinking","thinking":"Answer briefly.","signature":"ZmFrZS1zaWduYXR1cmU="}`
	const downgraded = `{"type":"text","text":"Answer briefly."}`
	const tool = `{"type":"tool_use","id":"toolu_signature_probe","name":"probe_result","input":{}}`
	const result = `{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_signature_probe","content":"OK"}]}`
	const tools = `"tools":[{"name":"probe_result","input_schema":{"type":"object","properties":{}}}],`
	const base = `{"model":"` + model + `","stream":true,"max_tokens":128,"output_config":{"effort":"low"},`
	const adaptive = base + `"thinking":{"type":"adaptive"},`
	const contextEdits = `"context_management":{"edits":[{"type":"clear_thinking_20251015"},{"type":"clear_tool_uses_20250919"}]},`
	const retainedEdits = `"context_management":{"edits":[{"type":"clear_tool_uses_20250919"}]},`
	const textHistory = `"messages":[` + user + `,{"role":"assistant","content":[%s,{"type":"text","text":"Earlier reply."}]},` + user + `]}`
	const toolHistory = `"messages":[` + user + `,{"role":"assistant","content":[%s,` + tool + `]},` + result + `]}`

	for _, tt := range []struct {
		name, body, want string
	}{
		{
			name: "ordinary multi-turn history",
			body: adaptive + contextEdits + strings.Replace(textHistory, "%s", thought, 1),
			want: base + retainedEdits + strings.Replace(textHistory, "%s", downgraded, 1),
		},
		{
			name: "tool continuation",
			body: adaptive + tools + strings.Replace(toolHistory, "%s", thought, 1),
			want: base + tools + strings.Replace(toolHistory, "%s", downgraded, 1),
		},
		{
			name: "redacted thinking leaves non-empty content",
			body: adaptive + `"messages":[` + user + `,{"role":"assistant","content":[{"type":"redacted_thinking","data":"opaque"}]},` + user + `]}`,
			want: base + `"messages":[` + user + `,{"role":"assistant","content":[{"type":"text","text":"(assistant content removed)"}]},` + user + `]}`,
		},
		{
			name: "no thinking stays byte-identical",
			body: base + `"messages": [ ` + user + ` ]}`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte(tt.body)
			retry := FilterThinkingBlocksForRetryModel(body, model)
			stronger := FilterSignatureSensitiveBlocksForRetryModel(body, model)
			if tt.want == "" {
				require.Equal(t, body, retry)
				require.Equal(t, body, stronger)
				return
			}
			require.JSONEq(t, tt.want, string(retry))
			if tt.name == "tool continuation" {
				require.JSONEq(t, downgraded, gjson.GetBytes(stronger, "messages.1.content.0").Raw)
				require.Equal(t, "text", gjson.GetBytes(stronger, "messages.1.content.1.type").String())
				require.Equal(t, "text", gjson.GetBytes(stronger, "messages.2.content.0.type").String())
				require.False(t, gjson.GetBytes(stronger, "thinking").Exists())
			} else {
				require.JSONEq(t, tt.want, string(stronger))
			}
		})
	}
}

func TestCurrentClaudeAliasValidationReturns400WithoutUpstream(t *testing.T) {
	for _, route := range deepSeekCompatTestRoutes() {
		body := strings.ReplaceAll(route.body, "deepseek-v4-flash", "client-alias")
		body = strings.ReplaceAll(body, `"max"`, `"none"`)
		account := &Account{Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{
			"model_mapping": map[string]any{"client-alias": "claude-fable-5-2"},
		}}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		result, err := route.forward(&GatewayService{}, context.Background(), c, account, []byte(body), &ParsedRequest{})
		require.Error(t, err)
		require.Nil(t, result)
		require.Equal(t, 400, rec.Code)
		require.Contains(t, rec.Body.String(), "reasoning effort")
	}
}
