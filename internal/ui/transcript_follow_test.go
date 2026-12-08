package ui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/store"
)

// The transcript offers "latest" and an off-by-default "follow" toggle, and
// carries the session's turn count for the latest jump to aim at.
func TestTranscriptHasLatestAndFollowControls(t *testing.T) {
	now := time.Now().UTC()
	key := "sess-follow"
	var events []store.Event
	for i := 0; i < 3; i++ {
		events = append(events, store.Event{
			TraceID: fmt.Sprintf("tr-%d", i), SessionKey: key, Kind: "client",
			Provider: "p", Model: "m", StatusCode: 200,
			Ts: now.Add(time.Duration(i) * time.Second), LatencyMs: 10,
		})
	}
	h, _ := newSeededHandler(t, events...)
	body := serve(t, h, "GET", "/admin/ui/session?key="+key, false).Body.String()

	if !strings.Contains(body, `id="jump-latest"`) {
		t.Error("the transcript has no jump-to-latest control")
	}
	if !strings.Contains(body, `<input type="checkbox" id="follow-toggle">`) {
		t.Error("the transcript has no follow toggle, or it is not off by default")
	}
	if !strings.Contains(body, `data-total="3"`) {
		t.Error("the list does not carry the turn count the latest jump aims at")
	}
}

// Follow polls the load-more fragment at the offset past the last loaded turn.
// With nothing new it must return no turns, only the end note it replaces;
// with a new turn it must return exactly that turn.
func TestTranscriptFollowPollFragment(t *testing.T) {
	now := time.Now().UTC()
	key := "sess-poll"
	mk := func(i int) store.Event {
		return store.Event{
			TraceID: fmt.Sprintf("tr-%d", i), SessionKey: key, Kind: "client",
			Provider: "p", Model: "m", StatusCode: 200,
			Ts: now.Add(time.Duration(i) * time.Second), LatencyMs: 10,
		}
	}
	h, _ := newSeededHandler(t, mk(0), mk(1))

	idle := serve(t, h, "GET", "/admin/ui/session?key="+key+"&offset=2", true).Body.String()
	if strings.Contains(idle, `class="row`) {
		t.Errorf("an idle poll returned turns:\n%s", idle)
	}
	if !strings.Contains(idle, "end of conversation") {
		t.Errorf("an idle poll did not return the end note it replaces:\n%s", idle)
	}

	h2, _ := newSeededHandler(t, mk(0), mk(1), mk(2))
	grown := serve(t, h2, "GET", "/admin/ui/session?key="+key+"&offset=2", true).Body.String()
	if n := strings.Count(grown, `data-seq="`); n != 1 || !strings.Contains(grown, `data-seq="3"`) {
		t.Errorf("a poll after one new turn returned %d turns, want just #3:\n%s", n, grown)
	}
}

// The footer shows the build, not the old "nothing is cached" note.
func TestFooterShowsVersion(t *testing.T) {
	h, _ := newSeededHandler(t)
	h.SetVersion("git-abc1234-20261208")
	body := serve(t, h, "GET", "/admin/ui/overview", false).Body.String()
	if !strings.Contains(body, "arbiter git-abc1234-20261208") {
		t.Error("the footer does not show the build version")
	}
	if strings.Contains(body, "nothing on this page is cached") {
		t.Error("the footer still carries the old caching note")
	}

	h.SetVersion("")
	if body := serve(t, h, "GET", "/admin/ui/overview", false).Body.String(); !strings.Contains(body, "unknown build") {
		t.Error("an unstamped build does not say so")
	}
}
