package schemas

import (
	"strings"
	"testing"
)

// TestChatNamespaceTools pins the chat namespace contract: the Responses conversion keeps the
// group (and names replayed calls into it), flattening lifts the members out unchanged.
func TestChatNamespaceTools(t *testing.T) {
	var tools []ChatTool
	if err := Unmarshal([]byte(`[
		{"type":"function","function":{"name":"search"}},
		{"type":"namespace","name":"gmail","description":"gmail - read and send email","tools":[
			{"type":"function","function":{"name":"gmail_send","parameters":{"type":"object","properties":{}}},"defer_loading":true}]}
	]`), &tools); err != nil {
		t.Fatal(err)
	}
	call := ChatAssistantMessageToolCall{ID: Ptr("call_1"), Type: Ptr("function"),
		Function: ChatAssistantMessageToolCallFunction{Name: Ptr("gmail_send"), Arguments: "{}"}}
	req := &BifrostChatRequest{
		Model:  "gpt-5.5",
		Input:  []ChatMessage{{Role: ChatMessageRoleAssistant, ChatAssistantMessage: &ChatAssistantMessage{ToolCalls: []ChatAssistantMessageToolCall{call}}}},
		Params: &ChatParameters{Tools: tools},
	}

	responses := req.ToResponsesRequest()
	group := responses.Params.Tools[1]
	if group.Type != ResponsesToolTypeNamespace || *group.Name != "gmail" || *group.Description != "gmail - read and send email" {
		t.Fatalf("namespace not kept: %+v", group)
	}
	member := group.ResponsesToolNamespace.Tools[0]
	if *member.Name != "gmail_send" || member.DeferLoading == nil || !*member.DeferLoading {
		t.Fatalf("member not kept with defer_loading: %+v", member)
	}
	var replayed *ResponsesMessage
	for i := range responses.Input {
		if item := &responses.Input[i]; item.Type != nil && *item.Type == ResponsesMessageTypeFunctionCall {
			replayed = item
		}
	}
	if replayed == nil || replayed.Namespace == nil || *replayed.Namespace != "gmail" {
		t.Fatalf("replayed call has no namespace: %+v", replayed)
	}
	wire, err := Marshal(responses.Params.Tools[1])
	if err != nil || !strings.Contains(string(wire), `"description":"gmail - read and send email"`) || !strings.Contains(string(wire), `"tools":[`) {
		t.Fatalf("namespace wire shape: %s %v", wire, err)
	}

	flat := req.FlattenNamespaceTools()
	if len(flat.Params.Tools) != 2 || flat.Params.Tools[1].Function.Name != "gmail_send" || !*flat.Params.Tools[1].DeferLoading {
		t.Fatalf("not flattened to members: %+v", flat.Params.Tools)
	}
	if req.Params.Tools[1].Type != ChatToolTypeNamespace {
		t.Fatal("caller's request changed")
	}
}
