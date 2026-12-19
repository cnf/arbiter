package store

import (
	"context"
	"testing"
	"time"

	"github.com/cnf/arbiter/pkg/types"
)

// EndpointUsage must group one-shot traffic by endpoint/provider/model,
// leave chat and classifier rows and out-of-window rows out, count errors and
// fallbacks, and take latency percentiles over successful calls only.
func TestEndpointUsageGroupsOneShotTraffic(t *testing.T) {
	r, db := newTestReader(t)
	now := time.Now().UTC()
	emb := func(ev Event) Event {
		ev.Ts, ev.Format, ev.RequestKind = now, types.FormatEmbeddings, types.RequestKindEmbedding
		if ev.Provider == "" {
			ev.Provider = "jina"
		}
		ev.Model = "jina-embeddings-v3"
		return ev
	}
	for _, ms := range []int64{100, 200, 300, 400} {
		insertRow(t, db, emb(Event{LatencyMs: ms, ItemCount: 5, Usage: types.Usage{InputTokens: 10, CostUSD: 0.01}}))
	}
	// Recorded before item_count existed: it has a cost but no item count, so
	// it must stay out of the per-1k-items price. Latency 250 keeps the p50.
	insertRow(t, db, emb(Event{LatencyMs: 250, Usage: types.Usage{CostUSD: 1.0}}))
	// A failure: counted as an error, kept out of the percentiles.
	insertRow(t, db, emb(Event{LatencyMs: 9000, StatusCode: 502}))
	// Served by the second provider after the first failed.
	insertRow(t, db, emb(Event{Provider: "openrouter", LatencyMs: 50, RouteSource: "fallback"}))
	insertRow(t, db, Event{Ts: now, Format: types.FormatRerank, RequestKind: types.RequestKindRerank,
		Provider: "jina", Model: "jina-reranker-v3", LatencyMs: 80})
	// Not one-shot traffic, or not in the window.
	insertRow(t, db, Event{Ts: now, Provider: "jina", Model: "chat", LatencyMs: 5})
	insertRow(t, db, Event{Ts: now, Provider: "jina", Model: "chat", Kind: "classifier", RequestKind: types.RequestKindEmbedding})
	insertRow(t, db, emb(Event{LatencyMs: 1}))
	if _, err := db.Exec(`UPDATE requests SET ts = ?, arrival_ts = ? WHERE id = (SELECT MAX(id) FROM requests)`, now.Add(-48*time.Hour), now.Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}

	rows, err := r.EndpointUsage(context.Background(), WindowFrom(24*time.Hour))
	if err != nil {
		t.Fatalf("EndpointUsage: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("got %d groups, want 3: %+v", len(rows), rows)
	}
	// Ordered by endpoint kind, busiest first within it.
	jina, fb, rr := rows[0], rows[1], rows[2]
	if jina.Provider != "jina" || jina.RequestKind != "embedding" || fb.Provider != "openrouter" || rr.RequestKind != "rerank" {
		t.Fatalf("order wrong: %+v", rows)
	}
	if jina.Requests != 6 || jina.Errors != 1 || jina.InputTokens != 40 || jina.Fallbacks != 0 {
		t.Errorf("jina calls/errors/tokens/fallbacks = %d/%d/%d/%d, want 6/1/40/0", jina.Requests, jina.Errors, jina.InputTokens, jina.Fallbacks)
	}
	if jina.P50LatencyMs != 250 || jina.P95LatencyMs != 400 {
		t.Errorf("jina p50/p95 = %d/%d, want 250/400 (the failed 9s call excluded)", jina.P50LatencyMs, jina.P95LatencyMs)
	}
	// Items: 4 rows x 5. The old row and the failed one recorded no count, so
	// per-1k divides only the counted rows' cost (4 x 0.01) by their 20 items.
	if jina.Items != 20 {
		t.Errorf("jina items = %d, want 20", jina.Items)
	}
	if v, ok := jina.CostPer1kItems(); !ok || v < 1.999 || v > 2.001 {
		t.Errorf("CostPer1kItems = %v, %v; want 2.0 (0.04 / 20 items * 1000)", v, ok)
	}
	if _, ok := rr.CostPer1kItems(); ok {
		t.Error("CostPer1kItems on a group with no counted rows must say unknown")
	}
	if fb.Fallbacks != 1 {
		t.Errorf("fallback count = %d, want 1", fb.Fallbacks)
	}
	if jina.LastSeen == "" {
		t.Error("LastSeen empty")
	}

	n, err := r.OneShotCallCount(context.Background(), WindowFrom(24*time.Hour))
	if err != nil || n != 8 {
		t.Errorf("OneShotCallCount = %d, %v; want 8", n, err)
	}

	recent, err := r.RecentOneShotRequests(context.Background(), WindowFrom(24*time.Hour), 3)
	if err != nil {
		t.Fatalf("RecentOneShotRequests: %v", err)
	}
	if len(recent) != 3 || recent[0].RequestKind != "rerank" {
		t.Errorf("recent = %+v, want 3 rows, newest (the rerank call) first", recent)
	}
	// item_count reads back through the shared projection.
	all, err := r.RecentOneShotRequests(context.Background(), WindowFrom(24*time.Hour), 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := all[len(all)-1]; got.ItemCount != 5 {
		t.Errorf("oldest row ItemCount = %d, want 5", got.ItemCount)
	}
}

// FormatUsage gives one line per ingress format, client traffic only, with
// percentiles over successful calls.
func TestFormatUsageOneLinePerFormat(t *testing.T) {
	r, db := newTestReader(t)
	now := time.Now().UTC()
	insertRow(t, db, Event{Ts: now, Format: "anthropic", LatencyMs: 1000, Usage: types.Usage{InputTokens: 10, OutputTokens: 20}})
	insertRow(t, db, Event{Ts: now, Format: "anthropic", LatencyMs: 3000, RouteSource: "fallback"})
	insertRow(t, db, Event{Ts: now, Format: "anthropic", LatencyMs: 50000, StatusCode: 500})
	insertRow(t, db, Event{Ts: now, Format: "anthropic", Kind: "classifier", LatencyMs: 1})
	insertRow(t, db, Event{Ts: now, Format: types.FormatEmbeddings, RequestKind: types.RequestKindEmbedding, LatencyMs: 80})

	rows, err := r.FormatUsage(context.Background(), WindowFrom(24*time.Hour))
	if err != nil {
		t.Fatalf("FormatUsage: %v", err)
	}
	if len(rows) != 2 || rows[0].Format != "anthropic" || rows[1].Format != "embeddings" {
		t.Fatalf("rows = %+v, want anthropic then embeddings", rows)
	}
	a := rows[0]
	if a.Requests != 3 || a.Errors != 1 || a.Fallbacks != 1 || a.InputTokens != 10 || a.OutputTokens != 20 {
		t.Errorf("anthropic = %+v, want 3 calls (classifier excluded), 1 error, 1 fallback, 10/20 tokens", a)
	}
	if a.P50LatencyMs != 2000 || a.P95LatencyMs != 3000 {
		t.Errorf("anthropic p50/p95 = %d/%d, want 2000/3000 (the failed call excluded)", a.P50LatencyMs, a.P95LatencyMs)
	}
}

func TestEndpointUsageEmptyIsEmptyNotNil(t *testing.T) {
	r, _ := newTestReader(t)
	rows, err := r.EndpointUsage(context.Background(), WindowFrom(time.Hour))
	if err != nil || rows == nil || len(rows) != 0 {
		t.Fatalf("got %v, %v; want [] and no error", rows, err)
	}
}

func TestNearestRank(t *testing.T) {
	for _, c := range []struct {
		in   []int64
		p    int
		want int64
	}{
		{nil, 95, 0},
		{[]int64{7}, 95, 7},
		{[]int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, 95, 10},
		{[]int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, 50, 5},
	} {
		if got := nearestRank(c.in, c.p); got != c.want {
			t.Errorf("nearestRank(%v, %d) = %d, want %d", c.in, c.p, got, c.want)
		}
	}
}
