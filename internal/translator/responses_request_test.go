package translator

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/cnf/arbiter/pkg/types"
)

// The encoder is the decoder's inverse: Codex's body, normalized, encoded
// back and normalized again, gives the same normalized request.
func TestResponsesRequestRoundTrips(t *testing.T) {
	tr := NewDefaultTranslator()
	first, err := tr.ToNormalized([]byte(codexRequest), "responses")
	if err != nil {
		t.Fatal(err)
	}
	orig, _ := ParseResponsesRequest([]byte(codexRequest))

	enc, err := NormalizedToResponsesRequest(first, ToolKinds(orig))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	body, err := json.Marshal(enc)
	if err != nil {
		t.Fatal(err)
	}
	second, err := tr.ToNormalized(body, "responses")
	if err != nil {
		t.Fatalf("re-normalize: %v\n%s", err, body)
	}

	first.OriginalPayload, second.OriginalPayload = nil, nil
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("round trip changed the request:\nfirst  %+v\nsecond %+v\nbody %s", first, second, body)
	}
}

// Tool kinds come back as declared: the custom tool as custom with its
// grammar, the namespaced tool inside its namespace, and their calls and
// outputs as the matching item types.
func TestResponsesRequestRestoresToolKinds(t *testing.T) {
	norm, err := NewDefaultTranslator().ToNormalized([]byte(codexRequest), "responses")
	if err != nil {
		t.Fatal(err)
	}
	orig, _ := ParseResponsesRequest([]byte(codexRequest))
	enc, err := NormalizedToResponsesRequest(norm, ToolKinds(orig))
	if err != nil {
		t.Fatal(err)
	}

	var shape []string
	for _, tl := range enc.Tools {
		s := tl.Type + ":" + tl.Name
		for _, inner := range tl.Tools {
			s += "[" + inner.Type + ":" + inner.Name + "]"
		}
		shape = append(shape, s)
	}
	if got := strings.Join(shape, " "); got != "function:shell custom:apply_patch namespace:mcp__fs[function:read]" {
		t.Errorf("tools = %s", got)
	}
	patch := enc.Tools[1]
	if patch.Description != "Apply a patch" || patch.Format == nil || patch.Format.Syntax != "lark" || patch.Format.Definition != "start: x" {
		t.Errorf("custom tool = %+v (format %+v)", patch, patch.Format)
	}

	var items []types.ResponsesInputItem
	if err := json.Unmarshal(enc.Input, &items); err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, it := range items {
		k := it.Type
		if it.Type == "message" {
			k += "/" + it.Role
		}
		kinds = append(kinds, k)
	}
	want := "message/user message/assistant function_call custom_tool_call function_call_output custom_tool_call_output message/user"
	if got := strings.Join(kinds, " "); got != want {
		t.Errorf("items = %s\nwant    %s", got, want)
	}
	if items[3].Input != "*** Begin Patch" || items[2].Arguments != `{"cmd":"ls"}` {
		t.Errorf("call payloads = %+v / %+v", items[2], items[3])
	}
	if enc.Instructions != "You are Codex.\n\nSandbox: workspace-write." || enc.Reasoning == nil || enc.Reasoning.Effort != "medium" || !enc.Stream {
		t.Errorf("header fields = instructions %q reasoning %+v stream %v", enc.Instructions, enc.Reasoning, enc.Stream)
	}
}

// A request that came in on another wire (no tool kinds) encodes every tool
// as a plain function, and attachments as input_image / input_file parts.
func TestResponsesRequestFromChatWire(t *testing.T) {
	norm := &types.NormalizedRequest{
		Model: "m",
		Messages: []types.Message{
			{Role: "user", Content: []types.ContentBlock{
				types.TextBlock("look"),
				types.AttachmentImageBlock("image/png", "iVBOR", "", false),
				types.AttachmentBlock("application/pdf", "JVBER", "a.pdf", false),
			}},
		},
		Tools: []types.Tool{{Name: "f", InputSchema: map[string]interface{}{"type": "object"}}},
	}
	enc, err := NormalizedToResponsesRequest(norm, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(enc.Tools) != 1 || enc.Tools[0].Type != "function" {
		t.Errorf("tools = %+v", enc.Tools)
	}
	var items []struct {
		Content []types.ResponsesContentPart `json:"content"`
	}
	if err := json.Unmarshal(enc.Input, &items); err != nil {
		t.Fatal(err)
	}
	parts := items[0].Content
	if len(parts) != 3 || parts[1].Type != "input_image" || parts[1].ImageURL != "data:image/png;base64,iVBOR" ||
		parts[2].Type != "input_file" || parts[2].Filename != "a.pdf" {
		t.Errorf("parts = %+v", parts)
	}
	if enc.Reasoning != nil {
		t.Error("no effort means no reasoning block")
	}
}

func TestResponsesRequestEmptyConversation(t *testing.T) {
	enc, err := NormalizedToResponsesRequest(&types.NormalizedRequest{Model: "m"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(enc.Input) != "[]" {
		t.Errorf("input = %s, want []", enc.Input)
	}
}
