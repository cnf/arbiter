package ui

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/store"
)

// #88 phase 4: a request whose reasoning an operator rule changed is marked in
// the sessions lane (a `shaped` class on its node, the note on the node for the
// detail panel) and in the transcript list (a ↯ glyph). An unchanged request
// carries neither, and neither does one only mapped across wire formats: that
// note shows in the inspector alone.
func TestShapedRequestsAreMarked(t *testing.T) {
	now := time.Now().UTC()
	note := `router "policy" rule 0 set effort high → low`
	h, _ := newSeededHandler(t,
		store.Event{TraceID: "tr-shaped", SessionKey: "sess-shape", Kind: "client", Provider: "p", Model: "m",
			StatusCode: 200, Ts: now, LatencyMs: 100, ClientEffort: "high", SentEffort: "low", ReasoningNote: note, ReasoningShaped: true},
		store.Event{TraceID: "tr-mapped", SessionKey: "sess-shape", Kind: "client", Provider: "p", Model: "m",
			StatusCode: 200, Ts: now.Add(2 * time.Second), LatencyMs: 100, ClientThinking: "adaptive",
			ReasoningNote: "thinking adaptive dropped (no thinking field on the OpenAI wire)"},
		store.Event{TraceID: "tr-plain", SessionKey: "sess-shape", Kind: "client", Provider: "p", Model: "m",
			StatusCode: 200, Ts: now.Add(time.Second), LatencyMs: 100, ClientEffort: "high", SentEffort: "high"},
	)

	lanes := serve(t, h, "GET", "/admin/ui/sessions?live_only=0", false).Body.String()
	nodeClass := regexp.MustCompile(`class="node client ([^"]*)"`)
	var shaped, total int
	for _, m := range nodeClass.FindAllStringSubmatch(lanes, -1) {
		total++
		if strings.Contains(" "+m[1]+" ", " shaped ") {
			shaped++
		}
	}
	if total != 3 || shaped != 1 {
		t.Errorf("lane nodes: %d of %d shaped, want 1 of 3", shaped, total)
	}
	if !strings.Contains(lanes, `data-reasoning="router &#34;policy&#34; rule 0 set effort high → low"`) {
		t.Error("the shaped node does not carry its reasoning note for the detail panel")
	}

	transcript := serve(t, h, "GET", "/admin/ui/session?key=sess-shape", false).Body.String()
	if n := strings.Count(transcript, `<span class="hc shaped-glyph"`); n != 1 {
		t.Errorf("transcript list has %d ↯ glyphs, want 1", n)
	}
	if strings.Contains(lanes, "thinking adaptive dropped") {
		t.Error("a wire-format mapping note reached the lane; it belongs in the inspector only")
	}
	if !strings.Contains(transcript, "thinking adaptive dropped (no thinking field on the OpenAI wire)") {
		t.Error("the wire-format mapping note is missing from the inspector")
	}
}
