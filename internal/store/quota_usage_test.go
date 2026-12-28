package store

import (
	"context"
	"testing"
	"time"

	"github.com/cnf/arbiter/pkg/types"
)

// The tokens behind a quota window's rise: one provider, from the first
// sample up to but not including the last, classifier calls included, and
// each token counted once whichever way the upstream reports cached input.
func TestQuotaUsageBetween(t *testing.T) {
	r, db := newTestReader(t)
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) // rows are in UTC, as Record stamps them
	t1 := t0.Add(time.Hour)
	row := func(provider, kind string, ts time.Time, u types.Usage) {
		insertRow(t, db, Event{Provider: provider, Kind: kind, Ts: ts, Usage: u})
	}
	row("claude", "client", t0.Add(-time.Second), types.Usage{InputTokens: 1_000_000})
	// Input without the cached tokens (Anthropic).
	row("claude", "client", t0, types.Usage{InputTokens: 10, OutputTokens: 20, CacheWrite: 300, CacheRead: 5000})
	// Input with them (OpenAI-style): 100 uncached.
	row("claude", "client", t0.Add(time.Minute), types.Usage{InputTokens: 1000, OutputTokens: 5, CacheRead: 900})
	row("claude", "classifier", t0.Add(2*time.Minute), types.Usage{InputTokens: 7, OutputTokens: 1})
	row("other", "client", t0.Add(time.Minute), types.Usage{InputTokens: 1_000_000})
	row("claude", "client", t1, types.Usage{InputTokens: 1_000_000})

	// ts is compared as text: bounds in any zone must select the same rows.
	for _, zone := range []*time.Location{time.UTC, time.FixedZone("CET", 3600), time.FixedZone("EST", -5*3600)} {
		got, err := r.QuotaUsageBetween(context.Background(), "claude", t0.In(zone), t1.In(zone))
		if err != nil {
			t.Fatal(err)
		}
		if want := (QuotaUsage{Tokens: 330 + 105 + 8, CacheReadTokens: 5900}); got != want {
			t.Errorf("%s bounds: usage = %+v, want %+v", zone, got, want)
		}
	}

	none, err := r.QuotaUsageBetween(context.Background(), "idle", t0, t1)
	if err != nil || none != (QuotaUsage{}) {
		t.Errorf("no rows = (%+v, %v), want zero", none, err)
	}
}
