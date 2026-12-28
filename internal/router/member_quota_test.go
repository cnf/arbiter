package router

import (
	"slices"
	"strings"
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
	if g := r.FastestGroups()[0]; len(g.Members) != 2 || g.TTFTPick != 1 || g.WholeReplyPick != 1 ||
		g.Members[0].OverQuota != "a/x 5h 95% used" || g.Members[1].OverQuota != "" {
		t.Errorf("report = %+v, want both members, pick 1, and only the first over quota", g)
	}
}

// Every route of the chain says which members were left out and why, so the
// recorded reason explains a pick that would otherwise look wrong.
func TestMemberQuotaNote(t *testing.T) {
	by := AliasMember{Provider: "b", Model: "y"}
	inner := AliasMember{Provider: "inner"}
	for _, tc := range []struct {
		name    string
		aliases map[string]Alias
		quota   quotaStub
		want    string
	}{
		{"none skipped", map[string]Alias{"g": orderedGroup(guarded("a", "x"), by)}, quotaStub{"a/5h": 0.5}, ""},
		{"one skipped", map[string]Alias{"g": orderedGroup(guarded("a", "x"), by, AliasMember{Provider: "c", Model: "z"})}, quotaStub{"a/5h": 0.93},
			" (skipped, over quota limit: a/x 5h 93% used)"},
		{"in a nested group", map[string]Alias{"inner": orderedGroup(guarded("a", "x")), "g": orderedGroup(inner, by)}, quotaStub{"a/5h": 0.93},
			" (skipped, over quota limit: a/x 5h 93% used)"},
		{"every member over", map[string]Alias{"g": orderedGroup(guarded("a", "x"), guarded("b", "y"))}, quotaStub{"a/5h": 0.93, "b/5h": 1},
			" (every member over its quota limit, limits ignored: a/x 5h 93% used, b/y 5h 100% used)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := NewAliasResolver(tc.aliases, nestedProviders(), nil, nil)
			r.SetQuota(tc.quota)
			routes, _, err := r.Resolve("g", true)
			if err != nil {
				t.Fatal(err)
			}
			for i, rt := range routes {
				if rt.QuotaNote != tc.want {
					t.Errorf("route %d note = %q, want %q", i, rt.QuotaNote, tc.want)
				}
				if i > 0 && !strings.HasSuffix(rt.Rationale, "failed"+tc.want) {
					t.Errorf("fallback rationale = %q, want it to end with the note", rt.Rationale)
				}
			}
		})
	}
}

// A nested group that is entirely over is marked in the Models page report.
func TestFastestGroupsMarkNestedGroupOverQuota(t *testing.T) {
	r := NewAliasResolver(map[string]Alias{
		"inner": orderedGroup(guarded("a", "x")),
		"g":     {Type: "group", Select: "fastest", Members: []AliasMember{{Provider: "inner"}, {Provider: "b", Model: "y"}}},
	}, nestedProviders(), nil, WithMeasuredLatency(nil, NewMeasuredLatency()))
	r.SetQuota(quotaStub{"a/5h": 0.95})
	if g := r.FastestGroups()[0]; g.Members[0].OverQuota != "a/x 5h 95% used" || g.Members[1].OverQuota != "" {
		t.Errorf("report = %+v, want only the nested group over quota", g)
	}
}
