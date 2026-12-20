package store

import (
	"context"
	"testing"
	"time"

	"github.com/cnf/arbiter/pkg/types"
)

// SessionStats covers the whole session: turns/errors count client rows only,
// measures include internal calls, the latency median skips failed turns, and
// the TTFT median is over the turns that measured one.
func TestSessionStats(t *testing.T) {
	w, r := captureFixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	ev := func(trace, kind, model string, status int, lat, ttft int64, in, cr int64, at time.Duration) Event {
		return Event{TraceID: trace, SessionKey: "s", Kind: kind, Format: "anthropic", Provider: "p", Model: model,
			StatusCode: status, LatencyMs: lat, TTFTMs: ttft, Ts: now.Add(at),
			Usage: types.Usage{InputTokens: int(in), OutputTokens: 5, CacheRead: int(cr), CostUSD: 0.01}}
	}
	w.Record(ev("t1", "client", "big", 200, 100, 40, 10, 90, 0))
	w.Record(ev("t1", "classifier", "small", 200, 5, 0, 10, 0, time.Millisecond))
	w.Record(ev("t2", "client", "big", 200, 300, 60, 10, 90, time.Second))
	w.Record(ev("t3", "client", "big", 500, 1, 0, 0, 0, 2*time.Second))
	other := ev("other", "client", "big", 200, 999, 999, 999, 0, 3*time.Second)
	other.SessionKey = "elsewhere"
	w.Record(other)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := r.SessionStats(ctx, "s")
	if err != nil {
		t.Fatalf("SessionStats: %v", err)
	}
	if s.Turns != 3 || s.Errors != 1 || s.Internal != 1 || s.Requests != 4 {
		t.Errorf("turns/errors/internal/requests = %d/%d/%d/%d, want 3/1/1/4", s.Turns, s.Errors, s.Internal, s.Requests)
	}
	if s.MedianLatencyMs != 200 {
		t.Errorf("median latency = %d, want 200 (failed turn excluded)", s.MedianLatencyMs)
	}
	if s.MedianTTFTMs != 50 || s.TTFTSamples != 2 {
		t.Errorf("median ttft = %d over %d, want 50 over 2", s.MedianTTFTMs, s.TTFTSamples)
	}
	if s.CacheReadTokens != 180 || s.InputTokens != 30 {
		t.Errorf("cache read/input = %d/%d, want 180/30", s.CacheReadTokens, s.InputTokens)
	}
	if len(s.Models) != 2 || s.Models[0].Model != "big" || s.Models[0].Requests != 3 {
		t.Errorf("models = %+v, want big(3) first then small", s.Models)
	}
	if s.FirstTs == "" || s.LastTs == "" {
		t.Errorf("first/last ts empty: %q %q", s.FirstTs, s.LastTs)
	}
}
