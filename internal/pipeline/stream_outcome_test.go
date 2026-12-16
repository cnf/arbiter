package pipeline

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/cnf/arbiter/internal/upstream"
)

// #115: a stream that ends early is sorted by who ended it. Only a failure
// upstream actually caused may be recorded as a 502.
func TestStreamOutcome(t *testing.T) {
	live := context.Background()
	gone, cancel := context.WithCancel(context.Background())
	cancel()

	cases := []struct {
		name       string
		ctx        context.Context
		err        error
		wantStatus int
		wantOrigin string
	}{
		{"clean finish", live, nil, 200, ""},
		{"client hung up", gone, context.Canceled, 499, "client"},
		{"client hung up while watchdog also fired", gone, upstream.ErrStreamIdle, 499, "client"},
		{"arbiter idle watchdog", live, upstream.ErrStreamIdle, 504, "arbiter"},
		{"arbiter idle watchdog, wrapped", live, fmt.Errorf("read: %w", upstream.ErrStreamIdle), 504, "arbiter"},
		{"upstream connection reset", live, errors.New("read SSE stream: connection reset by peer"), 502, "upstream"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			status, origin := streamOutcome(c.ctx, c.err)
			if status != c.wantStatus || origin != c.wantOrigin {
				t.Fatalf("got (%d, %q), want (%d, %q)", status, origin, c.wantStatus, c.wantOrigin)
			}
		})
	}
}
