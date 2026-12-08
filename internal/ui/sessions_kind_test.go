package ui

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/store"
)

// Title and subagent calls are client-origin requests carrying a request kind.
// They arrive on the lane's main line, not as satellites, so the main-line
// node is where their kind has to show — before this, the legend named both
// colours and no node ever drew them.
func TestSessionsLaneMarksTitleAndSubagentNodes(t *testing.T) {
	now := time.Now().UTC()
	mk := func(trace, requestKind string, status int, off time.Duration) store.Event {
		return store.Event{
			TraceID: trace, SessionKey: "sess-kinds", Kind: "client", RequestKind: requestKind,
			Provider: "openrouter", Model: "m", StatusCode: status,
			Ts: now.Add(off), LatencyMs: 100,
		}
	}
	h, _ := newSeededHandler(t,
		mk("tr-1", "", 200, 0),
		mk("tr-2", "title", 200, time.Second),
		mk("tr-3", "subagent", 200, 2*time.Second),
		mk("tr-4", "subagent", 500, 3*time.Second),
	)
	body := serve(t, h, "GET", "/admin/ui/sessions?live_only=0", false).Body.String()

	nodeClass := regexp.MustCompile(`class="node client ([^"]*)"`)
	var classes []string
	for _, m := range nodeClass.FindAllStringSubmatch(body, -1) {
		classes = append(classes, m[1])
	}
	has := func(want string) bool {
		for _, c := range classes {
			if c == want {
				return true
			}
		}
		return false
	}
	for _, want := range []string{"s-ok", "s-ok rk-title", "s-ok rk-subagent", "s-err rk-subagent"} {
		if !has(want) {
			t.Errorf("no main-line node with classes %q; got %q", want, classes)
		}
	}
	// The detail panel reads request kind from the node itself.
	if !strings.Contains(body, `data-request-kind="title"`) {
		t.Error("the title node does not carry its request kind for the detail panel")
	}
}
