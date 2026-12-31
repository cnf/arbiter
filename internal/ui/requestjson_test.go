package ui

import (
	"context"
	"encoding/json"
	"regexp"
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
	v := buildRequestJSON(row, blocks, h.blockOrigins(ctx, row, blocks, nil), false)
	if v.Note != "" {
		t.Fatalf("rebuild failed: %s", v.Note)
	}
	return v
}

// text joins rendered tokens back into the JSON document they render.
func text(toks []jsonTok) string {
	var b strings.Builder
	for _, tok := range toks {
		b.WriteString(tok.Text)
	}
	return b.String()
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

	assertSameConversation(t, "anthropic", withMaxTokens(t, text(v.Request)), want)
	m := decode(t, text(v.Request))
	if strings.Contains(text(v.Request), "cache_control") {
		t.Errorf("Arbiter's own cache markers leaked into the client rebuild:\n%s", text(v.Request))
	}
	if mt, _ := m["max_tokens"].(string); !strings.HasPrefix(mt, store.NotStored) {
		t.Errorf("max_tokens = %v, want a not-stored placeholder (the encoder default is not what the client sent)", m["max_tokens"])
	}
	th, _ := m["thinking"].(map[string]interface{})
	if th["type"] != "enabled" || th["budget_tokens"] != float64(8000) {
		t.Errorf("thinking = %v, want enabled with budget 8000", m["thinking"])
	}
	resp := decode(t, text(v.Response))
	content, _ := resp["content"].([]interface{})
	if len(content) != 2 || resp["stop_reason"] != "end_turn" {
		t.Errorf("response = %s", text(v.Response))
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
	got := decode(t, text(v.Request))
	if strings.Contains(text(v.Request), "stream_options") {
		t.Errorf("Arbiter's own stream_options leaked into the client rebuild:\n%s", text(v.Request))
	}
	if !strings.Contains(text(v.Request), `"image_url"`) || !strings.Contains(text(v.Request), store.NotStored) {
		t.Errorf("image part should keep its shape with a not-stored payload:\n%s", text(v.Request))
	}
	if got["reasoning_effort"] != "low" {
		t.Errorf("reasoning_effort = %v, want low", got["reasoning_effort"])
	}
	msgs, _ := got["messages"].([]interface{})
	if len(msgs) != 4 {
		t.Errorf("messages = %d, want 4 (system, user, assistant tool call, tool result):\n%s", len(msgs), text(v.Request))
	}
	resp := decode(t, text(v.Response))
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

	assertSameConversation(t, "responses", text(v.Request), want)
	resp := decode(t, text(v.Response))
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

// Rendering must not change the document: the tokens joined back are what
// json.MarshalIndent writes, each kind of token gets its class, and a linked
// node wraps exactly the block it names.
func TestRenderJSON(t *testing.T) {
	doc := map[string]interface{}{
		"a": "x \"q\"", "n": -1.5e3, "t": []interface{}{true, false, nil},
		"g":        store.NotStored + ": payload>",
		"messages": []interface{}{map[string]interface{}{"role": "user", "content": "hello <b>"}},
	}
	l := &linker{byText: map[string]*jsonLink{"hello <b>": {Hash: "ab", Origin: 1, Here: true}}, byCall: map[string]*jsonLink{}, byRes: map[string]*jsonLink{}, byTool: map[string]*jsonLink{}}
	toks := renderJSON(doc, l)
	want, _ := json.MarshalIndent(doc, "", "  ")
	// MarshalIndent HTML-escapes; the renderer leaves that to the template.
	wantText := strings.NewReplacer(`\u003c`, "<", `\u003e`, ">").Replace(string(want))
	if got := text(toks); got != wantText {
		t.Fatalf("render differs from MarshalIndent:\n got: %s\nwant: %s", got, wantText)
	}
	classes := map[string]string{}
	opened := ""
	for i, tok := range toks {
		if tok.Class != "" {
			classes[tok.Text] = tok.Class
		}
		if tok.Open != nil {
			opened = toks[i+1].Text
			if !toks[i+2].Close {
				t.Errorf("linked node should wrap one token, got %+v", toks[i+2])
			}
		}
	}
	for text, want := range map[string]string{`"a"`: "k", `"x \"q\""`: "s", "-1500": "n", "true": "b", "null": "b", `"` + store.NotStored + `: payload>"`: "gap"} {
		if classes[text] != want {
			t.Errorf("%s classed %q, want %q", text, classes[text], want)
		}
	}
	if opened != `"hello <b>"` {
		t.Errorf("linked node wraps %q, want the message text", opened)
	}
}

// Turn 2 resends turn 1's exchange. Its JSON links that history back to turn
// 1, and its own newest message and reply to itself — with the same hash the
// inspector element carries, which is what the page joins them on.
func TestRequestJSONLinksHistoryToItsTurn(t *testing.T) {
	now := time.Now().UTC()
	tr := translator.NewDefaultTranslator()
	ev := func(trace, body string, reply string, at time.Time) store.Event {
		req, err := tr.ToNormalized([]byte(body), "openai")
		if err != nil {
			t.Fatal(err)
		}
		return store.Event{TraceID: trace, SessionKey: "s-link", Kind: "client", Format: "openai", Provider: "p", Model: "m",
			StatusCode: 200, Ts: at, ArrivalTs: at,
			Content: &store.CapturedContent{
				Request:  store.CaptureRequest(req),
				Response: store.CaptureResponse(&types.NormalizedResponse{Content: []types.ContentBlock{types.TextBlock(reply)}}, "assistant"),
			}}
	}
	h, _ := newSeededHandler(t,
		ev("t1", `{"model":"m","messages":[{"role":"user","content":"first question"}]}`, "first answer", now),
		ev("t2", `{"model":"m","messages":[{"role":"user","content":"first question"},{"role":"assistant","content":"first answer"},{"role":"user","content":"second question"}]}`, "second answer", now.Add(time.Second)),
	)
	frag := serve(t, h, "GET", "/admin/ui/requests/2/json", true).Body.String()

	node := func(text string) string {
		i := strings.Index(frag, "&#34;"+text+"&#34;")
		if i < 0 {
			t.Fatalf("%q not in fragment:\n%s", text, frag)
		}
		open := strings.LastIndex(frag[:i], `<span class="jn `)
		if o := strings.LastIndex(frag[:i], `<span class="jn"`); o > open {
			open = o
		}
		if open < 0 {
			t.Fatalf("%q is not inside a linked node", text)
		}
		return frag[open:i]
	}
	for _, earlier := range []string{"first question", "first answer"} {
		n := node(earlier)
		if !strings.Contains(n, `data-origin="1"`) || !strings.Contains(n, `data-seq="1"`) || !strings.Contains(n, "jn-earlier") {
			t.Errorf("%q should link back to turn 1: %s", earlier, n)
		}
	}
	for _, own := range []string{"second question", "second answer"} {
		if n := node(own); !strings.Contains(n, `data-origin="2"`) || strings.Contains(n, "data-seq") {
			t.Errorf("%q should link to this request: %s", own, n)
		}
	}

	// The inspector element for turn 2's message carries the same hash.
	page := serve(t, h, "GET", "/admin/ui/session?key=s-link", false).Body.String()
	n := node("second question")
	i := strings.Index(n, `data-hash="`) + len(`data-hash="`)
	hash := n[i : i+64]
	if !strings.Contains(page, `<div data-hash="`+hash+`">`) {
		t.Errorf("no inspector element carries the JSON node's hash %s", hash)
	}
}

// A pre-guardrail rewrote the system prompt: the inspector's preamble button
// carries the after-guardrails hash, the default JSON view the client's. The
// JSON node must carry the other one too, or the two never link (seen live).
func TestRequestJSONLinksGuardrailedPreamble(t *testing.T) {
	req, err := translator.NewDefaultTranslator().ToNormalized([]byte(`{"model":"m","messages":[{"role":"system","content":"be terse"},{"role":"user","content":"hi"}]}`), "openai")
	if err != nil {
		t.Fatal(err)
	}
	guarded := *req
	guarded.SystemPrompt = "GUARD\n\n" + req.SystemPrompt
	now := time.Now().UTC()
	h, _ := newSeededHandler(t, store.Event{TraceID: "t", SessionKey: "s-gr", Kind: "client", Format: "openai", Provider: "p", Model: "m",
		StatusCode: 200, Ts: now, ArrivalTs: now, Content: &store.CapturedContent{
			Request: store.CaptureRequest(req), RequestGuardrailed: store.CaptureRequest(&guarded),
			Response: store.CaptureResponse(&types.NormalizedResponse{Content: []types.ContentBlock{types.TextBlock("ok")}}, "assistant"),
		}})
	page := serve(t, h, "GET", "/admin/ui/session?key=s-gr", false).Body.String()
	m := regexp.MustCompile(`data-preamble-trigger data-hash="([0-9a-f]{64})"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatal("preamble button carries no hash")
	}
	for _, view := range []string{"", "?view=guardrailed"} {
		frag := serve(t, h, "GET", "/admin/ui/requests/1/json"+view, true).Body.String()
		if !strings.Contains(frag, `data-hash="`+m[1]+`"`) && !strings.Contains(frag, `data-hash-alt="`+m[1]+`"`) {
			t.Errorf("JSON view %q has no node for the preamble button's block %s", view, m[1])
		}
	}
}

func TestSplitNewlineEscapes(t *testing.T) {
	for in, want := range map[string][]string{
		`"a\nb"`:      {`"a`, `b"`},
		`"a\\nb"`:     {`"a\\nb"`}, // an escaped backslash, then a plain n
		`"a\\\nb"`:    {`"a\\`, `b"`},
		`"no breaks"`: {`"no breaks"`},
	} {
		got := splitNewlineEscapes(in)
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("split %s = %q, want %q", in, got, want)
		}
	}
}
