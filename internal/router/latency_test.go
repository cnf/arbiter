package router

import (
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
	m.Set(samples)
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
	m.Set(map[[2]string]LatencySample{
		{"a", "x"}: {MedianMs: 100, Samples: 10},
		{"b", "y"}: {MedianMs: 900, Samples: 10},
	})
	m.SetClassifier(map[[2]string]LatencySample{
		{"a", "x"}: {MedianMs: 900, Samples: 10},
		{"b", "y"}: {MedianMs: 100, Samples: 10},
	})
	aliases := map[string]Alias{
		"g": {Name: "g", Type: "group", Select: "fastest", Members: []AliasMember{{Provider: "a", Model: "x"}, {Provider: "b", Model: "y"}}},
	}
	providers := map[string]types.ProviderConfig{"a": {Name: "a"}, "b": {Name: "b"}}
	r := NewAliasResolver(aliases, providers, nil, WithMeasuredLatency(nil, m))

	if p, _, _, err := r.Resolve("g"); err != nil || p != "a" {
		t.Errorf("client pick = %q (%v), want a", p, err)
	}
	if p, _, _, err := r.ResolveForClassifier("g"); err != nil || p != "b" {
		t.Errorf("classifier pick = %q (%v), want b", p, err)
	}
}

// A member naming another alias is measured as what that alias resolves to;
// otherwise it would always look unmeasured and always win.
func TestFastestAliasMemberIsMeasuredThroughItsTarget(t *testing.T) {
	m := NewMeasuredLatency()
	m.Set(map[[2]string]LatencySample{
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
	if p, _, _, err := r.Resolve("g"); err != nil || p != "b" {
		t.Errorf("pick = %q (%v), want b (the alias member resolves to the slower a/x)", p, err)
	}
}
