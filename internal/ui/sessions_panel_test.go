package ui

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/pkg/types"
)

// #114: each lane carries its own hidden session panel (shown in the detail
// column on hover), with the cost at full precision on its own row — the
// lane header keeps the rounded form.
func TestSessionsLaneCarriesItsOwnSessionPanel(t *testing.T) {
	now := time.Now().UTC()
	events := []store.Event{
		{TraceID: "tr-a", SessionKey: "sess-alpha", Kind: "client", Provider: "anthropic", Model: "m",
			StatusCode: 200, Ts: now.Add(-2 * time.Minute), LatencyMs: 100, Billing: "metered", Usage: types.Usage{CostUSD: 0.123456}},
		{TraceID: "tr-b", SessionKey: "sess-beta", Kind: "client", Provider: "anthropic", Model: "m",
			StatusCode: 200, Ts: now.Add(-time.Minute), LatencyMs: 100},
	}
	h, _ := newSeededHandler(t, events...)
	body := serve(t, h, "GET", "/admin/ui/sessions?live_only=0", false).Body.String()

	if n := strings.Count(body, `class="lane-panel-src" hidden`); n != 2 {
		t.Fatalf("want one hidden session panel per lane (2), got %d", n)
	}
	// Scoped: the alpha lane's panel names alpha's id and carries its full
	// cost; the rounded figure stays in the header.
	lane := regexp.MustCompile(`(?s)<div class="lane-row" data-session="sess-alpha".*?<div class="lane-panel-src" hidden>(.*?)</div>\s*</div>\s*<a class="open-link"`).FindStringSubmatch(body)
	if lane == nil {
		t.Fatalf("alpha lane's session panel not found\n%s", body)
	}
	for _, want := range []string{`<dt>session id</dt><dd title="sess-alpha">sess-alpha</dd>`, "<dd>" + fmtUSD(0.123456) + "</dd>", `class="stat wide"><dt>cost</dt>`} {
		if !strings.Contains(lane[1], want) {
			t.Errorf("alpha panel missing %q\n%s", want, lane[1])
		}
	}
	if !strings.Contains(body, `>$0.12</span>`) {
		t.Errorf("lane header should keep the rounded cost $0.12")
	}
}
