package router

import (
	"context"
	"testing"

	"github.com/cnf/arbiter/pkg/types"
)

var fastMembers = []AliasMember{
	{Provider: "a", Model: "x"},
	{Provider: "b", Model: "y"},
	{Provider: "c", Model: "z"},
}

func measured(samples map[[2]string]LatencySample) CostLatencyLookup {
	m := NewMeasuredLatency()
	m.SetTTFT(samples)
	return WithMeasuredLatency(nil, m)
}

// With every member measured, the lowest median wins — and no catalog row is
// needed for that.
func TestFastestPicksLowestMedian(t *testing.T) {
	lookup := measured(map[[2]string]LatencySample{
		{"a", "x"}: {MedianMs: 900, Samples: 10},
		{"b", "y"}: {MedianMs: 200, Samples: 10},
		{"c", "z"}: {MedianMs: 500, Samples: 10},
	})
	if got := selectMember(fastMembers, "fastest", lookup); got.Provider != "b" {
		t.Errorf("fastest picked %q, want b (lowest median)", got.Provider)
	}
}

// A member with too few samples ranks ahead of measured ones, first-listed
// first, so real traffic measures it.
func TestFastestUnmeasuredGoesFirst(t *testing.T) {
	lookup := measured(map[[2]string]LatencySample{
		{"a", "x"}: {MedianMs: 100, Samples: 10},
		{"b", "y"}: {MedianMs: 50, Samples: MinLatencySamples - 1},
		// c has no samples at all
	})
	if got := selectMember(fastMembers, "fastest", lookup); got.Provider != "b" {
		t.Errorf("fastest picked %q, want b (first under-sampled member)", got.Provider)
	}
}

func TestFastestTieGoesToFirstListed(t *testing.T) {
	lookup := measured(map[[2]string]LatencySample{
		{"a", "x"}: {MedianMs: 300, Samples: 10},
		{"b", "y"}: {MedianMs: 300, Samples: 10},
		{"c", "z"}: {MedianMs: 300, Samples: 10},
	})
	if got := selectMember(fastMembers, "fastest", lookup); got.Provider != "a" {
		t.Errorf("fastest picked %q, want a (tie → first listed)", got.Provider)
	}
}

// No measurements wired (plain catalog, or none) → first listed.
func TestFastestWithoutMeasurementsIsFirstListed(t *testing.T) {
	if got := selectMember(fastMembers, "fastest", nil); got.Provider != "a" {
		t.Errorf("nil lookup picked %q, want a", got.Provider)
	}
	if got := selectMember(fastMembers, "fastest", testCatalog()); got.Provider != "a" {
		t.Errorf("catalog-only lookup picked %q, want a", got.Provider)
	}
	if got := selectMember(fastMembers, "fastest", WithMeasuredLatency(nil, NewMeasuredLatency())); got.Provider != "a" {
		t.Errorf("empty table picked %q, want a", got.Provider)
	}
}

// The wrapper must keep answering catalog lookups for the cost strategies.
func TestWithMeasuredLatencyKeepsCatalog(t *testing.T) {
	lookup := WithMeasuredLatency(testCatalog(), NewMeasuredLatency())
	if got := selectMember(costMembers, "cheapest_input", lookup); got.Provider != "cheap" {
		t.Errorf("cheapest_input through wrapper picked %q, want cheap", got.Provider)
	}
}

// A classifier's own call ranks a `fastest` group on classifier measurements;
// a client naming the same group ranks on client ones.
func TestFastestClassifierUsesItsOwnTable(t *testing.T) {
	m := NewMeasuredLatency()
	m.SetTTFT(map[[2]string]LatencySample{
		{"a", "x"}: {MedianMs: 100, Samples: 10},
		{"b", "y"}: {MedianMs: 900, Samples: 10},
	})
	m.SetWholeReply(map[[2]string]LatencySample{
		{"a", "x"}: {MedianMs: 900, Samples: 10},
		{"b", "y"}: {MedianMs: 100, Samples: 10},
	})
	aliases := map[string]Alias{
		"g": {Name: "g", Type: "group", Select: "fastest", Members: []AliasMember{{Provider: "a", Model: "x"}, {Provider: "b", Model: "y"}}},
	}
	providers := map[string]types.ProviderConfig{"a": {Name: "a"}, "b": {Name: "b"}}
	r := NewAliasResolver(aliases, providers, nil, WithMeasuredLatency(nil, m))

	if p, _, _, err := r.Resolve("g", true); err != nil || p != "a" {
		t.Errorf("client pick = %q (%v), want a", p, err)
	}
	if p, _, _, err := r.Resolve("g", false); err != nil || p != "b" {
		t.Errorf("classifier pick = %q (%v), want b", p, err)
	}
}

// A member naming another alias is measured as what that alias resolves to;
// otherwise it would always look unmeasured and always win.
func TestFastestAliasMemberIsMeasuredThroughItsTarget(t *testing.T) {
	m := NewMeasuredLatency()
	m.SetTTFT(map[[2]string]LatencySample{
		{"a", "x"}: {MedianMs: 900, Samples: 10},
		{"b", "y"}: {MedianMs: 100, Samples: 10},
	})
	aliases := map[string]Alias{
		"slow": {Name: "slow", Type: "pinned", Provider: "a", Model: "x"},
		"g": {Name: "g", Type: "group", Select: "fastest", Members: []AliasMember{
			{Provider: "slow"}, {Provider: "b", Model: "y"},
		}},
	}
	providers := map[string]types.ProviderConfig{"a": {Name: "a"}, "b": {Name: "b"}}
	r := NewAliasResolver(aliases, providers, nil, WithMeasuredLatency(nil, m))
	if p, _, _, err := r.Resolve("g", true); err != nil || p != "b" {
		t.Errorf("pick = %q (%v), want b (the alias member resolves to the slower a/x)", p, err)
	}
}

// FastestGroups reports each fastest group's members (alias members resolved),
// their raw samples, and the picks a client and a classifier would get.
func TestFastestGroupsReport(t *testing.T) {
	m := NewMeasuredLatency()
	m.SetTTFT(map[[2]string]LatencySample{
		{"a", "x"}: {MedianMs: 900, Samples: 10},
		{"b", "y"}: {MedianMs: 100, Samples: 10},
	})
	m.SetWholeReply(map[[2]string]LatencySample{
		{"b", "y"}: {MedianMs: 50, Samples: 2},
	})
	aliases := map[string]Alias{
		"slow":  {Name: "slow", Type: "pinned", Provider: "a", Model: "x"},
		"g":     {Name: "g", Type: "group", Select: "fastest", Members: []AliasMember{{Provider: "slow"}, {Provider: "b", Model: "y"}}},
		"other": {Name: "other", Type: "group", Select: "random", Members: []AliasMember{{Provider: "a", Model: "x"}}},
	}
	providers := map[string]types.ProviderConfig{"a": {Name: "a"}, "b": {Name: "b"}}
	got := NewAliasResolver(aliases, providers, nil, WithMeasuredLatency(nil, m)).FastestGroups()
	if len(got) != 1 || got[0].Name != "g" {
		t.Fatalf("got %+v, want only group g", got)
	}
	g := got[0]
	if g.Members[0].Alias != "slow" || g.Members[0].Provider != "a" || g.Members[0].Model != "x" {
		t.Errorf("alias member = %+v, want slow → a/x", g.Members[0])
	}
	if g.Members[1].WholeReply.Samples != 2 {
		t.Errorf("classifier samples = %d, want 2 (raw, below the minimum)", g.Members[1].WholeReply.Samples)
	}
	if g.TTFTPick != 1 {
		t.Errorf("client pick = %d, want 1 (b/y is faster)", g.TTFTPick)
	}
	if g.WholeReplyPick != 0 {
		t.Errorf("classifier pick = %d, want 0 (nothing measured: first listed)", g.WholeReplyPick)
	}
}

// A member that only ever failed (#138) ranks after the measured members
// instead of being tried first forever; below the failure minimum it is still
// unmeasured and tried first.
func TestFastestFailingMemberRanksLast(t *testing.T) {
	lookup := measured(map[[2]string]LatencySample{
		{"a", "x"}: {Failures: MinLatencyFailures},
		{"b", "y"}: {MedianMs: 900, Samples: 10},
		{"c", "z"}: {MedianMs: 300, Samples: 10},
	})
	if got := selectMember(fastMembers, "fastest", lookup); got.Provider != "c" {
		t.Errorf("picked %q, want c (a is failing, c is the fastest measured)", got.Provider)
	}
	lookup = measured(map[[2]string]LatencySample{
		{"a", "x"}: {Failures: MinLatencyFailures - 1},
		{"b", "y"}: {MedianMs: 900, Samples: 10},
		{"c", "z"}: {MedianMs: 300, Samples: 10},
	})
	if got := selectMember(fastMembers, "fastest", lookup); got.Provider != "a" {
		t.Errorf("picked %q, want a (too few failures: still unmeasured, tried first)", got.Provider)
	}
}

// One success makes a member not failing: it is measuring again.
func TestFastestOneSuccessIsNotFailing(t *testing.T) {
	if s := (LatencySample{Samples: 1, Failures: 50}); s.State() != Unmeasured {
		t.Errorf("state = %v, want Unmeasured (it has answered once)", s.State())
	}
}

// When every member is failing, the first listed is picked: something has to be.
func TestFastestAllFailingPicksFirst(t *testing.T) {
	lookup := measured(map[[2]string]LatencySample{
		{"a", "x"}: {Failures: 9}, {"b", "y"}: {Failures: 9}, {"c", "z"}: {Failures: 9},
	})
	if got := selectMember(fastMembers, "fastest", lookup); got.Provider != "a" {
		t.Errorf("picked %q, want a", got.Provider)
	}
}

// A failing member is ranked after a measured one but before nothing: with an
// unmeasured sibling listed later, the unmeasured one is tried first.
func TestFastestUnmeasuredBeatsFailing(t *testing.T) {
	lookup := measured(map[[2]string]LatencySample{
		{"a", "x"}: {Failures: 9},
		{"b", "y"}: {MedianMs: 100, Samples: 10},
	})
	if got := selectMember(fastMembers, "fastest", lookup); got.Provider != "c" {
		t.Errorf("picked %q, want c (unmeasured, so tried first)", got.Provider)
	}
}

// Streamed and non-streamed requests rank a group apart (#146), through a
// client naming it and through a routing rule alike.
func TestFastestNonStreamedUsesItsOwnTable(t *testing.T) {
	m := NewMeasuredLatency()
	m.SetTTFT(map[[2]string]LatencySample{
		{"a", "x"}: {MedianMs: 100, Samples: 10},
		{"b", "y"}: {MedianMs: 900, Samples: 10},
	})
	m.SetWholeReply(map[[2]string]LatencySample{
		{"a", "x"}: {MedianMs: 5000, Samples: 10},
		{"b", "y"}: {MedianMs: 2000, Samples: 10},
	})
	aliases := map[string]Alias{
		"g": {Name: "g", Type: "group", Select: "fastest", Members: []AliasMember{{Provider: "a", Model: "x"}, {Provider: "b", Model: "y"}}},
	}
	providers := map[string]types.ProviderConfig{"a": {Name: "a"}, "b": {Name: "b"}}
	r := NewAliasResolver(aliases, providers, nil, WithMeasuredLatency(nil, m))
	pr := NewPolicyRouter("p", []PolicyRule{{Target: "g"}}, providers, r, nil, nil)
	for stream, want := range map[bool]string{true: "a", false: "b"} {
		if p, _, _, err := r.Resolve("g", stream); err != nil || p != want {
			t.Errorf("stream=%v: alias pick = %q (%v), want %s", stream, p, err, want)
		}
		route, err := pr.Route(context.Background(), &types.NormalizedRequest{Stream: stream}, types.Signals{})
		if err != nil || route.Provider != want {
			t.Errorf("stream=%v: rule pick = %q (%v), want %s", stream, route.Provider, err, want)
		}
	}
	g := r.FastestGroups()[0]
	if g.TTFTPick != 0 || g.WholeReplyPick != 1 || g.Members[1].WholeReply.MedianMs != 2000 {
		t.Errorf("report = %+v, want streamed pick 0, non-streamed pick 1", g)
	}
}

// A member with too few samples in 24h ranks on its last 7 days (#146);
// failing is still judged on the 24h alone.
func TestWithLongWindow(t *testing.T) {
	k := [2]string{"a", "x"}
	for name, c := range map[string]struct {
		recent, long, want LatencySample
		state              LatencyState
	}{
		"enough recent samples": {LatencySample{MedianMs: 100, Samples: 5}, LatencySample{MedianMs: 900, Samples: 40}, LatencySample{MedianMs: 100, Samples: 5}, Measured},
		"quiet":                 {LatencySample{MedianMs: 100, Samples: 4, Failures: 1}, LatencySample{MedianMs: 900, Samples: 40, Failures: 7}, LatencySample{MedianMs: 900, Samples: 40, Failures: 1, Long: true}, Measured},
		"nothing recent":        {LatencySample{}, LatencySample{MedianMs: 900, Samples: 6, Failures: 9}, LatencySample{MedianMs: 900, Samples: 6, Long: true}, Measured},
		"too few in 7 days":     {LatencySample{MedianMs: 100, Samples: 1}, LatencySample{MedianMs: 200, Samples: 3}, LatencySample{MedianMs: 200, Samples: 3, Long: true}, Unmeasured},
		"failing today":         {LatencySample{Failures: 3}, LatencySample{MedianMs: 100, Samples: 40, Failures: 3}, LatencySample{Failures: 3}, Failing},
		"failed last week only": {LatencySample{}, LatencySample{Failures: 9}, LatencySample{}, Unmeasured},
	} {
		recent := map[[2]string]LatencySample{}
		if c.recent != (LatencySample{}) {
			recent[k] = c.recent
		}
		got := WithLongWindow(recent, map[[2]string]LatencySample{k: c.long})[k]
		if got != c.want || got.State() != c.state {
			t.Errorf("%s: got %+v (state %v), want %+v (state %v)", name, got, got.State(), c.want, c.state)
		}
	}
}
