package store

import (
	"context"
	"testing"
	"time"

	"github.com/cnf/arbiter/pkg/types"
)

func TestSpendSince(t *testing.T) {
	r, db := newTestReader(t)
	now := time.Now().UTC() // as Record stamps rows
	cost := func(v float64) types.Usage { return types.Usage{CostUSD: v} }
	insertRow(t, db, Event{Ts: now, Provider: "a", Billing: "metered", Usage: cost(1)})
	insertRow(t, db, Event{Ts: now, Provider: "a", Kind: "classifier", Billing: "metered", Usage: cost(0.5)})
	insertRow(t, db, Event{Ts: now, Provider: "a", Usage: cost(0.25)}) // before #89: no billing, counts as metered
	insertRow(t, db, Event{Ts: now.Add(-2 * time.Hour), Provider: "a", Billing: "metered", Usage: cost(100)})
	insertRow(t, db, Event{Ts: now, Provider: "plan", Billing: BillingSubscription, Usage: cost(9)})

	got, err := r.SpendSince(context.Background(), now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if got["a"] != 1.75 || got["plan"] != 0 {
		t.Errorf("spend = %v, want a: 1.75 and plan: 0", got)
	}
}
