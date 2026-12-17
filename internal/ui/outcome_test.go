package ui

import (
	"testing"

	"github.com/cnf/arbiter/internal/store"
)

// #115: the UI names who ended a failed request and never lets a status number
// imply something that didn't happen.
func TestOutcomeLabel(t *testing.T) {
	cases := []struct {
		name   string
		code   int64
		err    string
		origin string
		want   string
	}{
		{"success", 200, "", "", ""},
		{"client cancel", 499, "context canceled", "client", "Cancelled by client"},
		{"arbiter idle timeout", 504, "no data from upstream within the idle timeout", "arbiter", "Arbiter stopped the stream: no data from upstream"},
		{"upstream failure", 502, "read SSE stream: connection reset by peer", "upstream", "Upstream error"},
		{"legacy context canceled", 502, "context canceled", "", "Cause unknown (recorded before #115)"},
		{"legacy other 502 is left alone", 502, "upstream said 502", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := outcomeLabel(c.code, c.err, c.origin); got != c.want {
				t.Fatalf("outcomeLabel(%d, %q, %q) = %q, want %q", c.code, c.err, c.origin, got, c.want)
			}
		})
	}
}

func TestClientCancelIsNeutral(t *testing.T) {
	if got := statusClass(499); got != "s-cancel" {
		t.Errorf("statusClass(499) = %q, want s-cancel", got)
	}
	if got := turnDot(499, "", true); got != "cancel" {
		t.Errorf("turnDot(499) = %q, want cancel", got)
	}
}

// #117: a streamed row's span says where its own stream started and ended and
// what ended it; a non-streamed row has none.
func TestStreamSpanFor(t *testing.T) {
	base := store.RequestRow{Stream: true, ArrivalTs: "2026-12-16T19:33:00Z", Ts: "2026-12-16T19:33:04Z", LatencyMs: 3854}
	cases := []struct {
		name         string
		mod          func(*store.RequestRow)
		wantEnded    string
		neverStarted bool
	}{
		{"finished", func(r *store.RequestRow) { r.StatusCode = 200; r.StopReason = "tool_use" }, "upstream finished (tool_use)", false},
		{"closed without reason", func(r *store.RequestRow) { r.StatusCode = 200 }, "upstream closed the stream without a stop reason", false},
		{"client cancel", func(r *store.RequestRow) { r.StatusCode = 499; r.ErrorOrigin = "client" }, "Cancelled by client", false},
		{"idle timeout", func(r *store.RequestRow) { r.StatusCode = 504; r.ErrorOrigin = "arbiter" }, "Arbiter stopped the stream: no data from upstream", false},
		{"failed before data", func(r *store.RequestRow) { r.StatusCode = 429 }, "failed before any data (HTTP 429)", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			row := base
			c.mod(&row)
			got := streamSpanFor(row)
			if got == nil {
				t.Fatal("streamSpanFor = nil for a streamed row")
			}
			if got.EndedBy != c.wantEnded || got.NeverStarted != c.neverStarted {
				t.Errorf("EndedBy = %q (never started %v), want %q (%v)", got.EndedBy, got.NeverStarted, c.wantEnded, c.neverStarted)
			}
			if got.Start != base.ArrivalTs || got.End != base.Ts || got.DurationMs != 3854 {
				t.Errorf("span = %s..%s %dms", got.Start, got.End, got.DurationMs)
			}
		})
	}
	if streamSpanFor(store.RequestRow{StatusCode: 200}) != nil {
		t.Error("non-streamed row got a stream span")
	}
}
