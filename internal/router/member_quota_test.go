package router

import (
	"slices"
	"testing"

	"github.com/cnf/arbiter/pkg/types"
)

func guarded(provider, model string) AliasMember {
	return AliasMember{Provider: provider, Model: model, Guard: &QuotaGuard{UsedBelow: map[string]float64{"5h": 0.9}}}
}

// A member over its quota_used_below is neither picked nor a fallback (#157).
func TestMemberQuotaGuard(t *testing.T) {
	by, cz := AliasMember{Provider: "b", Model: "y"}, AliasMember{Provider: "c", Model: "z"}
	inner := AliasMember{Provider: "inner"}
	full := quotaStub{"a/5h": 0.95}
	for _, tc := range []struct {
		name    string
		aliases map[string]Alias
		quota   QuotaLookup
		want    []string
	}{
		{"under", map[string]Alias{"g": orderedGroup(guarded("a", "x"), by)}, quotaStub{"a/5h": 0.89}, []string{"a/x", "b/y"}},
		{"at the threshold", map[string]Alias{"g": orderedGroup(guarded("a", "x"), by)}, quotaStub{"a/5h": 0.9}, []string{"b/y"}},
		{"unknown reading", map[string]Alias{"g": orderedGroup(guarded("a", "x"), by)}, quotaStub{}, []string{"a/x", "b/y"}},
		{"another window full", map[string]Alias{"g": orderedGroup(guarded("a", "x"), by)}, quotaStub{"a/7d": 1}, []string{"a/x", "b/y"}},
		{"no quota source", map[string]Alias{"g": orderedGroup(guarded("a", "x"), by)}, nil, []string{"a/x", "b/y"}},
		{"unguarded member of a full provider", map[string]Alias{"g": orderedGroup(AliasMember{Provider: "a", Model: "x"}, by)}, full, []string{"a/x", "b/y"}},
		{"not a fallback either", map[string]Alias{"g": orderedGroup(by, guarded("a", "x"), cz)}, full, []string{"b/y", "c/z"}},
		{"every member over: guards ignored", map[string]Alias{"g": orderedGroup(guarded("a", "x"), guarded("b", "y"))},
			quotaStub{"a/5h": 0.95, "b/5h": 0.95}, []string{"a/x", "b/y"}},
		{"through a pinned alias", map[string]Alias{"pin": {Type: "pinned", Provider: "a", Model: "x"}, "g": orderedGroup(guarded("pin", ""), by)},
			full, []string{"b/y"}},
		{"inside a nested group", map[string]Alias{"inner": orderedGroup(guarded("a", "x"), cz), "g": orderedGroup(inner, by)},
			full, []string{"c/z", "b/y"}},
		{"nested group entirely over is skipped", map[string]Alias{"inner": orderedGroup(guarded("a", "x")), "g": orderedGroup(inner, by)},
			full, []string{"b/y"}},
		{"everything over, nested too: guards ignored", map[string]Alias{"inner": orderedGroup(guarded("a", "x")), "g": orderedGroup(inner, guarded("b", "y"))},
			quotaStub{"a/5h": 1, "b/5h": 1}, []string{"a/x", "b/y"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := NewAliasResolver(tc.aliases, nestedProviders(), nil, nil)
			r.SetQuota(tc.quota)
			if got := chainOf(t, r, "g"); !slices.Equal(got, tc.want) {
				t.Errorf("chain = %v, want %v", got, tc.want)
			}
		})
	}
}

// The guard runs before `select:`, whichever strategy the group uses.
func TestMemberQuotaGuardEverySelect(t *testing.T) {
	m := NewMeasuredLatency()
	m.SetTTFT(map[[2]string]LatencySample{
		{"a", "x"}: {MedianMs: 100, Samples: 10}, {"b", "y"}: {MedianMs: 500, Samples: 10},
	})
	prices := NewStaticCatalog([]types.ModelCost{
		{Provider: "a", Model: "x"}, {Provider: "b", Model: "y", InputCostPerMTok: 1, OutputCostPerMTok: 1},
	})
	for _, sel := range []string{"", "random", "ordered", "cheapest_input", "cheapest_output", "fastest"} {
		r := NewAliasResolver(map[string]Alias{
			"g": {Type: "group", Select: sel, Members: []AliasMember{guarded("a", "x"), {Provider: "b", Model: "y"}}},
		}, nestedProviders(), nil, WithMeasuredLatency(prices, m))
		r.SetQuota(quotaStub{"a/5h": 0.95})
		for range 20 { // random must never land on it
			if got, want := chainOf(t, r, "g"), []string{"b/y"}; !slices.Equal(got, want) {
				t.Fatalf("select %q: chain = %v, want %v", sel, got, want)
			}
		}
	}
}

// The Models page report picks what routing picks, and still lists the member
// that is left out.
func TestFastestGroupsHonourMemberQuota(t *testing.T) {
	m := NewMeasuredLatency()
	m.SetTTFT(map[[2]string]LatencySample{
		{"a", "x"}: {MedianMs: 100, Samples: 10}, {"b", "y"}: {MedianMs: 500, Samples: 10},
	})
	r := NewAliasResolver(map[string]Alias{
		"g": {Type: "group", Select: "fastest", Members: []AliasMember{guarded("a", "x"), {Provider: "b", Model: "y"}}},
	}, nestedProviders(), nil, WithMeasuredLatency(nil, m))
	r.SetQuota(quotaStub{"a/5h": 0.95})
	if g := r.FastestGroups()[0]; len(g.Members) != 2 || g.TTFTPick != 1 || g.WholeReplyPick != 1 {
		t.Errorf("report = %+v, want both members and pick 1", g)
	}
}
