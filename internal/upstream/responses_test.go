package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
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

// streamResponses serves the events as one stream and returns what came out.
func streamResponses(t *testing.T, events ...string) ([]*types.NormalizedStreamEvent, error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, e := range events {
			_, _ = w.Write([]byte("event: x\ndata: " + e + "\n\n"))
		}
	}))
	defer srv.Close()
	req := responsesToolRequest()
	req.Stream = true
	ch, errCh, err := NewHTTPClient(translator.NewDefaultTranslator()).SendStream(context.Background(), testWireRoute("openai-responses", srv.URL), req)
	if err != nil {
		t.Fatalf("SendStream: %v", err)
	}
	var got []*types.NormalizedStreamEvent
	for e := range ch {
		got = append(got, e)
	}
	return got, <-errCh
}

// The first event repeats the request's instructions and tools, which on a
// real agent request is over the scanner's default 64 KB line.
func TestResponsesStream(t *testing.T) {
	big := strings.Repeat("x", 100_000)
	got, err := streamResponses(t,
		`{"type":"response.created","response":{"id":"resp_1","model":"gpt-6.2-sol-2026","status":"in_progress","instructions":"`+big+`","output":[]}}`,
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning","id":"rs_1"}}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","id":"rs_1"}}`,
		`{"type":"response.output_item.added","output_index":1,"item":{"type":"message","id":"msg_1","content":[]}}`,
		`{"type":"response.output_text.delta","output_index":1,"content_index":0,"delta":"loo"}`,
		`{"type":"response.output_text.delta","output_index":1,"content_index":0,"delta":"king"}`,
		`{"type":"response.output_item.done","output_index":1,"item":{"type":"message","id":"msg_1"}}`,
		`{"type":"response.output_item.added","output_index":2,"item":{"type":"function_call","call_id":"call_1","name":"read","arguments":""}}`,
		`{"type":"response.function_call_arguments.delta","output_index":2,"delta":"{\"p\":"}`,
		`{"type":"response.function_call_arguments.delta","output_index":2,"delta":"1}"}`,
		`{"type":"response.output_item.done","output_index":2,"item":{"type":"function_call","call_id":"call_1","name":"read","arguments":"{\"p\":1}"}}`,
		`{"type":"response.output_item.added","output_index":3,"item":{"type":"function_call","call_id":"call_2","name":"list","arguments":""}}`,
		`{"type":"response.output_item.done","output_index":3,"item":{"type":"function_call","call_id":"call_2","name":"list","arguments":"{}"}}`,
		`{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[],"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":60,"cache_write_tokens":10},"output_tokens":7}}}`,
	)
	if err != nil {
		t.Fatalf("stream error: %v", err)
	}
	want := []*types.NormalizedStreamEvent{
		{Type: "message_start", MessageID: "resp_1", MessageModel: "gpt-6.2-sol-2026"},
		{Type: "content_block_start", BlockType: "text"},
		{Type: "content_block_delta", DeltaType: "text_delta", TextDelta: "loo"},
		{Type: "content_block_delta", DeltaType: "text_delta", TextDelta: "king"},
		{Type: "content_block_stop"},
		{Type: "content_block_start", BlockType: "tool_use", BlockIndex: 1, ToolCallIndex: 1, ToolCallID: "call_1", ToolCallName: "read"},
		{Type: "content_block_delta", DeltaType: "tool_use_delta", BlockIndex: 1, ToolCallIndex: 1, ToolCallArgs: `{"p":`},
		{Type: "content_block_delta", DeltaType: "tool_use_delta", BlockIndex: 1, ToolCallIndex: 1, ToolCallArgs: `1}`},
		{Type: "content_block_stop", BlockIndex: 1},
		{Type: "content_block_start", BlockType: "tool_use", BlockIndex: 2, ToolCallIndex: 2, ToolCallID: "call_2", ToolCallName: "list"},
		{Type: "content_block_delta", DeltaType: "tool_use_delta", BlockIndex: 2, ToolCallIndex: 2, ToolCallArgs: `{}`},
		{Type: "content_block_stop", BlockIndex: 2},
		{Type: "usage", MessageStopReason: "tool_use", InputTokens: 100, OutputTokens: 7, CacheReadTokens: 60, CacheWriteTokens: 10},
		{Type: "message_stop", MessageStopReason: "tool_use"},
	}
	if !reflect.DeepEqual(got, want) {
		g, _ := json.MarshalIndent(got, "", " ")
		t.Fatalf("events =\n%s", g)
	}

	// Both client formats must learn that the turn ended in a tool call.
	usage, stop := got[len(got)-2], got[len(got)-1]
	if a := translator.NormalizedToAnthropicStreamEvent(usage); a.Type != "message_delta" || a.Delta.StopReason != "tool_use" || a.Usage.InputTokens != 100 {
		t.Errorf("anthropic client: %+v", a)
	}
	if o := translator.NormalizedToOpenAIStreamEvent(stop, "id", 1); o.Choices[0].FinishReason == nil || *o.Choices[0].FinishReason != "tool_calls" {
		t.Errorf("openai client: %+v", o)
	}
}

// A stream that did not finish must not be recorded as a success.
func TestResponsesStreamEndings(t *testing.T) {
	created := `{"type":"response.created","response":{"id":"r"}}`
	for name, tc := range map[string]struct{ last, wantErr, wantStop string }{
		"incomplete": {`{"type":"response.incomplete","response":{"incomplete_details":{"reason":"max_output_tokens"}}}`, "", "max_tokens"},
		"failed":     {`{"type":"response.failed","response":{"status":"failed","error":{"code":"server_error","message":"broke"}}}`, "broke (server_error)", ""},
		"error":      {`{"type":"error","code":"rate_limit_exceeded","message":"slow down"}`, "slow down (rate_limit_exceeded)", ""},
		"cut off":    {`{"type":"response.in_progress"}`, "ended before", ""},
	} {
		got, err := streamResponses(t, created, tc.last)
		if (tc.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.wantErr)
		}
		if stop := got[len(got)-1].MessageStopReason; stop != tc.wantStop {
			t.Errorf("%s: stop reason %q, want %q", name, stop, tc.wantStop)
		}
	}
}
