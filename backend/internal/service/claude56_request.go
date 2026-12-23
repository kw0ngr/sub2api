package service

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/tidwall/gjson"
)

func validateClaude56Request(body []byte, model string) error {
	id := claude.Claude56ModelID(model)
	if id == "" {
		return nil
	}
	for _, field := range []string{"temperature", "top_p", "top_k", "thinking.budget_tokens"} {
		if gjson.GetBytes(body, field).Type != gjson.Null {
			return fmt.Errorf("%s does not support %s; omit it", id, field)
		}
	}
	if mode := gjson.GetBytes(body, "thinking.type").String(); mode != "" && mode != "adaptive" {
		return fmt.Errorf("%s requires adaptive thinking; omit thinking or use thinking.type=adaptive", id)
	}
	if effort := gjson.GetBytes(body, "output_config.effort"); effort.Type != gjson.Null &&
		!slices.Contains(claude.EffortLevelsForModel(id), strings.ToLower(strings.TrimSpace(effort.String()))) {
		return fmt.Errorf("%s requires output_config.effort to be low, medium, high, xhigh or max", id)
	}
	choice := gjson.GetBytes(body, "tool_choice")
	if choice.IsObject() {
		choice = choice.Get("type")
	}
	switch choice.String() {
	case "any", "tool", "required", "function", "custom", "namespace":
		return fmt.Errorf("%s does not support forced tool_choice; use auto or none", id)
	}
	return nil
}

func filterClaude56ToolsetBeta(headers http.Header, body []byte, model string) {
	const key = "anthropic-beta"
	header := getHeaderRaw(headers, key)
	filtered := claude56CompatibleBeta(header, body, model)
	if filtered == header {
		return
	}
	if filtered == "" {
		headers.Del(key)
		delete(headers, key)
		return
	}
	setHeaderRaw(headers, key, filtered)
}

// 稳定版工具集与旧的流式工具 beta 互斥，工具级 eager_input_streaming 仍然可用。
func claude56CompatibleBeta(header string, body []byte, model string) string {
	if header == "" || claude.Claude56ModelID(model) == "" || !containsBetaToken(header, claude.BetaFineGrainedToolStreaming) {
		return header
	}
	gjson.GetBytes(body, "tools").ForEach(func(_, tool gjson.Result) bool {
		switch tool.Get("type").String() {
		case "computer_toolset_20260801", "browser_toolset_20260801":
			header = stripBetaTokensWithSet(header, map[string]struct{}{claude.BetaFineGrainedToolStreaming: {}})
			return false
		}
		return true
	})
	return header
}
