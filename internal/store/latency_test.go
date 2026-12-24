package store

import (
	"context"
	"testing"
	"time"
)

// TTFTMedians must take the median over measured client rows only, per
// provider/model, inside the window, and leave out pairs with no measurement.
func TestTTFTMedians(t *testing.T) {
	r, db := newTestReader(t)
	now := time.Now().UTC()

	for _, v := range []int64{100, 300, 200, 5000} {
		insertRow(t, db, Event{Ts: now, Provider: "or", Model: "fast", TTFTMs: v})
	}
	insertRow(t, db, Event{Ts: now, Provider: "or", Model: "fast"})                                 // not measured
	insertRow(t, db, Event{Ts: now, Provider: "or", Model: "fast", Kind: "classifier", TTFTMs: 1})  // classifier
	insertRow(t, db, Event{Ts: now.Add(-48 * time.Hour), Provider: "or", Model: "fast", TTFTMs: 1}) // outside window
	insertRow(t, db, Event{Ts: now, Provider: "claude", Model: "sonnet", TTFTMs: 700})
	insertRow(t, db, Event{Ts: now, Provider: "claude", Model: "haiku"}) // never measured

	got, err := r.TTFTMedians(context.Background(), WindowFrom(24*time.Hour))
	if err != nil {
		t.Fatalf("TTFTMedians: %v", err)
	}
	byModel := map[string]LatencyMedian{}
	for _, m := range got {
		byModel[m.Provider+"/"+m.Model] = m
	}
	if len(byModel) != 2 {
		t.Fatalf("got %d pairs, want 2 (unmeasured pair absent): %+v", len(byModel), got)
	}
	if f := byModel["or/fast"]; f.MedianMs != 250 || f.Samples != 4 {
		t.Errorf("or/fast = %d ms over %d, want 250 over 4", f.MedianMs, f.Samples)
	}
	if s := byModel["claude/sonnet"]; s.MedianMs != 700 || s.Samples != 1 {
		t.Errorf("claude/sonnet = %d ms over %d, want 700 over 1", s.MedianMs, s.Samples)
	}
}

// Classifier medians use total latency of successful classifier calls only.
func TestClassifierLatencyMedians(t *testing.T) {
	r, db := newTestReader(t)
	now := time.Now().UTC()

	for _, v := range []int64{300, 100, 200} {
		insertRow(t, db, Event{Ts: now, Provider: "or", Model: "small", Kind: "classifier", LatencyMs: v})
	}
	insertRow(t, db, Event{Ts: now, Provider: "or", Model: "small", Kind: "classifier", LatencyMs: 5, StatusCode: 503}) // failed
	insertRow(t, db, Event{Ts: now, Provider: "or", Model: "small", LatencyMs: 9999, TTFTMs: 50})                       // client
	insertRow(t, db, Event{Ts: now.Add(-48 * time.Hour), Provider: "or", Model: "small", Kind: "classifier", LatencyMs: 1})

	got, err := r.ClassifierLatencyMedians(context.Background(), WindowFrom(24*time.Hour))
	if err != nil {
		t.Fatalf("ClassifierLatencyMedians: %v", err)
	}
	if len(got) != 1 || got[0].MedianMs != 200 || got[0].Samples != 3 {
		t.Fatalf("got %+v, want or/small 200 ms over 3", got)
	}
}
