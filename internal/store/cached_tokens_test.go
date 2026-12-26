package store

import (
	"context"
	"testing"
	"time"
)

// OpenAI-style upstreams report cached tokens inside the input, Anthropic apart
// from it (#149). Every query must count each token once, also when one group
// holds rows of both kinds, which only works if the rule is applied per row.
func TestCachedTokensCountedOnce(t *testing.T) {
	base := time.Date(2026, 9, 20, 10, 0, 0, 0, time.UTC)
	row := func(input int64) Event {
		ev := flowEvent(base, "a", "p", "m", input, 10, 600, 100, 1)
		ev.SessionKey = "s"
		return ev
	}
	inside, apart := row(1000), row(300)
	ctx := context.Background()
	w := Window{Since: base.Add(-time.Hour)}

	for _, tc := range []struct {
		name   string
		events []Event
	}{
		{"inside", []Event{inside}},
		{"apart", []Event{apart}},
		{"mixed", []Event{inside, apart}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := openSeeded(t, tc.events...)
			got := map[string]Measures{}

			sum, err := r.SummarizeWindow(ctx, w)
			if err != nil {
				t.Fatal(err)
			}
			got["SummarizeWindow"] = sum.Measures

			edges, err := r.RoutingFlow(ctx, w, 10)
			if err != nil || len(edges) != 1 {
				t.Fatalf("RoutingFlow: %d edges, %v", len(edges), err)
			}
			got["RoutingFlow"] = edges[0].Measures

			usage, err := r.ModelUsage(ctx, w)
			if err != nil || len(usage) != 1 {
				t.Fatalf("ModelUsage: %d rows, %v", len(usage), err)
			}
			got["ModelUsage"] = usage[0].Measures()

			stats, err := r.SessionStats(ctx, "s")
			if err != nil {
				t.Fatal(err)
			}
			got["SessionStats"] = stats.Measures

			n := int64(len(tc.events))
			for name, m := range got {
				if m.InputTokens != 300*n || m.CacheReadTokens != 600*n || m.CacheWriteTokens != 100*n || m.Tokens != 1010*n {
					t.Errorf("%s: input/read/write/all = %d/%d/%d/%d, want %d/%d/%d/%d", name,
						m.InputTokens, m.CacheReadTokens, m.CacheWriteTokens, m.Tokens, 300*n, 600*n, 100*n, 1010*n)
				}
				if hit := m.CacheHitRate(); hit < 0.6666 || hit > 0.6667 {
					t.Errorf("%s: cache hit = %.4f, want 0.6667", name, hit)
				}
			}
		})
	}
}
