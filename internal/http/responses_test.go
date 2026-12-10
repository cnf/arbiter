package http

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cnf/arbiter/internal/translator"
	"github.com/cnf/arbiter/internal/upstream"
	"github.com/cnf/arbiter/pkg/types"
)

// A /v1/responses stream as a Codex-style client reads it: every frame is
// `event: X` + `data: {"type":"X",...}`, items open and close in order, a tool
// call is complete on its output_item.done (that is when the client runs it),
// and the stream ends at response.completed carrying every item and usage.
func TestResponsesStreamWire(t *testing.T) {
	// What an OpenAI-compatible upstream produces after normalization: role,
	// reasoning, text, one tool call in fragments, finish, then usage.
	events := []*types.NormalizedStreamEvent{
		{Type: "message_start", MessageModel: "m"},
		{Type: "content_block_delta", DeltaType: "reasoning_delta", Reasoning: "think"},
		{Type: "content_block_delta", DeltaType: "text_delta", TextDelta: "Hel"},
		{Type: "content_block_delta", DeltaType: "text_delta", TextDelta: "lo"},
		{Type: "content_block_delta", DeltaType: "tool_use_delta", ToolCallIndex: 0, ToolCallID: "call_9", ToolCallName: "shell", ToolCallArgs: `{"cmd":`},
		{Type: "content_block_delta", DeltaType: "tool_use_delta", ToolCallIndex: 0, ToolCallArgs: `"ls"}`},
		{Type: "content_block_delta", DeltaType: "tool_use_delta", ToolCallIndex: 1, ToolCallID: "call_10", ToolCallName: "apply_patch", ToolCallArgs: `{"input":"*** Begin`},
		{Type: "content_block_delta", DeltaType: "tool_use_delta", ToolCallIndex: 1, ToolCallArgs: ` Patch"}`},
		{Type: "message_stop", MessageStopReason: "tool_use"},
		{Type: "usage", InputTokens: 40, OutputTokens: 7, CacheReadTokens: 30},
	}
	ch := make(chan *types.NormalizedStreamEvent, len(events))
	for _, e := range events {
		ch <- e
	}
	close(ch)

	req, _ := translator.ParseResponsesRequest([]byte(`{"model":"m","input":"x","tools":[{"type":"function","name":"shell"},{"type":"custom","name":"apply_patch"}]}`))
	h := NewHandler(nil, nil)
	w := httptest.NewRecorder()
	h.handleResponsesStream(context.Background(), w, "tr", &upstream.StreamResponse{EventChan: ch}, translator.ToolKinds(req))
	out := w.Body.String()

	var names []string
	var payloads []map[string]interface{}
	for _, frame := range strings.Split(strings.TrimSpace(out), "\n\n") {
		lines := strings.Split(frame, "\n")
		if len(lines) != 2 || !strings.HasPrefix(lines[0], "event: ") || !strings.HasPrefix(lines[1], "data: ") {
			t.Fatalf("frame is not `event:` + `data:`: %q", frame)
		}
		name := strings.TrimPrefix(lines[0], "event: ")
		var p map[string]interface{}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(lines[1], "data: ")), &p); err != nil {
			t.Fatalf("bad data: %v", err)
		}
		if p["type"] != name {
			t.Errorf("event %q carries type %v", name, p["type"])
		}
		if int(p["sequence_number"].(float64)) != len(names) {
			t.Errorf("sequence_number %v at position %d", p["sequence_number"], len(names))
		}
		names = append(names, name)
		payloads = append(payloads, p)
	}

	want := []string{
		"response.created", "response.in_progress",
		"response.output_item.added", "response.reasoning_text.delta",
		"response.reasoning_text.done", "response.output_item.done",
		"response.output_item.added", "response.content_part.added",
		"response.output_text.delta", "response.output_text.delta",
		"response.output_text.done", "response.content_part.done", "response.output_item.done",
		"response.output_item.added", "response.function_call_arguments.delta", "response.function_call_arguments.delta",
		"response.function_call_arguments.done", "response.output_item.done",
		"response.output_item.added", "response.output_item.done",
		"response.completed",
	}
	if strings.Join(names, " ") != strings.Join(want, " ") {
		t.Fatalf("events:\n got %v\nwant %v", names, want)
	}
	if strings.Contains(out, "[DONE]") {
		t.Error("the Responses wire has no [DONE] sentinel")
	}

	shellDone := payloads[17]["item"].(map[string]interface{})
	if shellDone["type"] != "function_call" || shellDone["arguments"] != `{"cmd":"ls"}` || shellDone["call_id"] != "call_9" || shellDone["name"] != "shell" {
		t.Errorf("function call done item = %v", shellDone)
	}
	patchDone := payloads[19]["item"].(map[string]interface{})
	if patchDone["type"] != "custom_tool_call" || patchDone["input"] != "*** Begin Patch" || patchDone["call_id"] != "call_10" {
		t.Errorf("custom tool call done item = %v", patchDone)
	}

	final := payloads[len(payloads)-1]["response"].(map[string]interface{})
	if final["status"] != "completed" || final["id"] != "resp_tr" || final["model"] != "m" {
		t.Errorf("completed response = %v", final)
	}
	if n := len(final["output"].([]interface{})); n != 4 {
		t.Errorf("completed response carries %d items, want 4", n)
	}
	usage := final["usage"].(map[string]interface{})
	if usage["input_tokens"] != float64(40) || usage["output_tokens"] != float64(7) {
		t.Errorf("usage = %v", usage)
	}
}

// A reply cut off by the output limit ends as response.incomplete, which
// Codex reports instead of treating the turn as finished.
func TestResponsesStreamIncompleteAtMaxTokens(t *testing.T) {
	ch := make(chan *types.NormalizedStreamEvent, 2)
	ch <- &types.NormalizedStreamEvent{Type: "content_block_delta", DeltaType: "text_delta", TextDelta: "cut"}
	ch <- &types.NormalizedStreamEvent{Type: "message_stop", MessageStopReason: "max_tokens"}
	close(ch)
	h := NewHandler(nil, nil)
	w := httptest.NewRecorder()
	h.handleResponsesStream(context.Background(), w, "tr", &upstream.StreamResponse{EventChan: ch}, nil)
	out := w.Body.String()
	if !strings.Contains(out, "event: response.incomplete") || !strings.Contains(out, `"reason":"max_output_tokens"`) {
		t.Errorf("want response.incomplete with max_output_tokens:\n%s", out)
	}
}
