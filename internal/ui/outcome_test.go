package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/pkg/types"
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

// statusWord: the origin-aware Arbiter label wins; otherwise the standard
// HTTP name; unknown codes get nothing rather than a guess.
func TestStatusWord(t *testing.T) {
	cases := []struct {
		name   string
		code   int64
		origin string
		want   string
	}{
		{"plain upstream 404", 404, "upstream", "Not Found"},
		{"plain upstream 429", 429, "upstream", "Too Many Requests"},
		{"arbiter budget cap 402 is not Payment Required", 402, "arbiter", "Arbiter refused: budget cap reached"},
		{"unattributed 402 keeps the bare name", 402, "", "Payment Required"},
		{"client 499 has no std name", 499, "client", "Cancelled by client"},
		{"unknown code with no label", 599, "", ""},
		{"legacy 502 keeps its honest label", 502, "", "Cause unknown (recorded before #115)"},
		{"arbiter idle timeout", 504, "arbiter", "Arbiter stopped the stream: no data from upstream"},
		{"success 200", 200, "", "OK"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			errText := ""
			if c.code == 502 && c.origin == "" && c.want == "Cause unknown (recorded before #115)" {
				errText = "context canceled"
			}
			if got := statusWord(c.code, errText, c.origin); got != c.want {
				t.Fatalf("statusWord(%d, %q) = %q, want %q", c.code, c.origin, got, c.want)
			}
		})
	}
}

// The Sessions lane tooltip, the lane detail panel's status data, and the
// Endpoints recent-calls cell all carry the status word.
func TestStatusWordRendered(t *testing.T) {
	now := time.Now().UTC()
	h, _ := newSeededHandler(t, store.Event{
		TraceID: "sw1", SessionKey: "sw1", Kind: "client", Format: types.FormatEmbeddings,
		RequestKind: types.RequestKindEmbedding, Provider: "jina", Model: "jina-embeddings-v3",
		RoutingRationale: "r", StatusCode: 404, Error: "no such model", ErrorOrigin: "upstream",
		Ts: now, LatencyMs: 10,
	})
	body := serve(t, h, "GET", "/admin/ui/sessions?live_only=0", false).Body.String()
	if !strings.Contains(body, `404 Not Found`) {
		t.Errorf("lane tooltip lacks the status word:\n%s", body)
	}
	if !strings.Contains(body, `data-status-word="Not Found"`) {
		t.Errorf("lane node lacks data-status-word")
	}
	api := serve(t, h, "GET", "/admin/ui/endpoints", false).Body.String()
	if !strings.Contains(api, `title="Not Found"`) {
		t.Errorf("endpoints recent-calls status cell lacks its title")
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
