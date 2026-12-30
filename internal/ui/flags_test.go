package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/pkg/types"
)

// #165: a flagged reply is marked on its lane, also inside a folded run or a
// collapsed thread, and explained in the transcript.
func TestFlaggedRepliesAreMarked(t *testing.T) {
	now := time.Now().UTC()
	ev := func(trace, thread string, turn int, after time.Duration, flags ...types.ReplyFlag) store.Event {
		return store.Event{TraceID: trace, SessionKey: "sess-flag", ThreadKey: thread, UserTurn: turn, Kind: "client",
			Provider: "p", Model: "m", StatusCode: 200, Ts: now.Add(after), ArrivalTs: now.Add(after), LatencyMs: 100, Flags: flags}
	}
	h, _ := newSeededHandler(t,
		// The older of two requests folded into one node.
		ev("a", "", 1, 0, types.ReplyFlag{Guardrail: "own", Phrase: "ToS", Place: "reasoning", Excerpt: "this <breaks> the ToS"}),
		ev("b", "", 1, time.Second),
		ev("c", "", 2, 2*time.Second),
		ev("d", "sess-flag/sub", 1, 3*time.Second, types.ReplyFlag{Guardrail: "own", Phrase: "unethical", Place: "text"}),
	)

	lanes := serve(t, h, "GET", "/admin/ui/sessions?live_only=0", false).Body.String()
	if n := strings.Count(lanes, `data-flags="`); n != 2 {
		t.Errorf("%d nodes flagged, want 2", n)
	}
	for _, want := range []string{`data-flags="&#34;ToS&#34; in reasoning"`, `data-flags="&#34;unethical&#34; in text"`, "<b>2</b> flagged"} {
		if !strings.Contains(lanes, want) {
			t.Errorf("lanes: missing %s", want)
		}
	}

	transcript := serve(t, h, "GET", "/admin/ui/session?key=sess-flag", false).Body.String()
	if n := strings.Count(transcript, `class="hc flag-glyph"`); n != 2 {
		t.Errorf("%d list rows flagged, want 2", n)
	}
	for _, want := range []string{"this &lt;breaks&gt; the ToS", "(text not stored)"} {
		if !strings.Contains(transcript, want) {
			t.Errorf("transcript: missing %q", want)
		}
	}
}
