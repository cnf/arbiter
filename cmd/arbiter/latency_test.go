package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/internal/logging"
	"github.com/cnf/arbiter/internal/router"
	"github.com/cnf/arbiter/internal/store"
)

// fastestGroups reports a config's `select: fastest` groups through the
// resolver the Models page builds, with alias members resolved.
func TestFastestGroupsFromConfig(t *testing.T) {
	cfg := &config.Config{
		Providers: map[string]config.ProviderConfig{"a": {}, "b": {}},
		Aliases: map[string]config.AliasConfig{
			"pin":   {Type: "pinned", Provider: "a", Model: "x"},
			"quick": {Type: "group", Select: "fastest", Members: []config.AliasMemberConfig{{Provider: "pin"}, {Provider: "b", Model: "y"}}},
			"rand":  {Type: "group", Members: []config.AliasMemberConfig{{Provider: "b", Model: "y"}}},
		},
	}
	got := fastestGroups(cfg)
	if len(got) != 1 || got[0].Name != "quick" || len(got[0].Members) != 2 {
		t.Fatalf("got %+v, want one group quick with 2 members", got)
	}
	if m := got[0].Members[0]; m.Alias != "pin" || m.Provider != "a" || m.Model != "x" {
		t.Errorf("alias member = %+v, want pin → a/x", m)
	}
}

// A refresh reads all three rankings from the store, reaching back 7 days for
// a pair with too few samples in 24h (#146) and no further.
func TestRefreshLatency(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	w, err := store.NewSQLiteWriter(path, logging.NewStdoutLogger("error"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	rec := func(age time.Duration, ev store.Event) {
		ev.Ts, ev.ArrivalTs, ev.TraceID, ev.Provider, ev.StatusCode = now.Add(-age), now.Add(-age), "t", "p", 200
		w.Record(ev)
	}
	for i := 0; i < 5; i++ {
		rec(3*24*time.Hour, store.Event{Model: "quiet", LatencyMs: 9000, UpstreamMs: 700})
		rec(8*24*time.Hour, store.Event{Model: "old", LatencyMs: 9000, UpstreamMs: 700})
		rec(time.Hour, store.Event{Model: "busy", LatencyMs: 9000, TTFTMs: 300, Stream: true})
		rec(time.Hour, store.Event{Model: "judge", LatencyMs: 200, Kind: "classifier"})
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r, err := store.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	m := router.NewMeasuredLatency()
	refreshLatency(context.Background(), r, m)

	members := []router.AliasMember{{Provider: "p", Model: "quiet"}, {Provider: "p", Model: "old"}, {Provider: "p", Model: "busy"}, {Provider: "p", Model: "judge"}}
	g := router.NewAliasResolver(map[string]router.Alias{"g": {Name: "g", Type: "group", Select: "fastest", Members: members}},
		nil, nil, router.WithMeasuredLatency(nil, m)).FastestGroups()[0]
	if s := g.Members[0].NonStreamed; s.MedianMs != 700 || s.Samples != 5 || !s.Long {
		t.Errorf("quiet = %+v, want 700 ms over 5 from the 7-day window", s)
	}
	if s := g.Members[1].NonStreamed; s.Samples != 0 {
		t.Errorf("old = %+v, want nothing: older than 7 days", s)
	}
	if s := g.Members[2].Client; s.MedianMs != 300 || s.Samples != 5 || s.Long {
		t.Errorf("busy = %+v, want 300 ms over 5 from the last 24h", s)
	}
	if s := g.Members[3].Classifier; s.MedianMs != 200 || s.Samples != 5 {
		t.Errorf("judge = %+v, want 200 ms over 5", s)
	}
}
