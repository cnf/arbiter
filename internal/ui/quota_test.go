package ui

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/logging"
	"github.com/cnf/arbiter/internal/quota"
	"github.com/cnf/arbiter/internal/store"
)

type fixedQuota []quota.Snapshot

func (f fixedQuota) Snapshots() []quota.Snapshot { return f }

func (f fixedQuota) Gen() uint64 { return 1 }

// #90: the Overview shows each credential's windows with their level, which
// one is limiting, when they reset, and how old the numbers are. A window
// whose reset time has passed shows no percentage — it describes a window
// that is over.
func TestOverviewShowsQuotaWindows(t *testing.T) {
	now := time.Now()
	h, _ := newSeededHandler(t)
	h.SetQuota(fixedQuota{{
		Provider: "claude", Credential: "claude-main.json", Upstream: "claude",
		ObservedAt: now.Add(-12 * time.Minute), PolledAt: now, Limiting: "5h",
		Windows: []quota.Window{
			{Name: "5h", Utilization: 0.95, Status: "allowed_warning", ResetAt: now.Add(20 * time.Minute)},
			{Name: "7d", Utilization: 0.15, Status: "allowed", ResetAt: now.Add(-time.Minute)},
		},
	}})
	body := serve(t, h, "GET", "/admin/ui/overview?since="+testWindow, false).Body.String()

	for _, want := range []string{
		`class="q-win warn limiting"`,
		`<span class="q-pct">5% left</span>`,
		`<span class="q-cred">Anthropic</span>`,
		`title="credential: claude-main.json"`,
		"as of 12 min ago (last request)",
		"no newer data",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("quota card missing %q", want)
		}
	}
	if strings.Contains(body, "85% left") {
		t.Error("an already-reset window still shows its old utilization")
	}
}

// #97: OpenRouter credit shows as metered credit in dollars, with the key
// limit as a window and the account balance and today's spend beside it.
func TestOverviewShowsOpenRouterCredit(t *testing.T) {
	now := time.Now()
	bal, today := 18.5, 15.0
	h, _ := newSeededHandler(t)
	h.SetQuota(fixedQuota{{
		Provider: "openrouter", Credential: "sk-or-v1-abc", Upstream: "openrouter",
		Metered: true, PolledAt: now.Add(-2 * time.Minute), ObservedAt: now.Add(-2 * time.Minute),
		Balance: &bal, UsageToday: &today,
		Windows: []quota.Window{{Name: "daily", Utilization: 0.75, Limit: 20, Remaining: 5, ResetAt: now.Add(3 * time.Hour)}},
	}})
	body := serve(t, h, "GET", "/admin/ui/overview?since="+testWindow, false).Body.String()
	for _, want := range []string{
		`<span class="q-cred">OpenRouter</span>`,
		">metered credit<",
		"$18.50 balance",
		"$15.00 today",
		`<span class="q-pct">$5.00 of $20.00 left</span>`,
		"read 2 min ago",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("openrouter card missing %q", want)
		}
	}
	if strings.Contains(body, "no quota data yet") {
		t.Error("metered row without windows text shown")
	}
}

// OpenAI has no balance to show: month and day spend, and the monthly limit.
func TestOverviewShowsOpenAISpend(t *testing.T) {
	now := time.Now()
	today, month := 2.5, 25.0
	h, _ := newSeededHandler(t)
	h.SetQuota(fixedQuota{{
		Provider: "openai", Credential: "organization", Upstream: "openai",
		Metered: true, PolledAt: now, ObservedAt: now, UsageToday: &today, UsageMonth: &month,
		Windows: []quota.Window{{Name: "monthly", Utilization: 0.25, Limit: 100, Remaining: 75, ResetAt: now.Add(time.Hour)}},
	}})
	body := serve(t, h, "GET", "/admin/ui/overview?since="+testWindow, false).Body.String()
	for _, want := range []string{
		`<span class="q-cred">OpenAI</span>`,
		"$2.50 today",
		"$25.00 this month",
		`<span class="q-pct">$75.00 of $100.00 left</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("openai card missing %q", want)
		}
	}
}

// OpenCode Go is a subscription read live: windows in percent, and an age that
// does not claim to be the last request's.
func TestOverviewShowsOpenCodeGo(t *testing.T) {
	now := time.Now()
	h, _ := newSeededHandler(t)
	h.SetQuota(fixedQuota{{
		Provider: "go", Upstream: "opencode-go", Live: true,
		PolledAt: now.Add(-2 * time.Minute), ObservedAt: now.Add(-2 * time.Minute),
		Windows: []quota.Window{{Name: "5h", Utilization: 0.3, ResetAt: now.Add(time.Hour)}},
	}})
	body := serve(t, h, "GET", "/admin/ui/overview?since="+testWindow, false).Body.String()
	for _, want := range []string{`<span class="q-cred">OpenCode Go</span>`, "70% left", "read 2 min ago"} {
		if !strings.Contains(body, want) {
			t.Errorf("opencode go card missing %q", want)
		}
	}
	if strings.Contains(body, "(last request)") {
		t.Error("a live reading is labelled as the last request's")
	}
}

func TestOverviewHidesQuotaWithoutSource(t *testing.T) {
	h, _ := newSeededHandler(t)
	body := serve(t, h, "GET", "/admin/ui/overview?since="+testWindow, false).Body.String()
	if strings.Contains(body, `class="quota-strip"`) {
		t.Error("quota card shown with no quota source configured")
	}
}

// #133: sparkline geometry — two or more points from the current window draw
// a path in a 64x16 box, with x spread from the first sample to the window's
// reset and y inverted so full utilization is at the top. One point is not a
// curve, so no spark.
func TestQuotaSparkSVG(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	reset := t0.Add(4 * time.Hour)
	s := func(off time.Duration, util float64) store.QuotaSample {
		return store.QuotaSample{ObservedAt: t0.Add(off), Utilization: util, ResetAt: reset}
	}
	path, title, ok := quotaSparkSVG([]store.QuotaSample{s(0, 0.25), s(time.Hour, 0.75)}, reset)
	if !ok {
		t.Fatal("two points should draw a sparkline")
	}
	// First point: x=0, y=16*(1-0.25)=12. Second: x=64*1h/4h=16, y=16*(1-0.75)=4.
	if !strings.HasPrefix(path, "M0.0 12.0 ") || !strings.Contains(path, "L16.0 4.0") {
		t.Errorf("path = %q, want M0.0 12.0 ... L16.0 4.0", path)
	}
	if !strings.Contains(title, "2 samples this window") || !strings.Contains(title, "25%") || !strings.Contains(title, "75%") {
		t.Errorf("title = %q", title)
	}

	if _, _, ok := quotaSparkSVG([]store.QuotaSample{s(0, 0.25)}, reset); ok {
		t.Error("a single sample must not draw a sparkline")
	}
	if _, _, ok := quotaSparkSVG(nil, reset); ok {
		t.Error("no samples must not draw a sparkline")
	}
}

// quotaRowSamples keeps one window of the current period only: the same
// credential/window from an earlier reset belongs to a window that is over.
func TestQuotaRowSamplesPicksCurrentWindow(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	reset := t0.Add(4 * time.Hour)
	oldReset := reset.Add(-5 * time.Hour)
	all := []store.QuotaSample{
		{Provider: "claude", Credential: "c1", Window: "5h", ObservedAt: t0.Add(-6 * time.Hour), ResetAt: oldReset},
		{Provider: "claude", Credential: "c1", Window: "5h", ObservedAt: t0, ResetAt: reset},
		{Provider: "claude", Credential: "c1", Window: "7d", ObservedAt: t0, ResetAt: reset},
		{Provider: "claude", Credential: "c2", Window: "5h", ObservedAt: t0, ResetAt: reset},
		{Provider: "openrouter", Credential: "c1", Window: "5h", ObservedAt: t0, ResetAt: reset},
	}
	got := quotaRowSamples(all, "claude", "c1", "5h", reset)
	if len(got) != 1 || !got[0].ObservedAt.Equal(t0) {
		t.Errorf("samples = %+v, want only the current claude/c1/5h one", got)
	}
	// No reset instant on the live window: every sample for that key is used.
	if n := len(quotaRowSamples(all, "claude", "c1", "5h", time.Time{})); n != 2 {
		t.Errorf("with no reset instant: %d samples, want 2", n)
	}
}

// #133: the Overview quota card draws the current window's recorded fill as a
// sparkline once two samples exist, and nothing when the store is disabled.
func TestOverviewShowsQuotaSparkline(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	reset := now.Add(2 * time.Hour)
	path := filepath.Join(t.TempDir(), "test.db")
	w, err := store.NewSQLiteWriter(path, logging.NewStdoutLogger("error"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.SaveQuotaSamples(context.Background(), []store.QuotaSample{
		{Provider: "claude", Credential: "claude-main.json", Upstream: "claude", Window: "5h",
			Utilization: 0.30, Status: "allowed", ResetAt: reset, ObservedAt: now.Add(-40 * time.Minute), PolledAt: now},
		{Provider: "claude", Credential: "claude-main.json", Upstream: "claude", Window: "5h",
			Utilization: 0.55, Status: "allowed", ResetAt: reset, ObservedAt: now.Add(-10 * time.Minute), PolledAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r, err := store.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, logging.NewStdoutLogger("error"))
	h.SetQuota(fixedQuota{{
		Provider: "claude", Credential: "claude-main.json", Upstream: "claude",
		ObservedAt: now.Add(-10 * time.Minute), PolledAt: now, Limiting: "5h",
		Windows: []quota.Window{{Name: "5h", Utilization: 0.55, Status: "allowed", ResetAt: reset}},
	}})

	body := serve(t, h, "GET", "/admin/ui/overview?since="+testWindow, false).Body.String()
	if !strings.Contains(body, `class="q-spark"`) {
		t.Errorf("quota card has no sparkline:\n%s", body)
	}
	if !strings.Contains(body, "2 samples this window: 30% → 55% used") {
		t.Errorf("sparkline tooltip missing or wrong:\n%s", body)
	}
}

// With the store disabled the Overview returns the empty page before it fills
// the quota card (the card needs stored figures for its sparkline and live
// numbers alike) — so no spark and no card, not a card without a curve.
func TestOverviewQuotaWithoutStoreHasNoSpark(t *testing.T) {
	now := time.Now()
	h := newTestHandler()
	h.SetQuota(fixedQuota{{
		Provider: "claude", Credential: "claude-main.json", Upstream: "claude",
		ObservedAt: now.Add(-12 * time.Minute), PolledAt: now,
		Windows: []quota.Window{{Name: "5h", Utilization: 0.95, Status: "allowed_warning", ResetAt: now.Add(20 * time.Minute)}},
	}})
	body := serve(t, h, "GET", "/admin/ui/overview?since="+testWindow, false).Body.String()
	if strings.Contains(body, `class="q-spark"`) {
		t.Error("sparkline rendered with the store disabled")
	}
	if strings.Contains(body, `class="quota-strip"`) {
		t.Error("quota card rendered with the store disabled")
	}
}
