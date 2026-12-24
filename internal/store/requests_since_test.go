package store

import (
	"context"
	"testing"
	"time"
)

func TestRequestsSince(t *testing.T) {
	r, db := newTestReader(t)
	now := time.Now()
	add := func(ev Event) {
		if ev.Ts.IsZero() {
			ev.Ts = now
		}
		ev.Provider, ev.Model = "p", "m"
		insertRow(t, db, ev)
	}
	add(Event{StatusCode: 200})
	add(Event{StatusCode: 502, Kind: "classifier"})
	add(Event{StatusCode: 500, ReplyHeaders: map[string]string{"X-Request-Id": "1"}}) // the upstream answered
	add(Event{StatusCode: 429, ErrorOrigin: "arbiter"})                               // refused, never sent
	add(Event{StatusCode: 429})                                                       // skipped in a cooldown, never sent
	add(Event{StatusCode: 200, Ts: now.Add(-2 * time.Hour)})

	// A UTC bound must select the same rows as a local one: ts is text.
	got, err := r.RequestsSince(context.Background(), now.Add(-time.Hour).UTC())
	if err != nil {
		t.Fatal(err)
	}
	if got["p"]["m"] != 3 {
		t.Errorf("requests = %v, want 3", got)
	}
}
