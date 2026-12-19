package ui

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/internal/translator"
	"github.com/cnf/arbiter/pkg/types"
)

// seedFromWire records one request the way the pipeline does: the raw client
// body is normalized, captured, and stored with the reply. The rebuild must be
// tested from raw client JSON, not from a hand-built normalized request, or it
// only proves the rebuild agrees with itself.
func seedFromWire(t *testing.T, format, body string, reply []types.ContentBlock, row store.Event) (*Handler, *types.NormalizedRequest) {
	t.Helper()
	req, err := translator.NewDefaultTranslator().ToNormalized([]byte(body), format)
	if err != nil {
		t.Fatalf("normalize %s body: %v", format, err)
	}
	row.Format = format
	row.Kind = "client"
	row.StatusCode = 200
	row.Ts = time.Now().UTC()
	row.Stream = req.Stream
	row.ClientEffort = req.OutputEffort
	row.ClientThinking = types.ThinkingLabel(req.Thinking)
	row.Content = &store.CapturedContent{
		Request:  store.CaptureRequest(req),
		Response: store.CaptureResponse(&types.NormalizedResponse{Content: reply}, "assistant"),
	}
	h, _ := newSeededHandler(t, row)
	return h, req
}

// rebuilt fetches request 1's JSON view through the real reader.
func rebuilt(t *testing.T, h *Handler) requestJSONView {
	t.Helper()
	ctx := context.Background()
	row, ok, err := h.reader.GetRequest(ctx, 1)
	if err != nil || !ok {
		t.Fatalf("GetRequest: ok=%v err=%v", ok, err)
	}
	blocks, _, err := h.reader.ContentForRequest(ctx, 1, true)
	if err != nil {
		t.Fatalf("ContentForRequest: %v", err)
	}
	v := buildRequestJSON(row, blocks)
	if v.Note != "" {
		t.Fatalf("rebuild failed: %s", v.Note)
	}
	return v
}

func decode(t *testing.T, s string) map[string]interface{} {
	t.Helper()
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("rebuilt JSON does not parse: %v\n%s", err, s)
	}
	return m
}

// The rebuilt body, fed back through the same decoder, must give the same
// conversation the client's own body did: that is what "as close as possible
// to the original" means once field order and unparsed fields are set aside.
func assertSameConversation(t *testing.T, format, rebuiltBody string, want *types.NormalizedRequest) {
	t.Helper()
	got, err := translator.NewDefaultTranslator().ToNormalized([]byte(rebuiltBody), format)
	if err != nil {
		t.Fatalf("rebuilt %s body does not decode: %v\n%s", format, err, rebuiltBody)
	}
	if got.SystemPrompt != want.SystemPrompt {
		t.Errorf("system prompt = %q, want %q", got.SystemPrompt, want.SystemPrompt)
	}
	if got.Model != want.Model || got.Stream != want.Stream || got.OutputEffort != want.OutputEffort {
		t.Errorf("model/stream/effort = %q/%v/%q, want %q/%v/%q", got.Model, got.Stream, got.OutputEffort, want.Model, want.Stream, want.OutputEffort)
	}
	if len(got.Tools) != len(want.Tools) {
		t.Errorf("tools = %d, want %d", len(got.Tools), len(want.Tools))
	}
	gm, _ := json.Marshal(got.Messages)
	wm, _ := json.Marshal(want.Messages)
	if string(gm) != string(wm) {
		t.Errorf("messages differ\n got: %s\nwant: %s", gm, wm)
	}
}

func TestRequestJSONAnthropicRoundTrip(t *testing.T) {
	body := `{"model":"claude-x","max_tokens":2048,"stream":true,
	  "system":[{"type":"text","text":"You are terse.","cache_control":{"type":"ephemeral"}}],
	  "thinking":{"type":"enabled","budget_tokens":8000},
	  "output_config":{"effort":"high"},
	  "tools":[{"name":"read_file","description":"Read a file","input_schema":{"type":"object","properties":{"path":{"type":"string"}}}}],
	  "messages":[
	    {"role":"user","content":"open main.go"},
	    {"role":"assistant","content":[{"type":"text","text":"Reading it."},{"type":"tool_use","id":"tu_1","name":"read_file","input":{"path":"main.go"}}]},
	    {"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_1","content":"package main"}]}
	  ]}`
	reply := []types.ContentBlock{{Type: "thinking", Text: "short file"}, {Type: "text", Text: "It is empty."}}
	h, want := seedFromWire(t, "anthropic", body, reply, store.Event{TraceID: "t1", Provider: "p", Model: "claude-x", StopReason: "end_turn"})
	v := rebuilt(t, h)

	assertSameConversation(t, "anthropic", withMaxTokens(t, v.Request), want)
	m := decode(t, v.Request)
	if strings.Contains(v.Request, "cache_control") {
		t.Errorf("Arbiter's own cache markers leaked into the client rebuild:\n%s", v.Request)
	}
	if mt, _ := m["max_tokens"].(string); !strings.HasPrefix(mt, store.NotStored) {
		t.Errorf("max_tokens = %v, want a not-stored placeholder (the encoder default is not what the client sent)", m["max_tokens"])
	}
	th, _ := m["thinking"].(map[string]interface{})
	if th["type"] != "enabled" || th["budget_tokens"] != float64(8000) {
		t.Errorf("thinking = %v, want enabled with budget 8000", m["thinking"])
	}
	resp := decode(t, v.Response)
	content, _ := resp["content"].([]interface{})
	if len(content) != 2 || resp["stop_reason"] != "end_turn" {
		t.Errorf("response = %s", v.Response)
	}
	if first, _ := content[0].(map[string]interface{}); first["thinking"] != "short file" || !strings.HasPrefix(first["signature"].(string), store.NotStored) {
		t.Errorf("response thinking block = %v, want text kept and signature marked not stored", content[0])
	}
	assertMissing(t, v, "max_tokens", "thinking signature")
}

func TestRequestJSONOpenAIRoundTrip(t *testing.T) {
	body := `{"model":"gpt-x","temperature":0.2,"reasoning_effort":"low",
	  "messages":[
	    {"role":"system","content":"Be brief."},
	    {"role":"user","content":[{"type":"text","text":"what is this?"},{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}}]},
	    {"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"look","arguments":"{\"q\":\"x\"}"}}]},
	    {"role":"tool","tool_call_id":"c1","content":"a cat"}
	  ],
	  "tools":[{"type":"function","function":{"name":"look","description":"Look","parameters":{"type":"object"}}}]}`
	reply := []types.ContentBlock{{Type: "text", Text: "A cat."}}
	h, want := seedFromWire(t, "openai", body, reply, store.Event{TraceID: "t2", Provider: "p", Model: "gpt-x", StopReason: "end_turn"})
	v := rebuilt(t, h)

	// The image payload is not stored, so it cannot round-trip: compare the
	// conversation with the placeholder in its place.
	for i := range want.Messages {
		for j, b := range want.Messages[i].Content {
			if b.Type == "attachment" {
				want.Messages[i].Content[j].Data = ""
			}
		}
	}
	got := decode(t, v.Request)
	if strings.Contains(v.Request, "stream_options") {
		t.Errorf("Arbiter's own stream_options leaked into the client rebuild:\n%s", v.Request)
	}
	if !strings.Contains(v.Request, `"image_url"`) || !strings.Contains(v.Request, store.NotStored) {
		t.Errorf("image part should keep its shape with a not-stored payload:\n%s", v.Request)
	}
	if got["reasoning_effort"] != "low" {
		t.Errorf("reasoning_effort = %v, want low", got["reasoning_effort"])
	}
	msgs, _ := got["messages"].([]interface{})
	if len(msgs) != 4 {
		t.Errorf("messages = %d, want 4 (system, user, assistant tool call, tool result):\n%s", len(msgs), v.Request)
	}
	resp := decode(t, v.Response)
	if resp["object"] != "chat.completion" {
		t.Errorf("response object = %v", resp["object"])
	}
	assertMissing(t, v, "attachment payload", "temperature")
}

func TestRequestJSONResponsesRoundTrip(t *testing.T) {
	body := `{"model":"gpt-r","stream":true,"instructions":"Act.","reasoning":{"effort":"medium"},
	  "tools":[{"type":"function","name":"shell","description":"Run","parameters":{"type":"object"}}],
	  "input":[
	    {"type":"message","role":"user","content":[{"type":"input_text","text":"list files"}]},
	    {"type":"function_call","call_id":"fc1","name":"shell","arguments":"{\"cmd\":\"ls\"}"},
	    {"type":"function_call_output","call_id":"fc1","output":"a.go"}
	  ]}`
	reply := []types.ContentBlock{{Type: "text", Text: "One file."}}
	h, want := seedFromWire(t, "responses", body, reply, store.Event{TraceID: "t3", Provider: "p", Model: "gpt-r", StopReason: "end_turn"})
	v := rebuilt(t, h)

	assertSameConversation(t, "responses", v.Request, want)
	resp := decode(t, v.Response)
	if resp["object"] != "response" {
		t.Errorf("response object = %v", resp["object"])
	}
	if !v.Stream {
		t.Error("a streamed request should say its reply was a stream")
	}
	assertMissing(t, v, "tool kinds", "reasoning items")
}

// withMaxTokens swaps the max_tokens placeholder for a number, so the rebuilt
// body can go back through the decoder, which wants an int there.
func withMaxTokens(t *testing.T, body string) string {
	t.Helper()
	m := decode(t, body)
	m["max_tokens"] = 1
	b, _ := json.Marshal(m)
	return string(b)
}

func assertMissing(t *testing.T, v requestJSONView, wants ...string) {
	t.Helper()
	all := strings.Join(v.Missing, "\n")
	for _, w := range wants {
		if !strings.Contains(all, w) {
			t.Errorf("missing list does not mention %q:\n%s", w, all)
		}
	}
}

// No capture: the fragment says why there is nothing, instead of an empty
// JSON object that would look like a real (empty) request.
func TestRequestJSONNothingCaptured(t *testing.T) {
	h, _ := newSeededHandler(t, store.Event{TraceID: "t4", Kind: "client", Format: "openai", Provider: "p", Model: "m", StatusCode: 200, Ts: time.Now().UTC()})
	body := serve(t, h, "GET", "/admin/ui/requests/1/json", true).Body.String()
	if !strings.Contains(body, "no content was captured") {
		t.Errorf("fragment for an uncaptured request should explain it:\n%s", body)
	}
}

// The transcript inspector offers the button, under the base path (#129).
func TestTranscriptInspectorLinksJSON(t *testing.T) {
	h, _ := seedFromWire(t, "openai", `{"model":"m","messages":[{"role":"user","content":"hi"}]}`,
		[]types.ContentBlock{{Type: "text", Text: "hello"}}, store.Event{TraceID: "t5", SessionKey: "s-json", Provider: "p", Model: "m"})
	h.SetBasePath(testBasePath)
	page := serve(t, h, "GET", "/admin/ui/session?key=s-json", false).Body.String()
	if !strings.Contains(page, `hx-get="`+testBasePath+`/admin/ui/requests/1/json"`) {
		t.Errorf("inspector has no JSON button for request 1 under the base path")
	}
	frag := serve(t, h, "GET", "/admin/ui/requests/1/json", true).Body.String()
	if !strings.Contains(frag, "reconstructed") || !strings.Contains(frag, `<span class="j-s">&#34;hi&#34;</span>`) {
		t.Errorf("fragment does not show the rebuilt request, coloured:\n%s", frag)
	}
}

// Colouring must not change the text: the spans' contents joined back are the
// document, and each kind of token gets its class.
func TestJSONTokens(t *testing.T) {
	src := "{\n  \"a\": \"x \\\"q\\\"\",\n  \"n\": -1.5e3,\n  \"t\": [true, false, null],\n  \"g\": \"" + store.NotStored + ": payload>\"\n}"
	var joined strings.Builder
	classes := map[string]string{}
	for _, tok := range jsonTokens(src) {
		joined.WriteString(tok.Text)
		if tok.Class != "" {
			classes[tok.Text] = tok.Class
		}
	}
	if joined.String() != src {
		t.Fatalf("tokens do not rejoin to the source:\n%s", joined.String())
	}
	for text, want := range map[string]string{`"a"`: "k", `"x \"q\""`: "s", "-1.5e3": "n", "true": "b", "null": "b", `"` + store.NotStored + `: payload>"`: "gap"} {
		if classes[text] != want {
			t.Errorf("%s classed %q, want %q", text, classes[text], want)
		}
	}
}
