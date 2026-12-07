package anthropic

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/bytedance/sonic"
	providerUtils "github.com/maximhq/bifrost/core/providers/utils"
	"github.com/maximhq/bifrost/core/schemas"
)

// Anthropic's server-side tool search (tool_search_tool_*) has no OpenAI-chat
// equivalent, so its blocks travel in provider_specific_fields (LiteLLM shape):
//
//	{"server_tool_calls":[{"id":"srvtoolu_..","type":"function","function":{..}}],
//	 "tool_results":[<tool_search_tool_result block>, ...]}
//
// The calls stay out of tool_calls (the client must never answer a srvtoolu_ id);
// on the next turn the request converter replays call + result pairs.

const (
	toolSearchServerToolPrefix = "tool_search_tool"
	serverToolUseIDPrefix      = "srvtoolu_"
)

func isToolSearchServerToolName(name *string) bool {
	return name != nil && strings.HasPrefix(*name, toolSearchServerToolPrefix)
}

// toolSearchServerCall is a server_tool_calls entry; no "index", unlike a tool_calls entry.
type toolSearchServerCall struct {
	ID       string                                       `json:"id"`
	Type     string                                       `json:"type"`
	Function schemas.ChatAssistantMessageToolCallFunction `json:"function"`
}

type toolSearchProviderFields struct {
	ServerToolCalls []toolSearchServerCall `json:"server_tool_calls"`
	ToolResults     []json.RawMessage      `json:"tool_results"`
}

func newToolSearchServerCall(id string, name *string, args string) toolSearchServerCall {
	if args == "" {
		args = "{}"
	}
	return toolSearchServerCall{
		ID:       id,
		Type:     string(schemas.ChatToolTypeFunction),
		Function: schemas.ChatAssistantMessageToolCallFunction{Name: name, Arguments: args},
	}
}

// fixToolSearchResultContent restores the single-object "content" shape.
// AnthropicContent.UnmarshalJSON wraps an object into a one-element array, which
// Anthropic rejects on a tool_search_tool_result.
func fixToolSearchResultContent(block *AnthropicContentBlock) {
	c := block.Content
	if c != nil && c.ContentObj == nil && c.ContentStr == nil && len(c.ContentBlocks) == 1 {
		block.Content = &AnthropicContent{ContentObj: &c.ContentBlocks[0]}
	}
}

// marshalToolSearchResult serializes a tool_search_tool_result block for provider_specific_fields.
// shortcut: re-marshals the typed block (keys sorted, unknown fields dropped) instead of
// keeping Anthropic's bytes; upgrade to a raw-capturing unmarshal if Anthropic adds fields.
func marshalToolSearchResult(block AnthropicContentBlock) (json.RawMessage, bool) {
	fixToolSearchResultContent(&block)
	data, err := providerUtils.MarshalSorted(block)
	if err != nil {
		return nil, false
	}
	return json.RawMessage(data), true
}

// marshalProviderFields returns nil when there is nothing to report.
func marshalToolSearchProviderFields(calls []toolSearchServerCall, results []json.RawMessage) json.RawMessage {
	if len(calls) == 0 && len(results) == 0 {
		return nil
	}
	if calls == nil {
		calls = []toolSearchServerCall{}
	}
	if results == nil {
		results = []json.RawMessage{}
	}
	data, err := schemas.Marshal(toolSearchProviderFields{ServerToolCalls: calls, ToolResults: results})
	if err != nil {
		return nil
	}
	return data
}

// toolSearchReplayBlocks builds the server_tool_use + tool_search_tool_result pairs for an
// assistant message, in tool_calls order. It also returns the tool_calls left for tool_use
// blocks: srvtoolu_ calls are removed whether or not they had a result (an unpaired one is
// dropped, never sent as tool_use).
func toolSearchReplayBlocks(msg *schemas.ChatAssistantMessage) (pairs []AnthropicContentBlock, regular []schemas.ChatAssistantMessageToolCall) {
	results := map[string]AnthropicContentBlock{}
	if len(msg.ProviderSpecificFields) > 0 {
		var fields struct {
			ToolResults []json.RawMessage `json:"tool_results"`
		}
		if sonic.Unmarshal(msg.ProviderSpecificFields, &fields) == nil {
			for _, raw := range fields.ToolResults {
				var block AnthropicContentBlock
				if sonic.Unmarshal(raw, &block) != nil || block.Type != AnthropicContentBlockTypeToolSearchToolResult || block.ToolUseID == nil {
					continue
				}
				fixToolSearchResultContent(&block)
				results[*block.ToolUseID] = block
			}
		}
	}

	for _, call := range msg.ToolCalls {
		if call.ID == nil || !strings.HasPrefix(*call.ID, serverToolUseIDPrefix) {
			regular = append(regular, call)
			continue
		}
		result, ok := results[*call.ID]
		if !ok {
			continue
		}
		input := json.RawMessage("{}")
		if compacted := compactJSONBytes([]byte(call.Function.Arguments)); compacted != nil {
			input = json.RawMessage(compacted)
		}
		pairs = append(pairs, AnthropicContentBlock{
			Type:  AnthropicContentBlockTypeServerToolUse,
			ID:    call.ID,
			Name:  call.Function.Name,
			Input: input,
		}, result)
	}
	return pairs, regular
}

// withToolSearchTool adds Anthropic's tool-search server tool when a tool is deferred and the
// caller declared no search tool: deferred tools alone are a 400. Bedrock gets the regex
// variant, the others BM25. Models without tool search keep the list; defer_loading is
// stripped later by the feature gate.
func withToolSearchTool(ctx *schemas.BifrostContext, tools []AnthropicTool, provider schemas.ModelProvider, model string) []AnthropicTool {
	deferred := slices.ContainsFunc(tools, func(t AnthropicTool) bool { return t.DeferLoading != nil && *t.DeferLoading })
	declared := slices.ContainsFunc(tools, func(t AnthropicTool) bool {
		return t.Type != nil && strings.HasPrefix(string(*t.Type), toolSearchServerToolPrefix)
	})
	base := schemas.ResolveBaseProvider(ctx, provider)
	if !deferred || declared || !SupportsToolSearch(base, model) {
		return tools
	}
	searchType, searchName := AnthropicToolTypeToolSearchBM2520251119, AnthropicToolNameToolSearchBM25
	if base == schemas.Bedrock {
		searchType, searchName = AnthropicToolTypeToolSearchRegex20251119, AnthropicToolNameToolSearchRegex
	}
	return append(tools, AnthropicTool{Type: schemas.Ptr(searchType), Name: string(searchName)})
}
