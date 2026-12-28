package router

import (
	"slices"
	"testing"

	"github.com/cnf/arbiter/pkg/types"
)

func aliasProviders() map[string]types.ProviderConfig {
	return map[string]types.ProviderConfig{
		"claude": {Name: "claude", Type: "anthropic", Models: []string{"claude-3-opus-20250219", "claude-3-haiku-20250307"}},
		"gpt4":   {Name: "gpt4", Type: "openai", Models: []string{"gpt-4o"}},
		"local":  {Name: "local", Type: "ollama", Models: []string{"llama2"}},
	}
}

// pickOf resolves name to its picked provider/model, without the fallbacks.
func pickOf(r *AliasResolver, name string, stream bool) (provider, model string, ok bool, err error) {
	routes, ok, err := r.Resolve(name, stream)
	if len(routes) == 0 {
		return "", "", ok, err
	}
	return routes[0].Provider, routes[0].Model, ok, err
}

// chainOf is every route name resolves to, as "provider/model" in order.
func chainOf(t *testing.T, r *AliasResolver, name string) []string {
	t.Helper()
	routes, ok, err := r.Resolve(name, true)
	if err != nil || !ok {
		t.Fatalf("resolve %s: ok=%v err=%v", name, ok, err)
	}
	var out []string
	for i, rt := range routes {
		if rt.Config.Name != rt.Provider {
			t.Errorf("%s: route %d carries the config of %q, want %q", name, i, rt.Config.Name, rt.Provider)
		}
		if i > 0 && (rt.Source != "fallback" || rt.Rationale == "") {
			t.Errorf("%s: fallback %d has source %q, rationale %q", name, i, rt.Source, rt.Rationale)
		}
		out = append(out, rt.Provider+"/"+rt.Model)
	}
	return out
}

func TestAliasResolverForce(t *testing.T) {
	aliases := map[string]Alias{
		"coding": {Name: "coding", Force: map[string][]string{"domain": {"code_generation"}}},
		"pinned": {Name: "pinned", Type: "pinned", Provider: "claude", Model: "claude-3-haiku-20250307"},
	}
	r := NewAliasResolver(aliases, aliasProviders(), nil, nil)

	force, ok := r.Force("coding")
	if !ok {
		t.Fatal("expected coding to be a force alias")
	}
	if force["domain"][0] != "code_generation" {
		t.Errorf("force[domain] = %v, want [code_generation]", force["domain"])
	}

	if _, ok := r.Force("pinned"); ok {
		t.Error("pinned alias must not report a force override")
	}
	if _, ok := r.Force("nonexistent"); ok {
		t.Error("unknown name must not report a force override")
	}
}

func TestAliasResolverResolvePinned(t *testing.T) {
	aliases := map[string]Alias{
		"cheap-claude": {Name: "cheap-claude", Type: "pinned", Provider: "claude", Model: "claude-3-haiku-20250307"},
	}
	r := NewAliasResolver(aliases, aliasProviders(), nil, nil)

	provider, model, ok, err := pickOf(r, "cheap-claude", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !ok {
		t.Fatal("expected cheap-claude to resolve")
	}
	if provider != "claude" || model != "claude-3-haiku-20250307" {
		t.Errorf("resolved (%q, %q), want (claude, claude-3-haiku-20250307)", provider, model)
	}
}

func TestAliasResolverResolveGroup(t *testing.T) {
	aliases := map[string]Alias{
		"free-search": {
			Name: "free-search",
			Type: "group",
			Members: []AliasMember{
				{Provider: "gpt4", Model: "gpt-4o"},
				{Provider: "local", Model: "llama2"},
			},
		},
	}
	// Fixed picker so the test is deterministic.
	pickCalls := 0
	pick := func(members []AliasMember, _ string, _ CostLatencyLookup) AliasMember {
		pickCalls++
		return members[0]
	}
	r := NewAliasResolver(aliases, aliasProviders(), pick, nil)

	provider, model, ok, err := pickOf(r, "free-search", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !ok {
		t.Fatal("expected free-search to resolve")
	}
	if provider != "gpt4" || model != "gpt-4o" {
		t.Errorf("resolved (%q, %q), want (gpt4, gpt-4o)", provider, model)
	}
	if pickCalls != 1 {
		t.Errorf("pick called %d times, want exactly 1", pickCalls)
	}
}

func TestAliasResolverResolveUnknownNameOK(t *testing.T) {
	r := NewAliasResolver(nil, aliasProviders(), nil, nil)

	_, _, ok, err := pickOf(r, "not-an-alias", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ok {
		t.Error("expected ok=false for a name that isn't a configured alias")
	}
}

func TestAliasResolverResolveAliasToAlias(t *testing.T) {
	aliases := map[string]Alias{
		"inner": {Name: "inner", Type: "pinned", Provider: "claude", Model: "claude-3-opus-20250219"},
		"outer": {Name: "outer", Type: "group", Members: []AliasMember{{Provider: "inner"}}},
	}
	pick := func(members []AliasMember, _ string, _ CostLatencyLookup) AliasMember { return members[0] }
	r := NewAliasResolver(aliases, aliasProviders(), pick, nil)

	provider, model, ok, err := pickOf(r, "outer", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !ok {
		t.Fatal("expected outer to resolve")
	}
	if provider != "claude" || model != "claude-3-opus-20250219" {
		t.Errorf("resolved (%q, %q), want (claude, claude-3-opus-20250219) via inner", provider, model)
	}
}

func TestAliasResolverResolveAliasToAliasModelOverride(t *testing.T) {
	aliases := map[string]Alias{
		"inner": {Name: "inner", Type: "pinned", Provider: "claude", Model: "claude-3-opus-20250219"},
		// outer's member names inner but overrides its model.
		"outer": {Name: "outer", Type: "group", Members: []AliasMember{{Provider: "inner", Model: "claude-3-haiku-20250307"}}},
	}
	pick := func(members []AliasMember, _ string, _ CostLatencyLookup) AliasMember { return members[0] }
	r := NewAliasResolver(aliases, aliasProviders(), pick, nil)

	provider, model, ok, err := pickOf(r, "outer", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !ok {
		t.Fatal("expected outer to resolve")
	}
	if provider != "claude" || model != "claude-3-haiku-20250307" {
		t.Errorf("resolved (%q, %q), want (claude, claude-3-haiku-20250307): member's own model overrides inner's", provider, model)
	}
}

func TestAliasResolverResolveCycleErrors(t *testing.T) {
	aliases := map[string]Alias{
		"a": {Name: "a", Type: "group", Members: []AliasMember{{Provider: "b"}}},
		"b": {Name: "b", Type: "group", Members: []AliasMember{{Provider: "a"}}},
	}
	pick := func(members []AliasMember, _ string, _ CostLatencyLookup) AliasMember { return members[0] }
	r := NewAliasResolver(aliases, aliasProviders(), pick, nil)

	_, _, ok, err := pickOf(r, "a", true)
	if err == nil {
		t.Fatal("expected an error resolving a cycle, got nil")
	}
	if !ok {
		t.Error("a cyclic alias is still a configured alias, so ok should be true even though err is set")
	}
}

func TestAliasResolverForceAliasCannotBeATarget(t *testing.T) {
	aliases := map[string]Alias{
		"coding": {Name: "coding", Force: map[string][]string{"domain": {"code_generation"}}},
	}
	r := NewAliasResolver(aliases, aliasProviders(), nil, nil)

	_, _, ok, err := pickOf(r, "coding", true)
	if err == nil {
		t.Fatal("expected an error resolving a force-alias as a target")
	}
	if !ok {
		t.Error("coding is a configured alias, so ok should be true even though err is set")
	}
}

func TestAliasResolverForceEmptyIsStillAForceAlias(t *testing.T) {
	// An empty force block is the "full auto" alias: it names no axis
	// overrides, but it is still a force alias — it must not be treated as a
	// pinned/group target (which would make a client naming it an error).
	aliases := map[string]Alias{
		"auto": {Name: "auto", Force: map[string][]string{}},
	}
	r := NewAliasResolver(aliases, aliasProviders(), nil, nil)

	force, ok := r.Force("auto")
	if !ok {
		t.Fatal("an empty force block is still a force alias")
	}
	if len(force) != 0 {
		t.Errorf("force = %v, want empty", force)
	}
	if _, _, _, err := pickOf(r, "auto", true); err == nil {
		t.Error("resolving a force alias as a concrete target should error")
	}
}

func TestAliasResolverGroupSelectCheapest(t *testing.T) {
	aliases := map[string]Alias{
		"budget": {
			Name:   "budget",
			Type:   "group",
			Select: "cheapest_input",
			Members: []AliasMember{
				{Provider: "claude", Model: "claude-3-opus-20250219"},
				{Provider: "claude", Model: "claude-3-haiku-20250307"},
			},
		},
	}
	cat := NewStaticCatalog([]types.ModelCost{
		{Provider: "claude", Model: "claude-3-opus-20250219", InputCostPerMTok: 15.0},
		{Provider: "claude", Model: "claude-3-haiku-20250307", InputCostPerMTok: 0.25},
	})
	r := NewAliasResolver(aliases, aliasProviders(), nil, cat)

	_, model, ok, err := pickOf(r, "budget", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !ok {
		t.Fatal("expected budget to resolve")
	}
	if model != "claude-3-haiku-20250307" {
		t.Errorf("select: cheapest_input picked %q, want the haiku model", model)
	}
}

func TestAliasResolverGroupFallbacks(t *testing.T) {
	aliases := map[string]Alias{
		"free-search": {
			Name: "free-search",
			Type: "group",
			Members: []AliasMember{
				{Provider: "gpt4", Model: "gpt-4o"},
				{Provider: "local", Model: "llama2"},
			},
		},
		"pinned": {Name: "pinned", Type: "pinned", Provider: "gpt4", Model: "gpt-4o"},
	}
	last := func(members []AliasMember, _ string, _ CostLatencyLookup) AliasMember { return members[len(members)-1] }
	r := NewAliasResolver(aliases, aliasProviders(), last, nil)

	if got, want := chainOf(t, r, "free-search"), []string{"local/llama2", "gpt4/gpt-4o"}; !slices.Equal(got, want) {
		t.Errorf("chain = %v, want %v (the pick, then the other member)", got, want)
	}
	if got, want := chainOf(t, r, "pinned"), []string{"gpt4/gpt-4o"}; !slices.Equal(got, want) {
		t.Errorf("pinned chain = %v, want only %v", got, want)
	}
}

// TestAliasResolverGroupOrderedDegradesInDeclaredOrder is the load-bearing test
// for select: "ordered". Asserting only the primary would pass even if the
// fallback chain were shuffled, and the ordering IS the feature — so this
// asserts the primary AND the full degradation sequence.
func TestAliasResolverGroupOrderedDegradesInDeclaredOrder(t *testing.T) {
	aliases := map[string]Alias{
		"tiered": {
			Name:   "tiered",
			Type:   "group",
			Select: "ordered",
			Members: []AliasMember{
				{Provider: "gpt4", Model: "gpt-4o"},
				{Provider: "local", Model: "llama2"},
				{Provider: "claude", Model: "claude-3-haiku-20250307"},
			},
		},
	}
	r := NewAliasResolver(aliases, aliasProviders(), nil, nil)

	// The pick, then the remaining members in declared order.
	want := []string{"gpt4/gpt-4o", "local/llama2", "claude/claude-3-haiku-20250307"}
	if got := chainOf(t, r, "tiered"); !slices.Equal(got, want) {
		t.Errorf("chain = %v, want %v", got, want)
	}
}

// A group member naming a pinned alias behaves as if its target were written
// out: it is a fallback when another member is picked, and is not its own
// fallback when it is picked itself.
func TestAliasMemberNamingPinnedAliasIsAFallback(t *testing.T) {
	aliases := map[string]Alias{
		"opus": {Name: "opus", Type: "pinned", Provider: "claude", Model: "claude-3-opus-20250219"},
		"best": {Name: "best", Type: "group", Select: "ordered", Members: []AliasMember{
			{Provider: "gpt4", Model: "gpt-4o"}, {Provider: "opus"},
		}},
		"opus-first": {Name: "opus-first", Type: "group", Select: "ordered", Members: []AliasMember{
			{Provider: "opus"}, {Provider: "gpt4", Model: "gpt-4o"},
		}},
	}
	r := NewAliasResolver(aliases, aliasProviders(), nil, nil)

	for _, tc := range []struct{ group, primary, fallback string }{
		{"best", "gpt4/gpt-4o", "claude/claude-3-opus-20250219"},
		{"opus-first", "claude/claude-3-opus-20250219", "gpt4/gpt-4o"},
	} {
		if got, want := chainOf(t, r, tc.group), []string{tc.primary, tc.fallback}; !slices.Equal(got, want) {
			t.Errorf("%s: chain = %v, want %v", tc.group, got, want)
		}
	}
	if got := aliases["best"].Members[1]; got != (AliasMember{Provider: "opus"}) {
		t.Errorf("the caller's aliases were changed: %+v", got)
	}
}

// The cost strategies price a member naming a pinned alias by its target, and
// a model on the member overrides the alias's.
func TestAliasMemberNamingPinnedAliasIsPriced(t *testing.T) {
	catalog := NewStaticCatalog([]types.ModelCost{
		{Provider: "gpt4", Model: "gpt-4o", InputCostPerMTok: 5},
		{Provider: "claude", Model: "claude-3-opus-20250219", InputCostPerMTok: 15},
		{Provider: "claude", Model: "claude-3-haiku-20250307", InputCostPerMTok: 1},
	})
	for _, tc := range []struct {
		name   string
		member AliasMember
		want   string
	}{
		{"cheaper target wins", AliasMember{Provider: "haiku"}, "claude-3-haiku-20250307"},
		{"own model overrides", AliasMember{Provider: "haiku", Model: "claude-3-opus-20250219"}, "gpt-4o"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := NewAliasResolver(map[string]Alias{
				"haiku": {Name: "haiku", Type: "pinned", Provider: "claude", Model: "claude-3-haiku-20250307"},
				"cheap": {Name: "cheap", Type: "group", Select: "cheapest_input", Members: []AliasMember{
					{Provider: "gpt4", Model: "gpt-4o"}, tc.member,
				}},
			}, aliasProviders(), nil, catalog)
			if _, m, _, err := pickOf(r, "cheap", true); err != nil || m != tc.want {
				t.Errorf("picked %q (%v), want %q", m, err, tc.want)
			}
		})
	}
}
