package store

import (
	"context"
	"testing"
	"time"

	"github.com/cnf/arbiter/pkg/types"
)

// A failed attempt counts against its model in the ranking that matches how
// the request was sent, although another provider answered (#145). It adds no
// row to requests, so no count or cost there moves.
func TestFailedAttemptsCountInTheRanking(t *testing.T) {
	r, db := newTestReader(t)
	ctx, now := context.Background(), time.Now().UTC()
	write := func(ts time.Time, stream bool, failed ...types.FailedAttempt) {
		t.Helper()
		if err := writeEvent(ctx, db, Event{TraceID: "t", Ts: ts, ArrivalTs: ts, Format: "openai", Provider: "or", Model: "free",
			RoutingRationale: "r", StatusCode: 200, UpstreamMs: 100, Stream: stream, FailedAttempts: failed}); err != nil {
			t.Fatal(err)
		}
	}
	kilo := types.FailedAttempt{Provider: "kilo", Model: "auto", StatusCode: 503, LatencyMs: 40, Error: "down"}
	long := types.FailedAttempt{Provider: "small", Model: "m", StatusCode: 400, TooLong: true}
	write(now, false, kilo, long)
	write(now, false, kilo)
	write(now, true, kilo)
	write(now.Add(-48*time.Hour), false, kilo)

	failures := func(rows []LatencyMedian, err error) map[string]int64 {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]int64{}
		for _, m := range rows {
			if m.Failures > 0 {
				out[m.Provider] = m.Failures
			}
		}
		return out
	}
	w := WindowFrom(24 * time.Hour)
	if got := failures(r.WholeReplyMedians(ctx, w)); len(got) != 1 || got["kilo"] != 2 {
		t.Errorf("non-streamed failures = %v, want kilo 2 (not the streamed one, the old one, or the one that was too long)", got)
	}
	if got := failures(r.TTFTMedians(ctx, w)); len(got) != 1 || got["kilo"] != 1 {
		t.Errorf("streamed failures = %v, want kilo 1", got)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM requests`).Scan(&n); err != nil || n != 4 {
		t.Errorf("requests has %d rows (%v), want 4", n, err)
	}
}

// Arbiter's own refusals say nothing about the model; its idle watchdog does.
func TestOwnRefusalsAreNoModelFailure(t *testing.T) {
	r, db := newTestReader(t)
	now := time.Now().UTC()
	add := func(status int, origin string) {
		insertRow(t, db, Event{Ts: now, Provider: "p", Model: "m", StatusCode: status, ErrorOrigin: origin, Stream: true})
	}
	add(429, "arbiter") // cooldown or cap
	add(400, "arbiter") // too long for every candidate
	add(504, "arbiter") // stopped answering
	add(502, "upstream")
	add(429, "")
	got, err := r.TTFTMedians(context.Background(), WindowFrom(24*time.Hour))
	if err != nil || len(got) != 1 || got[0].Failures != 3 {
		t.Errorf("got %+v (%v), want 3 failures", got, err)
	}
}

func TestFailedAttemptsRead(t *testing.T) {
	r, db := newTestReader(t)
	ctx, now := context.Background(), time.Now().UTC()
	want := []types.FailedAttempt{
		{Provider: "z", Model: "first", StatusCode: 503, LatencyMs: 1200, Error: "down"},
		{Provider: "a", Model: "second", StatusCode: 400, TooLong: true},
	}
	for _, failed := range [][]types.FailedAttempt{want, nil, want[:1]} {
		if err := writeEvent(ctx, db, Event{TraceID: "t", Ts: now, ArrivalTs: now, Format: "openai", Provider: "p", Model: "m",
			RoutingRationale: "r", StatusCode: 200, FailedAttempts: failed}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := r.FailedAttempts(ctx, []int64{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || len(got[1]) != 2 || got[1][0] != want[0] || got[1][1] != want[1] {
		t.Errorf("got %+v, want request 1 only, with both in the order tried", got)
	}
	if got, err := r.FailedAttempts(ctx, nil); err != nil || len(got) != 0 {
		t.Errorf("no ids: %v, %v", got, err)
	}
}
