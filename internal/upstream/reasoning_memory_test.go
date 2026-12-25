package upstream

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/cnf/arbiter/internal/translator"
	"github.com/cnf/arbiter/pkg/types"
)

const reasoningOutput = `{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"AAA","status":null}
{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"looking"}]}
{"type":"reasoning","id":"rs_2","summary":[],"encrypted_content":"BBB"}
{"type":"function_call","id":"fc_1","call_id":"call_1","name":"read","arguments":"{}"}
{"type":"function_call","id":"fc_2","call_id":"call_2","name":"read","arguments":"{}"}`

// reasoningServer answers with reasoningOutput, streamed or not as asked,
// refusing encrypted reasoning when refuse is set. It returns the input item
// shapes of every request it saw.
func reasoningServer(t *testing.T, refuse *bool) (*httptest.Server, *[][]string) {
	t.Helper()
	var seen [][]string
	items := strings.Split(reasoningOutput, "\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body struct {
			Stream bool                     `json:"stream"`
			Input  []map[string]interface{} `json:"input"`
		}
		if err := json.Unmarshal(b, &body); err != nil {
			t.Errorf("body: %v", err)
		}
		var shape []string
		for _, it := range body.Input {
			s := it["type"].(string)
			for _, k := range []string{"role", "call_id", "encrypted_content"} {
				if v, ok := it[k].(string); ok {
					s += ":" + v
				}
			}
			if _, ok := it["status"]; ok {
				s += ":status"
			}
			shape = append(shape, s)
		}
		seen = append(seen, shape)
		if *refuse && strings.Contains(string(b), "encrypted_content") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"invalid_encrypted_content","message":"could not be verified"}}`))
			return
		}
		if !body.Stream {
			_, _ = w.Write([]byte(`{"status":"completed","output":[` + strings.Join(items, ",") + `]}`))
			return
		}
		for _, it := range items {
			_, _ = w.Write([]byte(`data: {"type":"response.output_item.done","item":` + it + "}\n\n"))
		}
		_, _ = w.Write([]byte(`data: {"type":"response.completed","response":{"status":"completed"}}` + "\n\n"))
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

func sendEither(t *testing.T, c *HTTPClient, route types.Route, req *types.NormalizedRequest, stream bool) {
	t.Helper()
	if !stream {
		if _, err := c.Send(context.Background(), route, req); err != nil {
			t.Fatalf("Send: %v", err)
		}
		return
	}
	r := *req
	r.Stream = true
	ch, errCh, err := c.SendStream(context.Background(), route, &r)
	if err != nil {
		t.Fatalf("SendStream: %v", err)
	}
	for range ch { //nolint:revive // drained for its end
	}
	if err := <-errCh; err != nil {
		t.Fatalf("stream: %v", err)
	}
}

// reasoningFollowUp is the client's next request: the turn above and the
// results of its two calls.
func reasoningFollowUp() *types.NormalizedRequest {
	return &types.NormalizedRequest{Messages: []types.Message{
		{Role: "user", Content: []types.ContentBlock{types.TextBlock("hi")}},
		{Role: "assistant", Content: []types.ContentBlock{types.TextBlock("looking"),
			{Type: "tool_use", ToolUseID: "call_1", ToolName: "read"}, {Type: "tool_use", ToolUseID: "call_2", ToolName: "read"}}},
		{Role: "user", Content: []types.ContentBlock{
			{Type: "tool_result", ToolResultForID: "call_1", ToolResult: "a"}, {Type: "tool_result", ToolResultForID: "call_2", ToolResult: "b"}}},
	}}
}

var (
	withReasoningItems = []string{"message:user", "reasoning:AAA", "message:assistant", "reasoning:BBB",
		"function_call:call_1", "function_call:call_2", "function_call_output:call_1", "function_call_output:call_2"}
	withoutReasoningItems = []string{"message:user", "message:assistant",
		"function_call:call_1", "function_call:call_2", "function_call_output:call_1", "function_call_output:call_2"}
)

func TestReasoningIsSentBackWithItsToolCalls(t *testing.T) {
	for _, stream := range []bool{false, true} {
		refuse := false
		srv, seen := reasoningServer(t, &refuse)
		mem := newReasoningMemory(reasoningMemoryMax)
		client := func() *HTTPClient { // a config reload builds a new one
			c := NewHTTPClient(translator.NewDefaultTranslator())
			if c.reasoning != sharedReasoning {
				t.Error("clients do not share the reasoning memory")
			}
			c.reasoning = mem
			return c
		}
		route := testWireRoute("openai-responses", srv.URL)
		sendEither(t, client(), route, testWireRequest(), stream)
		sendEither(t, client(), route, reasoningFollowUp(), stream)

		other := route
		other.Provider = "other"
		sendEither(t, client(), other, reasoningFollowUp(), stream)

		if !reflect.DeepEqual((*seen)[1], withReasoningItems) {
			t.Errorf("stream=%v: follow-up input = %v", stream, (*seen)[1])
		}
		if !reflect.DeepEqual((*seen)[2], withoutReasoningItems) {
			t.Errorf("stream=%v: another provider got %v", stream, (*seen)[2])
		}
	}
}

// Refused reasoning costs one resend, not the conversation.
func TestRefusedReasoningIsDroppedAndResent(t *testing.T) {
	for _, stream := range []bool{false, true} {
		refuse := false
		srv, seen := reasoningServer(t, &refuse)
		c := NewHTTPClient(translator.NewDefaultTranslator())
		c.reasoning = newReasoningMemory(reasoningMemoryMax)
		counted := 0
		c.SetRequestCounter(func(string, string) { counted++ })
		route := testWireRoute("openai-responses", srv.URL)

		sendEither(t, c, route, testWireRequest(), stream)
		refuse = true
		sendEither(t, c, route, reasoningFollowUp(), stream)

		if len(*seen) != 3 || !reflect.DeepEqual((*seen)[1], withReasoningItems) || !reflect.DeepEqual((*seen)[2], withoutReasoningItems) {
			t.Errorf("stream=%v: requests = %v", stream, *seen)
		}
		if counted != 3 {
			t.Errorf("stream=%v: counted %d requests, want 3", stream, counted)
		}
	}
}

func TestReasoningMemoryDropsTheOldest(t *testing.T) {
	m := newReasoningMemory(250)
	for _, id := range []string{"a", "b", "c", "c"} {
		m.record("p", []types.ResponsesReplyItem{
			{Type: "reasoning", ID: "rs", EncryptedContent: strings.Repeat("x", 40)}, {Type: "function_call", CallID: id}})
	}
	_, hasA := m.calls[reasoningKey("p", "a")]
	_, hasC := m.calls[reasoningKey("p", "c")]
	if hasA || !hasC || len(m.order) != len(m.calls) || m.bytes > m.max {
		t.Errorf("a kept %v, c kept %v, %d keys for %d calls, %d bytes", hasA, hasC, len(m.order), len(m.calls), m.bytes)
	}
	m.forget(append([]string(nil), m.order...))
	if m.bytes != 0 || len(m.order) != 0 || len(m.calls) != 0 {
		t.Errorf("after forget: %d bytes, %d keys, %d calls", m.bytes, len(m.order), len(m.calls))
	}
}
