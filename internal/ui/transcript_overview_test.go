package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/pkg/types"
)

// The transcript ships a session overview (#94): a pinned entry above #1 with
// no turn number, and an inspector with whole-session stats and the current
// and summed context breakdowns side by side. A load-more fragment carries
// neither, since the page already has them.
func TestTranscriptShowsSessionOverview(t *testing.T) {
	now := time.Now().UTC()
	key := "sess-overview"
	block := func(n int) *store.CapturedContent {
		return &store.CapturedContent{Request: []store.Block{
			{MsgIndex: 0, Position: 0, Role: "system", Kind: "text", Body: []byte(strings.Repeat("s", 100))},
			{MsgIndex: 1, Position: 0, Role: "user", Kind: "text", Body: []byte(strings.Repeat("u", n))},
		}}
	}
	events := []store.Event{
		{TraceID: "tr-1", SessionKey: key, Kind: "client", Provider: "claude", Model: "opus",
			StatusCode: 200, Ts: now, LatencyMs: 100, TTFTMs: 40,
			Usage: types.Usage{InputTokens: 10, CacheRead: 90, CostUSD: 0.5}, Content: block(100)},
		{TraceID: "tr-2", SessionKey: key, Kind: "client", Provider: "claude", Model: "opus",
			StatusCode: 200, Ts: now.Add(time.Second), LatencyMs: 300, TTFTMs: 60,
			Usage: types.Usage{InputTokens: 30, CacheRead: 270, CostUSD: 0.5}, Content: block(500)},
		{TraceID: "tr-2", SessionKey: key, Kind: "classifier", Provider: "local", Model: "tiny",
			StatusCode: 200, Ts: now.Add(time.Second), LatencyMs: 5},
	}
	h, _ := newSeededHandler(t, events...)
	h.SetConfig(&config.Config{Providers: map[string]config.ProviderConfig{"claude": {Type: "anthropic"}}})
	body := serve(t, h, "GET", "/admin/ui/session?key="+key, false).Body.String()

	for _, want := range []string{
		`id="overview-row" data-id="overview"`,
		`class="inspector overview-inspector" data-id="overview"`,
		"session overview",
		"median latency", "200ms", // (100+300)/2
		"median first token", "50ms",
		"cache hit", "90.0%", // 360 / (360 + 40)
		"claude/opus", "local/tiny",
		"current (turn #2) · 300 tokens",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("overview missing %q", want)
		}
	}
	if strings.Contains(body, "all requests") {
		t.Error("the cumulative all-requests context column should be gone")
	}
	if i := strings.Index(body, `id="overview-row"`); i >= 0 {
		end := strings.Index(body[i:], "</div>")
		if strings.Contains(body[i:i+end], `class="seq"`) {
			t.Error("overview must not be numbered as a turn")
		}
	}
	// The overview entry sits above the list, not inside it.
	if i, j := strings.Index(body, `id="overview-row"`), strings.Index(body, `id="list"`); i < 0 || i > j {
		t.Error("overview entry should precede #list")
	}

	// Cost in the overview uses the compact ¤ form for virtual spend, not the
	// word "virtual" (#114's convention); claude here has no billing set, so
	// a subscription row is needed to see it.
	sub := events[0]
	sub.TraceID, sub.Billing, sub.Ts, sub.Content = "tr-sub", "subscription", now.Add(-time.Second), nil
	h2, _ := newSeededHandler(t, sub)
	ov := serve(t, h2, "GET", "/admin/ui/session?key="+key, false).Body.String()
	if i := strings.Index(ov, `class="inspector overview-inspector"`); i < 0 || !strings.Contains(ov[i:], "¤0.50") {
		t.Error("overview should show virtual cost as ¤0.50")
	}
	// The turn row and the toolbar total use ¤ too; "virtual" only in titles.
	if !strings.Contains(ov, `">¤0.5000</span>`) {
		t.Error("turn row should show its virtual cost as ¤0.5000")
	}
	if !strings.Contains(ov, "<b>¤0.50</b>") {
		t.Error("toolbar total should show virtual cost as ¤0.50")
	}

	more := serve(t, h, "GET", "/admin/ui/session?key="+key+"&offset=1&limit=1", true).Body.String()
	if strings.Contains(more, "overview") {
		t.Error("a load-more fragment must not carry the overview again")
	}
}

// The overview names the session the way its Sessions lane does: the
// generated title, with the opening message under it; without a title, the
// opening message alone. A turn's tool result never stands in for either.
func TestTranscriptOverviewShowsTitleAndOpening(t *testing.T) {
	now := time.Now().UTC()
	user := func(i int, s string) store.Block {
		return store.Block{MsgIndex: i, Role: "user", Kind: "text", Body: []byte(s)}
	}
	turn := func(key, trace string, at time.Duration, blocks ...store.Block) store.Event {
		return store.Event{TraceID: trace, SessionKey: key, Kind: "client", Provider: "p", Model: "m",
			StatusCode: 200, Ts: now.Add(at), LatencyMs: 1, Content: &store.CapturedContent{Request: blocks}}
	}
	title := store.Event{TraceID: "t2", SessionKey: "titled", ThreadKey: "titled/title/abcd1234", RequestKind: "title",
		Kind: "client", Provider: "p", Model: "m", StatusCode: 200, Ts: now.Add(time.Second), LatencyMs: 1,
		Content: &store.CapturedContent{
			Request:  []store.Block{user(0, "fix the parser")},
			Response: []store.Block{{MsgIndex: 0, Role: "assistant", Kind: "text", Body: []byte(`{"title": "Parser repair"}`)}},
		}}
	h, _ := newSeededHandler(t,
		turn("titled", "t1", 0, user(0, "fix the parser")),
		title,
		turn("titled", "t3", 2*time.Second, user(0, "fix the parser"), user(2, "now add tests")),
		turn("untitled", "u1", 0, user(0, "just a question")),
	)
	h.SetCaptureContent(true)

	overview := func(key string) string {
		body := serve(t, h, "GET", "/admin/ui/session?key="+key, false).Body.String()
		i := strings.Index(body, `class="inspector overview-inspector"`)
		if i < 0 {
			t.Fatalf("%s: no overview inspector", key)
		}
		return body[i:]
	}

	ov := overview("titled")
	for _, want := range []string{
		`<div class="ov-title">Parser repair</div>`,
		`<div class="label">opened with</div>`,
		`<div class="ov-opening">&quot;fix the parser&quot;</div>`,
	} {
		if !strings.Contains(ov, want) {
			t.Errorf("titled overview missing %q", want)
		}
	}

	ov = overview("untitled")
	if strings.Contains(ov, `class="ov-title"`) {
		t.Error("untitled session should have no title line")
	}
	for _, want := range []string{
		`<div class="label">first message</div>`,
		`<div class="ov-opening">&quot;just a question&quot;</div>`,
	} {
		if !strings.Contains(ov, want) {
			t.Errorf("untitled overview missing %q", want)
		}
	}
}

// An unknown session has no overview to show.
func TestTranscriptUnknownSessionHasNoOverview(t *testing.T) {
	h, _ := newSeededHandler(t)
	body := serve(t, h, "GET", "/admin/ui/session?key=nope", false).Body.String()
	if strings.Contains(body, `id="overview-row"`) {
		t.Error("an unknown session should not render the overview entry")
	}
}
