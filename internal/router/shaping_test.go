package router

import (
	"context"
	"testing"

	"github.com/cnf/arbiter/pkg/types"
)

// #88 phase 2: a router rule's `set:` shapes the reasoning request. A
// shape-only rule applies and lets matching continue; a routing rule applies
// its own set with its route; the earlier rule wins a knob both set; and a
// policy router that only shaped hands the shaping to the next router in a
// chain instead of losing it.

func setEffort(v string) *types.ReasoningShaping {
	return &types.ReasoningShaping{Effort: types.ShapeKnob{Set: true, Value: v}}
}

func TestShapeOnlyRuleAppliesAndMatchingContinues(t *testing.T) {
	rules := []PolicyRule{
		{When: PolicyCondition{RequestKind: "title"}, Set: &types.ReasoningShaping{
			Effort:   types.ShapeKnob{Set: true, Value: "low"},
			Thinking: types.ShapeKnob{Set: true}, // clear
		}},
		{When: PolicyCondition{RequestKind: "title"}, Provider: "gpt4", Set: setEffort("high")},
	}
	pr := NewPolicyRouter("p", rules, testProviders(), nil, nil, nil)
	route, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{RequestKind: "title"})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if route.Provider != "gpt4" {
		t.Fatalf("provider = %q, want gpt4 (the shape-only rule must not stop matching)", route.Provider)
	}
	s := route.Shaping
	if s == nil || s.Effort.Value != "low" || s.Effort.Rule != `router "p" rule 0` {
		t.Fatalf("effort = %+v, want low from rule 0 (earlier rule wins)", s)
	}
	if !s.Thinking.Set || s.Thinking.Value != "" {
		t.Errorf("thinking = %+v, want set to clear", s.Thinking)
	}
}

func TestRoutingRuleWithoutSetCarriesNoShaping(t *testing.T) {
	pr := NewPolicyRouter("p", []PolicyRule{{Provider: "gpt4"}}, testProviders(), nil, nil, nil)
	route, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if route.Shaping != nil {
		t.Errorf("shaping = %+v, want nil", route.Shaping)
	}
}

func TestShapingSurvivesFallThroughToNextRouter(t *testing.T) {
	policy := NewPolicyRouter("policy", []PolicyRule{
		{When: PolicyCondition{RequestKind: "title"}, Set: setEffort("low")},
	}, testProviders(), nil, nil, nil)
	simple := NewSimpleRouter("simple", "claude", "", testProviders())
	chain := NewChainedRouter("chain", []Router{policy, simple})

	route, err := chain.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{RequestKind: "title"})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if route.Provider != "claude" {
		t.Fatalf("provider = %q, want claude from the simple router", route.Provider)
	}
	if route.Shaping == nil || route.Shaping.Effort.Value != "low" {
		t.Fatalf("shaping = %+v, want effort low carried from the policy router", route.Shaping)
	}

	// Unmatched: no shaping leaks onto other traffic.
	route, err = chain.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if route.Shaping != nil {
		t.Errorf("unmatched request shaped: %+v", route.Shaping)
	}
}

// #132: a rule's no_pin rides on its route, and a rule targeting a no_pin
// alias gets it too; an ordinary rule carries none.
func TestRuleNoPinRidesOnRoute(t *testing.T) {
	resolver := NewAliasResolver(map[string]Alias{
		"free":  {Name: "free", Type: "pinned", Provider: "gpt4", Model: "gpt-4o", NoPin: true},
		"plain": {Name: "plain", Type: "pinned", Provider: "gpt4", Model: "gpt-4o"},
	}, testProviders(), nil, nil)
	cases := []struct {
		rule PolicyRule
		want bool
	}{
		{PolicyRule{Provider: "gpt4", NoPin: true}, true},
		{PolicyRule{Target: "free"}, true},
		{PolicyRule{Target: "plain"}, false},
		{PolicyRule{Provider: "gpt4"}, false},
	}
	for i, c := range cases {
		pr := NewPolicyRouter("p", []PolicyRule{c.rule}, testProviders(), resolver, nil, nil)
		route, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{})
		if err != nil {
			t.Fatalf("case %d: Route: %v", i, err)
		}
		if route.NoPin != c.want {
			t.Errorf("case %d (%+v): NoPin = %v, want %v", i, c.rule, route.NoPin, c.want)
		}
	}
}

// #132 phase 2: a no_pin-only rule opts the request out and matching
// continues; the flag reaches the route a later rule or a later router in a
// chain picks, and leaks onto nothing it did not match.
func TestNoPinOnlyRuleOptsOutAndMatchingContinues(t *testing.T) {
	optOut := PolicyRule{When: PolicyCondition{Tags: []string{"free"}}, NoPin: true}

	pr := NewPolicyRouter("p", []PolicyRule{optOut, {Provider: "gpt4"}}, testProviders(), nil, nil, nil)
	route, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{Tags: []string{"free"}})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if route.Provider != "gpt4" || !route.NoPin {
		t.Fatalf("route = %s NoPin=%v, want gpt4 with NoPin (the opt-out rule must not stop matching)", route.Provider, route.NoPin)
	}
	if route.Shaping != nil {
		t.Errorf("shaping = %+v, want nil: no_pin alone shapes nothing", route.Shaping)
	}

	route, err = pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if route.NoPin {
		t.Error("unmatched request opted out")
	}

	// Fall-through: the policy router only opted out; the simple router routes.
	chain := NewChainedRouter("chain", []Router{
		NewPolicyRouter("policy", []PolicyRule{optOut}, testProviders(), nil, nil, nil),
		NewSimpleRouter("simple", "claude", "", testProviders()),
	})
	route, err = chain.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{Tags: []string{"free"}})
	if err != nil {
		t.Fatalf("chain Route: %v", err)
	}
	if route.Provider != "claude" || !route.NoPin {
		t.Fatalf("chain route = %s NoPin=%v, want claude with NoPin carried from the policy router", route.Provider, route.NoPin)
	}
	route, err = chain.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{})
	if err != nil {
		t.Fatalf("chain Route: %v", err)
	}
	if route.NoPin {
		t.Error("chain: unmatched request opted out")
	}
}
