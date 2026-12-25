package store

import (
	"context"
	"testing"
	"time"

	"github.com/cnf/arbiter/pkg/types"
)

// ModelUsage must group by provider+model, count errors, split real from
// virtual cost, average TTFT over measured rows only, and exclude
// classifier traffic and rows outside the window.
func TestModelUsageGroupsAndAggregates(t *testing.T) {
	r, db := newTestReader(t)
	now := time.Now().UTC()

	insertRow(t, db, Event{Ts: now, Provider: "claude", Model: "sonnet", LatencyMs: 1000, TTFTMs: 200,
		Usage: types.Usage{InputTokens: 10, OutputTokens: 5, CacheRead: 90, CostUSD: 1.0}, Billing: "subscription"})
	insertRow(t, db, Event{Ts: now, Provider: "claude", Model: "sonnet", LatencyMs: 3000, StatusCode: 500,
		Usage: types.Usage{InputTokens: 10, CostUSD: 0.5}, Billing: "metered"})
	insertRow(t, db, Event{Ts: now, Provider: "claude", Model: "haiku", LatencyMs: 100})
	insertRow(t, db, Event{Ts: now, Provider: "claude", Model: "sonnet", Kind: "classifier", LatencyMs: 9999})
	insertRow(t, db, Event{Ts: now.Add(-48 * time.Hour), Provider: "claude", Model: "sonnet", LatencyMs: 9999})

	rows, err := r.ModelUsage(context.Background(), WindowFrom(24*time.Hour))
	if err != nil {
		t.Fatalf("ModelUsage: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("got %d groups, want 2: %+v", len(rows), rows)
	}
	var s ModelUsage
	for _, u := range rows {
		if u.Model == "sonnet" {
			s = u
		}
	}
	if s.Requests != 2 || s.Errors != 1 {
		t.Errorf("requests/errors = %d/%d, want 2/1 (classifier and out-of-window rows excluded)", s.Requests, s.Errors)
	}
	if s.AvgLatencyMs != 2000 {
		t.Errorf("AvgLatencyMs = %d, want 2000", s.AvgLatencyMs)
	}
	if s.AvgTTFTMs != 200 {
		t.Errorf("AvgTTFTMs = %d, want 200 (unmeasured rows must not pull the average down)", s.AvgTTFTMs)
	}
	if s.CostUSD != 1.5 || s.RealCostUSD != 0.5 {
		t.Errorf("cost list/real = %v/%v, want 1.5/0.5", s.CostUSD, s.RealCostUSD)
	}
	if s.CacheReadTokens != 90 || s.InputTokens != 20 {
		t.Errorf("cache read/input = %d/%d, want 90/20", s.CacheReadTokens, s.InputTokens)
	}
	if s.LastSeen == "" {
		t.Error("LastSeen empty")
	}
}

// ClassifierUsage is ModelUsage over classifier calls only (#138).
func TestClassifierUsage(t *testing.T) {
	r, db := newTestReader(t)
	now := time.Now().UTC()
	insertRow(t, db, Event{Ts: now, Provider: "or", Model: "jev", Kind: "classifier", LatencyMs: 200})
	insertRow(t, db, Event{Ts: now, Provider: "or", Model: "jev", Kind: "classifier", LatencyMs: 400, StatusCode: 503})
	insertRow(t, db, Event{Ts: now, Provider: "or", Model: "jev", LatencyMs: 9000}) // client

	rows, err := r.ClassifierUsage(context.Background(), WindowFrom(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Requests != 2 || rows[0].Errors != 1 || rows[0].AvgLatencyMs != 300 {
		t.Fatalf("got %+v, want or/jev: 2 calls, 1 error, avg 300ms", rows)
	}
	client, _ := r.ModelUsage(context.Background(), WindowFrom(24*time.Hour))
	if len(client) != 1 || client[0].Requests != 1 {
		t.Errorf("ModelUsage = %+v, want the one client request only", client)
	}
}
