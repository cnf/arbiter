package router

import (
	"context"
	"strings"
	"testing"

	"github.com/cnf/arbiter/pkg/types"
)

// #91: a rule whose target cannot take the request — too big for its window,
// or too small for the window the client's alias promises — is skipped, the
// same way a modality guard skips, so the next rule can name a bigger model.

type windowCatalog map[string]int // provider/model -> max_input_tokens; absent = unstated

func (c windowCatalog) Lookup(provider, model string) (types.ModelCost, bool) {
	n, ok := c[provider+"/"+model]
	if !ok {
		return types.ModelCost{}, false
	}
	return types.ModelCost{Provider: provider, Model: model, MaxInputTokens: &n}, true
}

// sizedReq is a request of roughly n estimated tokens (char/4).
func sizedReq(model string, n int) *types.NormalizedRequest {
	return &types.NormalizedRequest{
		Model:    model,
		Messages: []types.Message{{Role: "user", Content: []types.ContentBlock{types.TextBlock(strings.Repeat("x", n*4))}}},
	}
}

func windowRules() []PolicyRule {
	return []PolicyRule{
		{When: PolicyCondition{}, Provider: "small"},
		{When: PolicyCondition{}, Provider: "mystery"},
		{When: PolicyCondition{}, Provider: "big"},
	}
}

func windowProviders() map[string]types.ProviderConfig {
	return map[string]types.ProviderConfig{
		"small":   {Name: "small", Models: []string{"m"}},
		"mystery": {Name: "mystery", Models: []string{"m"}},
		"big":     {Name: "big", Models: []string{"m"}},
	}
}

func windowResolver(window int) *AliasResolver {
	return NewAliasResolver(map[string]Alias{
		"auto":     {Name: "auto", Force: map[string][]string{}},
		"auto-big": {Name: "auto-big", Force: map[string][]string{}, ContextWindow: window},
		"auto-fit": {Name: "auto-fit", Force: map[string][]string{}, ContextWindow: window, ContextWindowFit: true},
	}, windowProviders(), nil, nil)
}

func routeProvider(t *testing.T, req *types.NormalizedRequest) string {
	t.Helper()
	cat := windowCatalog{"small/m": 1000, "big/m": 1_000_000}
	pr := NewPolicyRouter("test", windowRules(), windowProviders(), windowResolver(1_000_000), cat)
	route, err := pr.Route(context.Background(), req, types.Signals{})
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	return route.Provider
}

func TestPolicyKeepsRuleWhenRequestFits(t *testing.T) {
	if got := routeProvider(t, sizedReq("auto", 500)); got != "small" {
		t.Errorf("provider = %q, want small (the request fits)", got)
	}
}

// Too big for the small model: skipped. The unstated model passes the size
// check — unknown is not assumed too small.
func TestPolicySkipsRuleWhoseTargetIsTooSmall(t *testing.T) {
	if got := routeProvider(t, sizedReq("auto", 5000)); got != "mystery" {
		t.Errorf("provider = %q, want mystery (small skipped; an unstated window is not assumed too small)", got)
	}
}

// An alias promising 1M: only a model known to have >= 1M may serve it, so
// both the small and the unstated model are skipped even for a tiny request.
func TestPolicyHonoursAliasContextWindow(t *testing.T) {
	if got := routeProvider(t, sizedReq("auto-big", 10)); got != "big" {
		t.Errorf("provider = %q, want big (only a known >= 1M window backs the alias's promise)", got)
	}
}

// context_window_mode: fit (#98): the alias advertises 1M, but a model only
// has to fit the request in hand. A small request keeps the first rule's
// small model; one that outgrows it falls through as without an alias window.
func TestPolicyFitModeOnlyRequiresTheRequestToFit(t *testing.T) {
	if got := routeProvider(t, sizedReq("auto-fit", 10)); got != "small" {
		t.Errorf("small request: provider = %q, want small (fit mode does not require a 1M model)", got)
	}
	if got := routeProvider(t, sizedReq("auto-fit", 5000)); got != "mystery" {
		t.Errorf("large request: provider = %q, want mystery (small skipped: the request does not fit it)", got)
	}
}

func TestWindowFit(t *testing.T) {
	n := func(v int) *int { return &v }
	for _, tc := range []struct {
		name               string
		maxIn              *int
		estimate, declared int
		fits               bool
	}{
		{"fits", n(1000), 999, 0, true},
		{"exactly full", n(1000), 1000, 0, true},
		{"too big", n(1000), 1001, 0, false},
		{"unstated, no promise", nil, 5_000_000, 0, true},
		{"unstated, promise", nil, 1, 1_000_000, false},
		{"smaller than promise", n(200_000), 1, 1_000_000, false},
		{"meets promise", n(1_000_000), 1, 1_000_000, true},
		{"meets promise, request too big", n(1_000_000), 1_000_001, 1_000_000, false},
	} {
		if got := types.WindowFit(tc.maxIn, tc.estimate, tc.declared) == ""; got != tc.fits {
			t.Errorf("%s: fits = %v, want %v", tc.name, got, tc.fits)
		}
	}
}
