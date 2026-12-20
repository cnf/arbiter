package router

import (
	"context"
	"testing"

	"github.com/cnf/arbiter/pkg/types"
)

// #90 phase 3: a `quota_used_below` rule guard. A rule whose target provider's
// window is at or over the threshold is skipped, so the next rule takes the
// traffic; an unknown reading (absent, stale, reset) also skips it.

// quotaStub is a QuotaLookup for tests: provider/window -> utilization; absent
// means unknown.
type quotaStub map[string]float64

func (q quotaStub) WindowUtilization(provider, window string) (float64, bool) {
	u, ok := q[provider+"/"+window]
	return u, ok
}

func quotaRules() []PolicyRule {
	return []PolicyRule{
		// The subscription, guarded on its 5-hour window.
		{When: PolicyCondition{QuotaUsedBelow: map[string]float64{"5h": 0.9}}, Provider: "sub"},
		// The metered fallback, unguarded.
		{When: PolicyCondition{}, Provider: "metered"},
	}
}

func quotaProviders() map[string]types.ProviderConfig {
	return map[string]types.ProviderConfig{
		"sub":     {Name: "sub", Models: []string{"m"}},
		"metered": {Name: "metered", Models: []string{"m"}},
	}
}

func TestQuotaGuardAppliesUnderThreshold(t *testing.T) {
	pr := NewPolicyRouter("test", quotaRules(), quotaProviders(), nil, nil,
		quotaStub{"sub/5h": 0.5})
	route, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{})
	if err != nil {
		t.Fatalf("route: %v", err)
	}
	if route.Provider != "sub" {
		t.Errorf("provider = %q, want sub while the window is at 50%% used", route.Provider)
	}
}

// At the threshold is NOT below it: 0.9 used and a 0.9 threshold skips the
// rule, so the number in the config is the number the window stops at.
func TestQuotaGuardSkipsAtThreshold(t *testing.T) {
	pr := NewPolicyRouter("test", quotaRules(), quotaProviders(), nil, nil,
		quotaStub{"sub/5h": 0.9})
	route, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{})
	if err != nil {
		t.Fatalf("route: %v", err)
	}
	if route.Provider != "metered" {
		t.Errorf("provider = %q, want the metered fallback once the window is at the threshold", route.Provider)
	}
}

func TestQuotaGuardSkipsOverThreshold(t *testing.T) {
	pr := NewPolicyRouter("test", quotaRules(), quotaProviders(), nil, nil,
		quotaStub{"sub/5h": 0.97})
	route, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{})
	if err != nil {
		t.Fatalf("route: %v", err)
	}
	if route.Provider != "metered" {
		t.Errorf("provider = %q, want the metered fallback over threshold", route.Provider)
	}
}

// Unknown is NOT evidence of being full: no reading for the window, or no
// quota source at all, must let the guarded rule apply. Skipping on unknown
// stops the traffic that is the only thing that can refresh the reading, so a
// provider would be locked out of routing for good.
func TestQuotaGuardUnknownLetsTheRuleApply(t *testing.T) {
	for name, lookup := range map[string]QuotaLookup{
		"no reading": quotaStub{},
		"nil source": nil,
	} {
		t.Run(name, func(t *testing.T) {
			pr := NewPolicyRouter("test", quotaRules(), quotaProviders(), nil, nil, lookup)
			route, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{})
			if err != nil {
				t.Fatalf("route: %v", err)
			}
			if route.Provider != "sub" {
				t.Errorf("provider = %q, want sub: an unknown reading is no reason to skip the rule", route.Provider)
			}
		})
	}
}

// Every window named must be below its threshold: a rule with two windows is
// skipped when either one is over.
func TestQuotaGuardChecksEveryWindow(t *testing.T) {
	rules := []PolicyRule{
		{When: PolicyCondition{QuotaUsedBelow: map[string]float64{"5h": 0.9, "7d": 0.8}}, Provider: "sub"},
		{When: PolicyCondition{}, Provider: "metered"},
	}
	pr := NewPolicyRouter("test", rules, quotaProviders(), nil, nil,
		quotaStub{"sub/5h": 0.1, "sub/7d": 0.85})
	route, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{})
	if err != nil {
		t.Fatalf("route: %v", err)
	}
	if route.Provider != "metered" {
		t.Errorf("provider = %q, want the metered fallback when the 7d window is over its own threshold", route.Provider)
	}
}

// A rule without the guard is unaffected by quota, and a skipped guarded rule
// carries no context-window error when nothing else matches (it is a miss,
// not a size problem).
func TestQuotaGuardSkippedRuleIsAnOrdinaryMiss(t *testing.T) {
	rules := []PolicyRule{
		{When: PolicyCondition{QuotaUsedBelow: map[string]float64{"5h": 0.9}}, Provider: "sub"},
	}
	pr := NewPolicyRouter("test", rules, quotaProviders(), nil, nil, quotaStub{"sub/5h": 0.95})
	if _, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{}); err == nil {
		t.Fatal("want a no-rule-matched error, got a route")
	}
}

// The condition's String renders the guard deterministically (map order would
// otherwise change the recorded rationale between runs).
func TestQuotaGuardStringIsStable(t *testing.T) {
	c := PolicyCondition{QuotaUsedBelow: map[string]float64{"5h": 0.9, "7d": 0.8}}
	want := "quota:5h<0.9 quota:7d<0.8"
	for i := 0; i < 20; i++ {
		if got := c.String(); got != want {
			t.Fatalf("String() = %q, want %q", got, want)
		}
	}
}
