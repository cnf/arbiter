package translator

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cnf/arbiter/pkg/types"
)

// codexRequest is shaped like what Codex sends (codex-rs ResponsesApiRequest):
// instructions as a developer message, a user turn, an earlier assistant turn
// with a function call and a custom (freeform) call, their outputs, an
// encrypted reasoning item, and function + custom + hosted tools, one of them
// inside a namespace.
const codexRequest = `{
  "model": "auto",
  "stream": true,
  "store": false,
  "instructions": "You are Codex.",
  "input": [
    {"type":"message","role":"developer","content":[{"type":"input_text","text":"Sandbox: workspace-write."}]},
    {"type":"message","role":"user","content":[{"type":"input_text","text":"list files"}]},
    {"type":"reasoning","summary":[],"encrypted_content":"gAAAA"},
    {"type":"message","role":"assistant","content":[{"type":"output_text","text":"Running ls."}]},
    {"type":"function_call","name":"shell","arguments":"{\"cmd\":\"ls\"}","call_id":"call_1"},
    {"type":"custom_tool_call","name":"apply_patch","input":"*** Begin Patch","call_id":"call_2"},
    {"type":"function_call_output","call_id":"call_1","output":"a.go\nb.go"},
    {"type":"custom_tool_call_output","call_id":"call_2","output":[{"type":"input_text","text":"Done!"}]},
    {"role":"user","content":"thanks"}
  ],
  "tools": [
    {"type":"function","name":"shell","description":"Run a command","strict":false,"parameters":{"type":"object","properties":{"cmd":{"type":"string"}}}},
    {"type":"custom","name":"apply_patch","description":"Apply a patch","format":{"type":"grammar","syntax":"lark","definition":"start: x"}},
    {"type":"namespace","name":"mcp__fs","description":"fs","tools":[{"type":"function","name":"read","description":"Read","parameters":{"type":"object"}}]},
    {"type":"web_search"}
  ],
  "tool_choice": "auto",
  "parallel_tool_calls": false,
  "reasoning": {"effort":"medium","summary":"auto"},
  "include": ["reasoning.encrypted_content"],
  "prompt_cache_key": "sess-1"
}`

func TestResponsesRequestNormalizes(t *testing.T) {
	norm, err := NewDefaultTranslator().ToNormalized([]byte(codexRequest), "responses")
	if err != nil {
		t.Fatal(err)
	}
	if norm.OriginalFormat != "responses" || !norm.Stream || norm.Model != "auto" || norm.OutputEffort != "medium" {
		t.Errorf("header fields wrong: format=%q stream=%v model=%q effort=%q", norm.OriginalFormat, norm.Stream, norm.Model, norm.OutputEffort)
	}
	if norm.SystemPrompt != "You are Codex.\n\nSandbox: workspace-write." {
		t.Errorf("instructions and developer message must both reach the system prompt, got %q", norm.SystemPrompt)
	}

	// user / assistant(text + both calls) / user(both results) / user(text):
	// the last two user messages merge, since roles alternate on the upstream.
	var shape []string
	for _, m := range norm.Messages {
		var kinds []string
		for _, b := range m.Content {
			kinds = append(kinds, b.Type)
		}
		shape = append(shape, m.Role+":"+strings.Join(kinds, ","))
	}
	want := []string{"user:text", "assistant:text,tool_use,tool_use", "user:tool_result,tool_result,text"}
	if strings.Join(shape, " ") != strings.Join(want, " ") {
		t.Errorf("conversation shape = %v, want %v", shape, want)
	}
	calls := norm.Messages[1].Content
	if calls[1].ToolName != "shell" || calls[1].ToolInput["cmd"] != "ls" || calls[1].ToolUseID != "call_1" {
		t.Errorf("function call = %+v", calls[1])
	}
	if calls[2].ToolName != "apply_patch" || calls[2].ToolInput["input"] != "*** Begin Patch" {
		t.Errorf("custom call must carry its raw input as the one argument, got %+v", calls[2])
	}
	results := norm.Messages[2].Content
	if results[0].ToolResult != "a.go\nb.go" || results[1].ToolResult != "Done!" || results[1].ToolResultForID != "call_2" {
		t.Errorf("tool outputs = %+v", results[:2])
	}

	// Hosted web_search is dropped; the namespace member is flattened in.
	var names []string
	for _, tl := range norm.Tools {
		names = append(names, tl.Name)
	}
	if strings.Join(names, ",") != "shell,apply_patch,read" {
		t.Errorf("tools = %v, want shell,apply_patch,read", names)
	}
	if !strings.Contains(norm.Tools[1].Description, "start: x") {
		t.Errorf("custom tool's grammar must reach the model, got %q", norm.Tools[1].Description)
	}
}

func TestResponsesStringInputIsOneUserMessage(t *testing.T) {
	norm, err := NewDefaultTranslator().ToNormalized([]byte(`{"model":"m","input":"hi"}`), "responses")
	if err != nil {
		t.Fatal(err)
	}
	if len(norm.Messages) != 1 || norm.Messages[0].Role != "user" || norm.Messages[0].Content[0].Text != "hi" {
		t.Errorf("messages = %+v", norm.Messages)
	}
}

// Phase 1 keeps no response state, so a request that relies on it must fail
// loudly instead of being answered without its history.
func TestResponsesPreviousResponseIDIsRefused(t *testing.T) {
	_, err := NewDefaultTranslator().ToNormalized([]byte(`{"model":"m","input":"hi","previous_response_id":"resp_1"}`), "responses")
	if err == nil || !strings.Contains(err.Error(), "previous_response_id") {
		t.Fatalf("err = %v, want a previous_response_id refusal", err)
	}
}

func TestResponsesNonStreamingRendersItems(t *testing.T) {
	req, _ := ParseResponsesRequest([]byte(codexRequest))
	resp := &types.NormalizedResponse{
		Model: "m",
		Content: []types.ContentBlock{
			{Type: "thinking", Text: "hmm"},
			types.TextBlock("Patching."),
			{Type: "tool_use", ToolUseID: "c1", ToolName: "apply_patch", ToolInput: map[string]interface{}{"input": "*** Begin Patch"}},
			{Type: "tool_use", ToolUseID: "c2", ToolName: "read", ToolInput: map[string]interface{}{"path": "a"}},
		},
		Usage: types.Usage{InputTokens: 2, CacheRead: 1000, OutputTokens: 5},
	}
	out := NormalizedToResponses(resp, "t1", 1, ToolKinds(req))
	b, _ := json.Marshal(out)
	s := string(b)
	for _, want := range []string{
		`"id":"resp_t1"`, `"status":"completed"`,
		`"type":"reasoning"`, `"summary":[]`,
		`"type":"message"`, `"role":"assistant"`, `"text":"Patching.","type":"output_text"`,
		`"type":"custom_tool_call"`, `"input":"*** Begin Patch"`, `"call_id":"c1"`,
		`"type":"function_call"`, `"namespace":"mcp__fs"`, `"arguments":"{\"path\":\"a\"}"`,
		// Anthropic-style usage (cache reads outside input) becomes the
		// OpenAI shape, where input_tokens is the whole prompt.
		`"input_tokens":1002`, `"cached_tokens":1000`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("response is missing %s:\n%s", want, s)
		}
	}
}
