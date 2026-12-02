package anthropic

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/bytedance/sonic"
	"github.com/maximhq/bifrost/core/schemas"
)

const (
	tsResult1 = `{"type":"tool_search_tool_result","tool_use_id":"srvtoolu_a","content":{"type":"tool_search_tool_search_result","tool_references":[{"type":"tool_reference","tool_name":"get_weather"}]}}`
	tsResult2 = `{"type":"tool_search_tool_result","tool_use_id":"srvtoolu_b","content":{"type":"tool_search_tool_search_result","tool_references":[]}}`
)

var toolSearchResponseBlocks = []string{
	`{"type":"thinking","thinking":"need a tool","signature":"sig-1"}`,
	`{"type":"text","text":"Let me search."}`,
	`{"type":"server_tool_use","id":"srvtoolu_a","name":"tool_search_tool_bm25","input":{"query":"apps"}}`,
	tsResult1,
	`{"type":"server_tool_use","id":"srvtoolu_b","name":"tool_search_tool_regex","input":{"pattern":"weather.*"}}`,
	tsResult2,
	`{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"paris"}}`,
}

func toolSearchResponse(t *testing.T) *schemas.ChatMessage {
	t.Helper()
	raw := `{"id":"msg_ts","type":"message","role":"assistant","model":"claude-sonnet-4-6","stop_reason":"tool_use","content":[`
	for i, b := range toolSearchResponseBlocks {
		if i > 0 {
			raw += ","
		}
		raw += b
	}
	raw += `],"usage":{"input_tokens":1,"output_tokens":1}}`
	var resp AnthropicMessageResponse
	if err := sonic.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatal(err)
	}
	out := resp.ToBifrostChatResponse(&schemas.BifrostContext{})
	return out.Choices[0].Message
}

type psfShape struct {
	ServerToolCalls []struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"server_tool_calls"`
	ToolResults []json.RawMessage `json:"tool_results"`
}

func jsonEqual(t *testing.T, got, want string) {
	t.Helper()
	var g, w interface{}
	if err := json.Unmarshal([]byte(got), &g); err != nil {
		t.Fatalf("bad json %s: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestToolSearchChat_NonStream_ProviderSpecificFields(t *testing.T) {
	msg := toolSearchResponse(t)
	am := msg.ChatAssistantMessage

	if len(am.ToolCalls) != 1 || *am.ToolCalls[0].ID != "toolu_1" {
		t.Fatalf("tool_calls must hold only the regular tool_use, got %+v", am.ToolCalls)
	}
	var psf psfShape
	if err := json.Unmarshal(am.ProviderSpecificFields, &psf); err != nil {
		t.Fatal(err)
	}
	if len(psf.ServerToolCalls) != 2 || psf.ServerToolCalls[0].ID != "srvtoolu_a" || psf.ServerToolCalls[1].ID != "srvtoolu_b" {
		t.Fatalf("server_tool_calls = %+v", psf.ServerToolCalls)
	}
	c := psf.ServerToolCalls[0]
	if c.Type != "function" || c.Function.Name != "tool_search_tool_bm25" || c.Function.Arguments != `{"query":"apps"}` {
		t.Errorf("unexpected call %+v", c)
	}
	if len(psf.ToolResults) != 2 {
		t.Fatalf("tool_results = %d", len(psf.ToolResults))
	}
	jsonEqual(t, string(psf.ToolResults[0]), tsResult1)
	jsonEqual(t, string(psf.ToolResults[1]), tsResult2)

	// Survives the wire: marshal then unmarshal the chat message.
	wire, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	var back schemas.ChatMessage
	if err := json.Unmarshal(wire, &back); err != nil {
		t.Fatal(err)
	}
	jsonEqual(t, string(back.ChatAssistantMessage.ProviderSpecificFields), string(am.ProviderSpecificFields))
}

func TestToolSearchChat_NonStream_NoSearchNoField(t *testing.T) {
	var resp AnthropicMessageResponse
	raw := `{"id":"m","role":"assistant","model":"x","stop_reason":"end_turn","content":[{"type":"text","text":"hi"}]}`
	if err := sonic.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatal(err)
	}
	msg := resp.ToBifrostChatResponse(&schemas.BifrostContext{}).Choices[0].Message
	if msg.ChatAssistantMessage != nil {
		t.Errorf("unexpected assistant message %+v", msg.ChatAssistantMessage)
	}
}

// replayRequest does what the caller does on the next turn: server_tool_calls are put
// ahead of the regular tool_calls, provider_specific_fields is sent back as received.
func replayRequest(t *testing.T, assistant schemas.ChatMessage) []AnthropicContentBlock {
	t.Helper()
	var psf psfShape
	if err := json.Unmarshal(assistant.ChatAssistantMessage.ProviderSpecificFields, &psf); err != nil {
		t.Fatal(err)
	}
	var calls []schemas.ChatAssistantMessageToolCall
	for i, c := range psf.ServerToolCalls {
		calls = append(calls, schemas.ChatAssistantMessageToolCall{
			Index: uint16(i), Type: schemas.Ptr(c.Type), ID: schemas.Ptr(c.ID),
			Function: schemas.ChatAssistantMessageToolCallFunction{Name: schemas.Ptr(c.Function.Name), Arguments: c.Function.Arguments},
		})
	}
	aMsg := *assistant.ChatAssistantMessage
	aMsg.ToolCalls = append(calls, aMsg.ToolCalls...)
	assistant.ChatAssistantMessage = &aMsg
	ctx, cancel := schemas.NewBifrostContextWithCancel(context.Background())
	defer cancel()
	req, err := ToAnthropicChatRequest(ctx, &schemas.BifrostChatRequest{
		Provider: schemas.Anthropic,
		Model:    "claude-sonnet-4-6",
		Input: []schemas.ChatMessage{
			{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: schemas.Ptr("weather?")}},
			assistant,
			{
				Role:            schemas.ChatMessageRoleTool,
				ChatToolMessage: &schemas.ChatToolMessage{ToolCallID: schemas.Ptr("toolu_1")},
				Content:         &schemas.ChatMessageContent{ContentStr: schemas.Ptr("sunny")},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return req.Messages[1].Content.ContentBlocks
}

func marshalBlock(t *testing.T, b AnthropicContentBlock) string {
	t.Helper()
	data, err := sonic.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// response -> chat message (through the JSON wire) -> request reproduces Anthropic's block sequence.
func TestToolSearchChat_RoundTrip(t *testing.T) {
	msg := toolSearchResponse(t)
	wire, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	var replayed schemas.ChatMessage
	if err := json.Unmarshal(wire, &replayed); err != nil {
		t.Fatal(err)
	}

	blocks := replayRequest(t, replayed)
	if len(blocks) != len(toolSearchResponseBlocks) {
		t.Fatalf("got %d blocks, want %d", len(blocks), len(toolSearchResponseBlocks))
	}
	for i, want := range toolSearchResponseBlocks {
		jsonEqual(t, marshalBlock(t, blocks[i]), want)
	}
}

func TestToolSearchChat_Request_UnpairedServerCallDropped(t *testing.T) {
	msg := toolSearchResponse(t)
	// Remove srvtoolu_b's result; its call must vanish, never become a tool_use.
	var psf psfShape
	if err := json.Unmarshal(msg.ChatAssistantMessage.ProviderSpecificFields, &psf); err != nil {
		t.Fatal(err)
	}
	psf.ToolResults = psf.ToolResults[:1]
	msg.ChatAssistantMessage.ProviderSpecificFields, _ = json.Marshal(psf)

	blocks := replayRequest(t, *msg)
	// Call b is gone, the rest is intact.
	want := []string{toolSearchResponseBlocks[0], toolSearchResponseBlocks[1], toolSearchResponseBlocks[2], tsResult1, toolSearchResponseBlocks[6]}
	if len(blocks) != len(want) {
		t.Fatalf("got %d blocks, want %d", len(blocks), len(want))
	}
	for i, w := range want {
		jsonEqual(t, marshalBlock(t, blocks[i]), w)
	}
}

func TestToolSearchChat_Stream(t *testing.T) {
	events := []string{
		`{"type":"message_start","message":{"id":"m","role":"assistant","model":"x","content":[],"usage":{"input_tokens":1,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use","id":"srvtoolu_a","name":"tool_search_tool_bm25","input":{}}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"query\":"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"\"apps\"}"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":` + tsResult1 + `}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"server_tool_use","id":"srvtoolu_b","name":"tool_search_tool_regex","input":{}}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"pattern\":\"weather.*\"}"}}`,
		`{"type":"content_block_stop","index":2}`,
		`{"type":"content_block_start","index":3,"content_block":` + tsResult2 + `}`,
		`{"type":"content_block_stop","index":3}`,
		`{"type":"content_block_start","index":4,"content_block":{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{}}}`,
		`{"type":"content_block_delta","index":4,"delta":{"type":"input_json_delta","partial_json":"{\"city\":\"paris\"}"}}`,
		`{"type":"content_block_stop","index":4}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}`,
		`{"type":"message_stop"}`,
	}
	state := NewAnthropicStreamState()
	var emitted []psfShape
	var toolCalls []schemas.ChatAssistantMessageToolCall
	for i, raw := range events {
		var ev AnthropicStreamEvent
		if err := sonic.Unmarshal([]byte(raw), &ev); err != nil {
			t.Fatalf("event %d: %v", i, err)
		}
		resp, bErr, _ := ev.ToBifrostChatCompletionStream(nil, "", state)
		if bErr != nil {
			t.Fatalf("event %d: %+v", i, bErr)
		}
		if resp == nil {
			continue
		}
		delta := resp.Choices[0].ChatStreamResponseChoice.Delta
		toolCalls = append(toolCalls, delta.ToolCalls...)
		if len(delta.ProviderSpecificFields) > 0 {
			var p psfShape
			if err := json.Unmarshal(delta.ProviderSpecificFields, &p); err != nil {
				t.Fatal(err)
			}
			emitted = append(emitted, p)
		}
	}

	// calls: a stop, result 1, b stop, result 2 -> 4 cumulative emissions.
	wantCalls := []int{1, 1, 2, 2}
	wantResults := []int{0, 1, 1, 2}
	if len(emitted) != 4 {
		t.Fatalf("emitted %d provider_specific_fields chunks, want 4", len(emitted))
	}
	for i, p := range emitted {
		if len(p.ServerToolCalls) != wantCalls[i] || len(p.ToolResults) != wantResults[i] {
			t.Errorf("emission %d: %d calls %d results, want %d/%d", i, len(p.ServerToolCalls), len(p.ToolResults), wantCalls[i], wantResults[i])
		}
	}
	last := emitted[3]
	if last.ServerToolCalls[0].Function.Arguments != `{"query":"apps"}` || last.ServerToolCalls[1].Function.Arguments != `{"pattern":"weather.*"}` {
		t.Errorf("arguments = %+v", last.ServerToolCalls)
	}
	jsonEqual(t, string(last.ToolResults[0]), tsResult1)
	jsonEqual(t, string(last.ToolResults[1]), tsResult2)

	// Regular tool_use streams as before: index 0, id/name chunk then arguments.
	if len(toolCalls) != 2 || toolCalls[0].Index != 0 || *toolCalls[0].ID != "toolu_1" || toolCalls[1].Function.Arguments != `{"city":"paris"}` {
		t.Errorf("tool_calls deltas = %+v", toolCalls)
	}
}
