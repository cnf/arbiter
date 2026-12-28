package store

import (
	"context"
	"testing"
	"time"

	"github.com/cnf/arbiter/pkg/types"
)

// #158: rows are stamped in UTC and ts is compared as text, so a bound given
// in another zone must still select the same rows. Bound as given, a zone east
// of UTC missed the first hours and one west of it counted earlier rows.
func TestSinceQueriesAcceptABoundInAnyZone(t *testing.T) {
	r, db := newTestReader(t)
	ctx := context.Background()
	bound := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	for _, off := range []time.Duration{-30 * time.Minute, 0, 30 * time.Minute, 12 * time.Hour} {
		insertRow(t, db, Event{Provider: "p", Model: "m", Billing: "metered", Ts: bound.Add(off), Usage: types.Usage{CostUSD: 1}})
	}

	for _, zone := range []*time.Location{time.UTC, time.FixedZone("CET", 3600), time.FixedZone("EST", -5*3600)} {
		since := bound.In(zone)
		n, err := r.CountSince(ctx, since)
		if err != nil || n != 3 {
			t.Errorf("%s: CountSince = (%d, %v), want 3", zone, n, err)
		}
		n, err = r.CountSinceByProvider(ctx, "p", since)
		if err != nil || n != 3 {
			t.Errorf("%s: CountSinceByProvider = (%d, %v), want 3", zone, n, err)
		}
		spend, err := r.SpendSince(ctx, since)
		if err != nil || spend["p"] != 3 {
			t.Errorf("%s: SpendSince = (%v, %v), want 3", zone, spend, err)
		}
		sent, err := r.RequestsSince(ctx, since)
		if err != nil || sent["p"]["m"] != 3 {
			t.Errorf("%s: RequestsSince = (%v, %v), want 3", zone, sent, err)
		}
	}
}
