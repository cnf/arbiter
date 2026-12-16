package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/quota"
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

func TestOverviewHidesQuotaWithoutSource(t *testing.T) {
	h, _ := newSeededHandler(t)
	body := serve(t, h, "GET", "/admin/ui/overview?since="+testWindow, false).Body.String()
	if strings.Contains(body, `class="quota-strip"`) {
		t.Error("quota card shown with no quota source configured")
	}
}
