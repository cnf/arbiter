package ui

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/store"
)

// threadSession seeds one session holding a main thread (two turns), a title
// call and two subagent threads, one of which ran twice. The subagent's
// classifier call carries no thread key of its own and must follow its
// client row's trace onto the subagent's timeline.
func threadSession(t *testing.T) *Handler {
	t.Helper()
	now := time.Now().UTC()
	n := 0
	mk := func(trace, kind, requestKind, thread string) store.Event {
		n++
		return store.Event{
			TraceID: trace, SessionKey: "sess-threads", Kind: kind, RequestKind: requestKind,
			ThreadKey: thread, Provider: "openrouter", Model: "m", StatusCode: 200,
			Ts: now.Add(time.Duration(n) * time.Second), LatencyMs: 100,
		}
	}
	const subA = "sess-threads/subagent/aaaa1111"
	const subB = "sess-threads/subagent/bbbb2222"
	const title = "sess-threads/title/cccc3333"
	h, _ := newSeededHandler(t,
		mk("tr-1", "client", "", ""),
		mk("tr-2", "client", "title", title),
		mk("tr-3", "client", "subagent", subA),
		mk("tr-3", "classifier", "", ""),
		mk("tr-4", "client", "subagent", subB),
		mk("tr-5", "client", "subagent", subA),
		mk("tr-6", "client", "", ""),
	)
	return h
}

func TestSessionsLaneNestsChildThreads(t *testing.T) {
	h := threadSession(t)
	body := serve(t, h, "GET", "/admin/ui/sessions?live_only=0", false).Body.String()

	start := strings.Index(body, `<details class="lane-threads">`)
	if start < 0 {
		t.Fatalf("no collapsed child-thread block on the lane:\n%s", body)
	}
	mainPart, threadPart := body[:start], body[start:]

	// The main timeline keeps only the main thread's two client turns.
	if got := strings.Count(mainPart, `class="node client`); got != 2 {
		t.Errorf("main timeline has %d client nodes, want 2 (child threads must not sit on it)", got)
	}
	// Three threads, oldest first; subagent A holds both of its turns.
	threadRe := regexp.MustCompile(`data-thread="([^"]+)"`)
	var keys []string
	for _, m := range threadRe.FindAllStringSubmatch(threadPart, -1) {
		keys = append(keys, m[1])
	}
	want := []string{"sess-threads/title/cccc3333", "sess-threads/subagent/aaaa1111", "sess-threads/subagent/bbbb2222"}
	if strings.Join(keys, ",") != strings.Join(want, ",") {
		t.Fatalf("threads = %q, want %q", keys, want)
	}
	blocks := threadRe.Split(threadPart, -1)[1:]
	if got := strings.Count(blocks[1], `class="node client`); got != 2 {
		t.Errorf("subagent A's timeline has %d client nodes, want 2", got)
	}
	if !strings.Contains(blocks[1], "subagent · aaaa1111") {
		t.Error("subagent A's label is missing its kind and hash")
	}
	// The subagent's classifier call follows its trace onto the thread.
	if strings.Contains(mainPart, "classifier") || !strings.Contains(blocks[1], "classifier") {
		t.Error("the subagent's classifier call is not on the subagent's timeline")
	}
	if !strings.Contains(body, "<b>3</b> threads") {
		t.Error("the lane header does not count the child threads")
	}
}

func TestTranscriptOffersThreadFilter(t *testing.T) {
	h := threadSession(t)
	body := serve(t, h, "GET", "/admin/ui/session?key=sess-threads", false).Body.String()

	if !strings.Contains(body, `id="thread-filter"`) {
		t.Fatal("the transcript has no thread picker")
	}
	for _, opt := range []string{
		`<option value="sess-threads/subagent/aaaa1111">subagent · aaaa1111 (2)</option>`,
		`<option value="sess-threads/title/cccc3333">title · cccc3333 (1)</option>`,
	} {
		if !strings.Contains(body, opt) {
			t.Errorf("missing picker option %s", opt)
		}
	}
	// Every turn names its thread for the client-side filter; main turns name none.
	if got := strings.Count(body, `data-thread="sess-threads/subagent/aaaa1111"`); got != 2 {
		t.Errorf("%d turns tagged with subagent A's thread, want 2", got)
	}
	if got := strings.Count(body, `class="entry" data-thread=""`); got != 2 {
		t.Errorf("%d main-thread turns, want 2", got)
	}
}

// A session with a main thread keeps its child threads collapsed; one with
// only child threads (a subagent-only session) opens the block, or the lane
// reads as empty (#93).
func TestChildThreadBlockOpensOnlyWithoutMainThread(t *testing.T) {
	lane := serve(t, threadSession(t), "GET", "/admin/ui/sessions?live_only=0", false).Body.String()
	if !strings.Contains(lane, `<details class="lane-threads">`) {
		t.Error("a session with a main thread must keep its child threads collapsed")
	}

	now := time.Now().UTC()
	h, _ := newSeededHandler(t,
		store.Event{TraceID: "tr-1", SessionKey: "sess-subonly", Kind: "client", RequestKind: "subagent",
			ThreadKey: "sess-subonly/subagent/aaaa1111", Provider: "p", Model: "m", StatusCode: 200, Ts: now, LatencyMs: 1},
	)
	lane = serve(t, h, "GET", "/admin/ui/sessions?live_only=0", false).Body.String()
	if !strings.Contains(lane, `<details class="lane-threads" open>`) {
		t.Errorf("a subagent-only session's child threads are not shown open:\n%s", lane)
	}
	// No main line to draw: the only timeline is the thread's own.
	if got := strings.Count(lane, `class="lane-timeline"`); got != 1 {
		t.Errorf("subagent-only lane renders %d timelines, want 1 (no empty main line)", got)
	}
}

// A session with no child threads shows neither the lane block nor the picker.
func TestNoThreadsNoThreadUI(t *testing.T) {
	now := time.Now().UTC()
	h, _ := newSeededHandler(t, store.Event{
		TraceID: "tr-1", SessionKey: "sess-plain", Kind: "client", Provider: "p", Model: "m",
		StatusCode: 200, Ts: now, LatencyMs: 1,
	})
	lane := serve(t, h, "GET", "/admin/ui/sessions?live_only=0", false).Body.String()
	tr := serve(t, h, "GET", "/admin/ui/session?key=sess-plain", false).Body.String()
	if strings.Contains(lane, "lane-threads") || strings.Contains(tr, "thread-filter") {
		t.Error("thread UI rendered for a session with no child threads")
	}
}
