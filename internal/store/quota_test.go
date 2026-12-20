package store

import (
	"context"
	"testing"
	"time"
)

// Quota samples (#133): a sample is stored only when the upstream's
// observed_at moved, so polling an idle credential does not fill the table with
// duplicates; the history reads back oldest-first in the order a sparkline
// draws.

func quotaSample(observed time.Time, util float64) QuotaSample {
	return QuotaSample{
		Provider: "claude", Credential: "claude-main.json", Upstream: "claude",
		Window: "5h", Utilization: util, Status: "allowed",
		ResetAt:    observed.Add(3 * time.Hour),
		ObservedAt: observed, PolledAt: observed.Add(time.Minute),
	}
}

func TestSaveQuotaSamplesDedupesOnObservedAt(t *testing.T) {
	r, db := newTestReader(t)
	ctx := context.Background()
	w := &SQLiteWriter{db: db}

	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	first, err := w.SaveQuotaSamples(ctx, []QuotaSample{quotaSample(t0, 0.40)})
	if err != nil || first != 1 {
		t.Fatalf("first save = (%d, %v), want 1 row", first, err)
	}
	// The same poll seen again (ObservedAt unchanged) is a no-op: an idle
	// credential re-reports identical values every 60s.
	again, err := w.SaveQuotaSamples(ctx, []QuotaSample{quotaSample(t0, 0.40)})
	if err != nil || again != 0 {
		t.Fatalf("repeated save = (%d, %v), want 0 rows", again, err)
	}
	// A real request moved the figure: one new row.
	moved, err := w.SaveQuotaSamples(ctx, []QuotaSample{quotaSample(t0.Add(10*time.Minute), 0.55)})
	if err != nil || moved != 1 {
		t.Fatalf("moved save = (%d, %v), want 1 row", moved, err)
	}

	got, err := r.QuotaSampleHistory(ctx, t0.Add(-time.Hour))
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("history = %d rows, want 2: %+v", len(got), got)
	}
	if got[0].Utilization != 0.40 || got[1].Utilization != 0.55 {
		t.Errorf("history order/utilization = %v then %v, want 0.40 then 0.55 (oldest first)", got[0].Utilization, got[1].Utilization)
	}
	if !got[0].ObservedAt.Equal(t0) {
		t.Errorf("ObservedAt = %v, want %v", got[0].ObservedAt, t0)
	}
	if !got[0].ResetAt.Equal(t0.Add(3 * time.Hour)) {
		t.Errorf("ResetAt = %v, want %v", got[0].ResetAt, t0.Add(3*time.Hour))
	}
	if got[0].Status != "allowed" || got[0].Credential != "claude-main.json" || got[0].Window != "5h" {
		t.Errorf("round trip lost fields: %+v", got[0])
	}
}

// The dedupe key is per provider/credential/window: two credentials behind one
// provider, or two windows on one credential, keep their own history.
func TestSaveQuotaSamplesSeparatesCredentialsAndWindows(t *testing.T) {
	r, db := newTestReader(t)
	ctx := context.Background()
	w := &SQLiteWriter{db: db}

	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	other := quotaSample(t0, 0.10)
	other.Credential = "claude-backup.json"
	week := quotaSample(t0, 0.20)
	week.Window = "7d"
	n, err := w.SaveQuotaSamples(ctx, []QuotaSample{quotaSample(t0, 0.40), other, week})
	if err != nil || n != 3 {
		t.Fatalf("save = (%d, %v), want 3 rows", n, err)
	}

	got, err := r.QuotaSampleHistory(ctx, t0.Add(-time.Hour))
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("history = %d rows, want 3: %+v", len(got), got)
	}
}

// The history is bounded by observed_at: a sample older than the window is not
// returned, so the sparkline asks only for the span it draws.
func TestQuotaSampleHistoryRespectsSince(t *testing.T) {
	r, db := newTestReader(t)
	ctx := context.Background()
	w := &SQLiteWriter{db: db}

	old := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	recent := old.Add(7 * 24 * time.Hour)
	if _, err := w.SaveQuotaSamples(ctx, []QuotaSample{quotaSample(old, 0.2), quotaSample(recent, 0.6)}); err != nil {
		t.Fatalf("save: %v", err)
	}
	got, err := r.QuotaSampleHistory(ctx, recent.Add(-time.Hour))
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(got) != 1 || got[0].Utilization != 0.6 {
		t.Errorf("history = %+v, want only the recent sample", got)
	}
}

// A closed writer refuses rather than panicking — same contract SavePin has.
func TestSaveQuotaSamplesOnClosedWriter(t *testing.T) {
	_, db := newTestReader(t)
	w := &SQLiteWriter{db: db, closed: true}
	if _, err := w.SaveQuotaSamples(context.Background(), []QuotaSample{quotaSample(time.Now(), 0.1)}); err == nil {
		t.Error("want an error from a closed writer")
	}
}
