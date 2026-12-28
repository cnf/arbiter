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
	"github.com/cnf/arbiter/pkg/types"
)

// The window size is the tokens used divided by the rise they caused; what is
// left follows from the current utilization.
func TestQuotaTokens(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	samples := func(utils ...float64) []store.QuotaSample {
		var out []store.QuotaSample
		for i, u := range utils {
			out = append(out, store.QuotaSample{Provider: "claude", ObservedAt: t0.Add(time.Duration(i) * time.Hour), Utilization: u})
		}
		return out
	}
	usage := func(tokens int64, ok bool) quotaUsageFunc {
		return func(provider string, from, to time.Time) (store.QuotaUsage, bool) {
			if provider != "claude" || !from.Equal(t0) || !to.After(from) {
				t.Errorf("usage asked for %q %v to %v", provider, from, to)
			}
			return store.QuotaUsage{Tokens: tokens, CacheReadTokens: 2_500_000}, ok
		}
	}

	text, title, ok := quotaTokens(samples(0.10, 0.20, 0.35), 0.35, usage(100_000, true))
	if !ok || text != "≈ 400k tokens per window, ≈ 260k left" {
		t.Errorf("estimate = %q, %v", text, ok)
	}
	for _, want := range []string{"100.0k tokens", "10% → 35%", "not counted: 2.5M", "outside Arbiter"} {
		if !strings.Contains(title, want) {
			t.Errorf("title missing %q: %s", want, title)
		}
	}
	// Exactly five points counts, although 0.22-0.17 is a hair under 0.05.
	if _, _, ok := quotaTokens(samples(0.17, 0.22), 0.22, usage(100_000, true)); !ok {
		t.Error("a five-point rise gave no estimate")
	}
	if text, _, _ := quotaTokens(samples(0.5, 1.1), 1.1, usage(60_000, true)); !strings.HasSuffix(text, "≈ 0 left") {
		t.Errorf("an overfull window = %q, want 0 left", text)
	}

	for name, c := range map[string]struct {
		samples []store.QuotaSample
		usage   quotaUsageFunc
	}{
		"small rise":    {samples(0.10, 0.14), usage(100_000, true)},
		"one sample":    {samples(0.50), usage(100_000, true)},
		"no tokens":     {samples(0.10, 0.50), usage(0, true)},
		"failed read":   {samples(0.10, 0.50), usage(100_000, false)},
		"no store":      {samples(0.10, 0.50), nil},
		"falling usage": {samples(0.50, 0.10), usage(100_000, true)},
	} {
		if text, _, ok := quotaTokens(c.samples, 0.5, c.usage); ok {
			t.Errorf("%s: got estimate %q, want none", name, text)
		}
	}
}

func TestFmtTokensApprox(t *testing.T) {
	for v, want := range map[float64]string{
		0: "0", 42: "42", 996: "1k", 1234: "1.2k", 45_678: "46k", 456_789: "460k",
		996_000: "1M", 1_234_567: "1.2M", 45_678_901: "46M", 456_789_012: "460M",
	} {
		if got := fmtTokensApprox(v); got != want {
			t.Errorf("fmtTokensApprox(%v) = %q, want %q", v, got, want)
		}
	}
}

// No estimate where the samples or the usage cannot be tied to one window of
// one credential.
func TestQuotaRowsTokensNeedOneCredentialAndAReset(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	usage := func(string, time.Time, time.Time) (store.QuotaUsage, bool) {
		return store.QuotaUsage{Tokens: 100_000}, true
	}
	build := func(reset time.Time, extra ...store.QuotaSample) string {
		s := func(ago time.Duration, util float64) store.QuotaSample {
			return store.QuotaSample{Provider: "claude", Credential: "a", Window: "5h", Utilization: util, ResetAt: reset, ObservedAt: now.Add(-ago)}
		}
		snaps := []quota.Snapshot{{Provider: "claude", Credential: "a", ObservedAt: now,
			Windows: []quota.Window{{Name: "5h", Utilization: 0.5, ResetAt: reset}}}}
		return quotaRows(snaps, append(extra, s(time.Hour, 0.25), s(0, 0.5)), usage, now)[0].Windows[0].Tokens
	}
	reset := now.Add(time.Hour)
	if got := build(reset); got == "" {
		t.Error("one credential with a reset: no estimate")
	}
	if got := build(time.Time{}); got != "" {
		t.Errorf("no reset instant: got %q", got)
	}
	if got := build(reset, store.QuotaSample{Provider: "claude", Credential: "b", Window: "5h"}); got != "" {
		t.Errorf("a second credential in the history: got %q", got)
	}
	if got := build(reset, store.QuotaSample{Provider: "other", Credential: "b", Window: "5h"}); got == "" {
		t.Error("another provider's credential hid the estimate")
	}
}

// The card shows the estimate from real rows, with its basis in the tooltip.
func TestOverviewShowsQuotaTokens(t *testing.T) {
	now := time.Now().UTC()
	reset := now.Add(2 * time.Hour).Truncate(time.Second)
	path := filepath.Join(t.TempDir(), "test.db")
	w, err := store.NewSQLiteWriter(path, logging.NewStdoutLogger("error"))
	if err != nil {
		t.Fatal(err)
	}
	w.Record(store.Event{TraceID: "t1", Ts: now.Add(-30 * time.Minute), Format: "anthropic", Provider: "claude", Model: "m",
		RoutingRationale: "r", StatusCode: 200, Usage: types.Usage{InputTokens: 20_000, OutputTokens: 5_000, CacheRead: 90_000}})
	sample := func(ago time.Duration, util float64) store.QuotaSample {
		return store.QuotaSample{Provider: "claude", Credential: "c", Upstream: "claude", Window: "5h",
			Utilization: util, ResetAt: reset, ObservedAt: now.Add(-ago), PolledAt: now}
	}
	if _, err := w.SaveQuotaSamples(context.Background(), []store.QuotaSample{sample(40*time.Minute, 0.30), sample(10*time.Minute, 0.55)}); err != nil {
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
	h.SetQuota(fixedQuota{{Provider: "claude", Credential: "c", Upstream: "claude", ObservedAt: now.Add(-10 * time.Minute), PolledAt: now,
		Windows: []quota.Window{{Name: "5h", Utilization: 0.55, Status: "allowed", ResetAt: reset}}}})

	body := serve(t, h, "GET", "/admin/ui/overview?since="+testWindow, false).Body.String()
	for _, want := range []string{
		`<span class="q-tokens" title="Estimate: 25.0k tokens`,
		"≈ 100k tokens per window, ≈ 45k left</span>",
		"not counted: 90.0k",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("quota card missing %q", want)
		}
	}
}
