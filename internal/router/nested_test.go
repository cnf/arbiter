package router

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/cnf/arbiter/pkg/types"
)

// nestedProviders: a, b and c list x, y and z; b also lists x.
func nestedProviders() map[string]types.ProviderConfig {
	return map[string]types.ProviderConfig{
		"a": {Name: "a", Models: []string{"x"}},
		"b": {Name: "b", Models: []string{"y", "x"}},
		"c": {Name: "c", Models: []string{"z"}},
	}
}

func orderedGroup(members ...AliasMember) Alias {
	return Alias{Type: "group", Select: "ordered", Members: members}
}

// A nested group's members are fallbacks of the outer group, at its position
// and with its own pick first (#159).
func TestNestedGroupMembersAreFallbacks(t *testing.T) {
	ax, by, cz := AliasMember{Provider: "a", Model: "x"}, AliasMember{Provider: "b", Model: "y"}, AliasMember{Provider: "c", Model: "z"}
	inner := AliasMember{Provider: "inner"}
	for _, tc := range []struct {
		name    string
		aliases map[string]Alias
		want    []string
	}{
		{"nested last", map[string]Alias{"inner": orderedGroup(by, cz), "g": orderedGroup(ax, inner)},
			[]string{"a/x", "b/y", "c/z"}},
		{"nested picked: its rest comes before the outer members", map[string]Alias{"inner": orderedGroup(by, cz), "g": orderedGroup(inner, ax)},
			[]string{"b/y", "c/z", "a/x"}},
		{"nested in the middle", map[string]Alias{"inner": orderedGroup(by), "g": orderedGroup(ax, inner, cz)},
			[]string{"a/x", "b/y", "c/z"}},
		{"two levels", map[string]Alias{"deep": orderedGroup(cz), "inner": orderedGroup(by, AliasMember{Provider: "deep"}), "g": orderedGroup(ax, inner)},
			[]string{"a/x", "b/y", "c/z"}},
		{"listed twice, tried once", map[string]Alias{"inner": orderedGroup(by, ax), "g": orderedGroup(ax, inner, by)},
			[]string{"a/x", "b/y"}},
		{"own model: only providers listing it", map[string]Alias{"inner": orderedGroup(cz, by, ax), "g": orderedGroup(AliasMember{Provider: "inner", Model: "x"})},
			[]string{"b/x", "a/x"}},
		{"own model nobody lists: member skipped", map[string]Alias{"inner": orderedGroup(by), "g": orderedGroup(AliasMember{Provider: "inner", Model: "nope"}, cz)},
			[]string{"c/z"}},
		{"unresolvable member skipped", map[string]Alias{"inner": orderedGroup(AliasMember{Provider: "gone", Model: "m"}), "g": orderedGroup(inner, ax)},
			[]string{"a/x"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := NewAliasResolver(tc.aliases, nestedProviders(), nil, nil)
			if got := chainOf(t, r, "g"); !slices.Equal(got, tc.want) {
				t.Errorf("chain = %v, want %v", got, tc.want)
			}
		})
	}
}

// The inner group's own pick leads its members, whatever their listed order.
func TestNestedGroupKeepsItsSelect(t *testing.T) {
	cheap := Alias{Type: "group", Select: "cheapest_output", Members: []AliasMember{{Provider: "b", Model: "y"}, {Provider: "c", Model: "z"}}}
	catalog := NewStaticCatalog([]types.ModelCost{
		{Provider: "b", Model: "y", OutputCostPerMTok: 3}, {Provider: "c", Model: "z", OutputCostPerMTok: 2},
	})
	r := NewAliasResolver(map[string]Alias{
		"inner": cheap, "g": orderedGroup(AliasMember{Provider: "a", Model: "x"}, AliasMember{Provider: "inner"}),
	}, nestedProviders(), nil, catalog)
	if got, want := chainOf(t, r, "g"), []string{"a/x", "c/z", "b/y"}; !slices.Equal(got, want) {
		t.Errorf("chain = %v, want %v", got, want)
	}
}

// Config load allows types.MaxNestedGroups nested groups, so the resolver must
// follow that many, whatever the innermost names (#163).
func TestNestedGroupDepth(t *testing.T) {
	aliases := map[string]Alias{"bare": {Type: "pinned", Provider: "a"}}
	inner := "bare"
	for i := types.MaxNestedGroups; i >= 0; i-- {
		name := fmt.Sprintf("g%d", i)
		aliases[name] = orderedGroup(AliasMember{Provider: inner})
		inner = name
	}
	r := NewAliasResolver(aliases, nestedProviders(), nil, nil)
	if _, _, err := r.Resolve("g1", true); err != nil {
		t.Errorf("%d nested groups: %v", types.MaxNestedGroups, err)
	}
	if _, _, err := r.Resolve("g0", true); err == nil {
		t.Errorf("%d nested groups resolved, want an error", types.MaxNestedGroups+1)
	}
}

// With no member left, the group fails with the member's own error.
func TestNestedGroupWithNothingLeftErrors(t *testing.T) {
	r := NewAliasResolver(map[string]Alias{
		"inner": orderedGroup(AliasMember{Provider: "gone", Model: "m"}), "g": orderedGroup(AliasMember{Provider: "inner"}),
	}, nestedProviders(), nil, nil)
	if routes, ok, err := r.Resolve("g", true); err == nil || !ok || routes != nil {
		t.Errorf("routes=%v ok=%v err=%v, want only an error", routes, ok, err)
	}
}

// Each nested group is picked from once per request: a `random` one ranked on
// one member must not be served by another (#159).
func TestNestedGroupIsPickedFromOnce(t *testing.T) {
	m := NewMeasuredLatency()
	m.SetTTFT(map[[2]string]LatencySample{
		{"a", "x"}: {MedianMs: 500, Samples: 10},
		{"b", "y"}: {MedianMs: 100, Samples: 10},
		{"c", "z"}: {MedianMs: 900, Samples: 10},
	})
	// The inner group alternates: its fast member first, its slow one next.
	innerPicks := 0
	pick := func(members []AliasMember, sel string, lookup CostLatencyLookup) AliasMember {
		if sel != "random" {
			return selectMember(members, sel, lookup)
		}
		innerPicks++
		return members[(innerPicks-1)%len(members)]
	}
	r := NewAliasResolver(map[string]Alias{
		"inner": {Type: "group", Select: "random", Members: []AliasMember{{Provider: "b", Model: "y"}, {Provider: "c", Model: "z"}}},
		"g":     {Type: "group", Select: "fastest", Members: []AliasMember{{Provider: "a", Model: "x"}, {Provider: "inner"}}},
	}, nestedProviders(), pick, WithMeasuredLatency(nil, m))

	if got, want := chainOf(t, r, "g"), []string{"b/y", "c/z", "a/x"}; !slices.Equal(got, want) {
		t.Errorf("chain = %v, want %v (served by the member it was ranked on)", got, want)
	}
	if innerPicks != 1 {
		t.Errorf("inner group picked from %d times, want 1", innerPicks)
	}
	// Now the inner group picks its slow member, so the outer one ranks it last.
	if got, want := chainOf(t, r, "g"), []string{"a/x", "c/z", "b/y"}; !slices.Equal(got, want) {
		t.Errorf("chain = %v, want %v (the inner pick is slower than a/x)", got, want)
	}
}

// The Models page report keeps its indexes when a member is left out.
func TestFastestGroupsReportSkipsUnresolvable(t *testing.T) {
	m := NewMeasuredLatency()
	m.SetTTFT(map[[2]string]LatencySample{
		{"a", "x"}: {MedianMs: 500, Samples: 10}, {"b", "y"}: {MedianMs: 100, Samples: 10},
	})
	r := NewAliasResolver(map[string]Alias{
		"broken": orderedGroup(AliasMember{Provider: "gone", Model: "m"}),
		"inner":  orderedGroup(AliasMember{Provider: "b", Model: "y"}),
		"g":      {Type: "group", Select: "fastest", Members: []AliasMember{{Provider: "broken"}, {Provider: "a", Model: "x"}, {Provider: "inner"}}},
	}, nestedProviders(), nil, WithMeasuredLatency(nil, m))
	g := r.FastestGroups()[0]
	if len(g.Members) != 3 || g.TTFTPick != 2 || g.Members[2].Alias != "inner" || g.Members[2].Provider != "b" || g.Members[2].TTFT.MedianMs != 100 {
		t.Errorf("report = %+v, want pick 2, inner shown as b/y", g)
	}
}

// A rule's target hands the nested members to the pipeline too.
func TestPolicyRouterNestedGroupFallbacks(t *testing.T) {
	providers := nestedProviders()
	r := NewAliasResolver(map[string]Alias{
		"inner": orderedGroup(AliasMember{Provider: "b", Model: "y"}, AliasMember{Provider: "c", Model: "z"}),
		"g":     orderedGroup(AliasMember{Provider: "a", Model: "x"}, AliasMember{Provider: "inner"}),
	}, providers, nil, nil)
	route, err := NewPolicyRouter("p", []PolicyRule{{Target: "g"}}, providers, r, nil, nil).
		Route(context.Background(), &types.NormalizedRequest{}, types.Signals{})
	if err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprintf("%s/%s", route.Provider, route.Model)
	for _, f := range route.Fallbacks {
		got += fmt.Sprintf(" %s/%s", f.Provider, f.Model)
	}
	if want := "a/x b/y c/z"; got != want {
		t.Errorf("tried %q, want %q", got, want)
	}
}
