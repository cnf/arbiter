package ui

import "testing"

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
