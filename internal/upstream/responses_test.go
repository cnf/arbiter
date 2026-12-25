package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"testing"

	"github.com/cnf/arbiter/internal/translator"
	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

const responsesOKBody = `{"id":"resp_1","object":"response","status":"completed","model":"gpt-6.2-sol-2026","error":null,"incomplete_details":null,
	"output":[
		{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"xx"},
		{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"looking","annotations":[]}]},
		{"type":"function_call","id":"fc_1","call_id":"call_9","name":"read","arguments":"{\"path\":\"a.go\"}"}],
	"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":60,"cache_write_tokens":10},"output_tokens":7,"output_tokens_details":{"reasoning_tokens":3},"total_tokens":107}}`

func responsesToolRequest() *types.NormalizedRequest {
	return &types.NormalizedRequest{
		SystemPrompt: "be brief", MaxTokens: 900, OutputEffort: "medium",
		Shaping: &types.ReasoningShaping{Effort: types.ShapeKnob{Set: true, Value: "low", Rule: "rule 5"}},
		Tools:   []types.Tool{{Name: "read", Description: "reads", InputSchema: map[string]interface{}{"type": "object"}}, {Name: "noargs"}},
		Messages: []types.Message{
			{Role: "user", Content: []types.ContentBlock{types.TextBlock("hi")}},
			{Role: "assistant", Content: []types.ContentBlock{types.TextBlock("ok"),
				{Type: "tool_use", ToolUseID: "call_1", ToolName: "read", ToolInput: map[string]interface{}{"path": "b"}}}},
			{Role: "user", Content: []types.ContentBlock{{Type: "tool_result", ToolResultForID: "call_1", ToolResult: "data"}}},
		},
	}
}

// The whole body is pinned: OpenAI refuses unknown or empty fields, and this
// request (tools, a cap, a shaped effort) is the one Chat Completions refused.
func TestResponsesWireRequestShape(t *testing.T) {
	var seen http.Header
	var path string
	var body []byte
	srv := wireCaptureServer(t, &seen, &path, &body, responsesOKBody)
	defer srv.Close()

	c := NewHTTPClient(translator.NewDefaultTranslator())
	resp, err := c.Send(context.Background(), testWireRoute("openai-responses", srv.URL), responsesToolRequest())
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if path != "/responses" || seen.Get("Authorization") != "Bearer test-key" {
		t.Errorf("path %q, Authorization %q", path, seen.Get("Authorization"))
	}

	var got, want interface{}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"model":"prov/model-x","instructions":"be brief","max_output_tokens":900,
		"store":false,"reasoning":{"effort":"low"},
		"tools":[{"type":"function","name":"read","description":"reads","parameters":{"type":"object"},"strict":false},
			{"type":"function","name":"noargs","parameters":{"type":"object","properties":{}},"strict":false}],
		"input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]},
			{"type":"function_call","call_id":"call_1","name":"read","arguments":"{\"path\":\"b\"}"},
			{"type":"function_call_output","call_id":"call_1","output":"data"}]}`), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("body =\n%s", body)
	}

	wantResp := &types.NormalizedResponse{
		Model: "gpt-6.2-sol-2026", StopReason: "tool_use",
		Content: []types.ContentBlock{types.TextBlock("looking"),
			{Type: "tool_use", ToolUseID: "call_9", ToolName: "read", ToolInput: map[string]interface{}{"path": "a.go"}}},
		Usage: types.Usage{InputTokens: 100, OutputTokens: 7, CacheRead: 60, CacheWrite: 10},
	}
	if !reflect.DeepEqual(resp, wantResp) {
		t.Errorf("reply = %+v, want %+v", resp, wantResp)
	}
}

func TestResponsesReplyEndings(t *testing.T) {
	send := func(respond string) (*types.NormalizedResponse, error) {
		var seen http.Header
		var path string
		var body []byte
		srv := wireCaptureServer(t, &seen, &path, &body, respond)
		defer srv.Close()
		return NewHTTPClient(translator.NewDefaultTranslator()).Send(context.Background(), testWireRoute("openai-responses", srv.URL), testWireRequest())
	}

	resp, err := send(`{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"message","content":[{"type":"output_text","text":"cut"}]}]}`)
	if err != nil || resp.StopReason != "max_tokens" {
		t.Errorf("incomplete: %+v, %v; want max_tokens", resp, err)
	}
	resp, err = send(`{"status":"completed","output":[{"type":"message","content":[{"type":"refusal","refusal":"no"}]}]}`)
	if err != nil || resp.StopReason != "end_turn" || len(resp.Content) != 1 || resp.Content[0].Text != "no" {
		t.Errorf("refusal: %+v, %v; want its text", resp, err)
	}

	// Failed under HTTP 200: an upstream failure, so another provider is tried.
	_, err = send(`{"status":"failed","error":{"code":"server_error","message":"broke"},"output":[]}`)
	var ue *arbitererrors.UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != http.StatusBadGateway || ue.Provider != "prov" {
		t.Errorf("failed: err = %v, want a 502 UpstreamError naming the provider", err)
	}
}
