package main

import (
	"testing"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/pkg/types"
)

// The resolver the config builds ranks a subscription member as free (#155),
// also when it is reached through a pinned alias or no catalog is configured.
func TestAliasResolverRanksSubscriptionFirst(t *testing.T) {
	providers := map[string]types.ProviderConfig{
		"metered": {Name: "metered"},
		"plan":    {Name: "plan", Billing: config.BillingSubscription},
	}
	aliases := map[string]config.AliasConfig{
		"opus": {Type: "pinned", Provider: "plan", Model: "large"},
		"direct": {Type: "group", Select: "cheapest_input", Members: []config.AliasMemberConfig{
			{Provider: "metered", Model: "small"}, {Provider: "plan", Model: "large"},
		}},
		"via-pinned": {Type: "group", Select: "cheapest_input", Members: []config.AliasMemberConfig{
			{Provider: "metered", Model: "small"}, {Provider: "opus"},
		}},
	}
	catalog := []types.ModelCost{
		{Provider: "metered", Model: "small", InputCostPerMTok: 0.1},
		{Provider: "plan", Model: "large", InputCostPerMTok: 15},
	}
	for name, rows := range map[string][]types.ModelCost{"catalog": catalog, "no catalog": nil} {
		r := buildAliasResolver(aliases, providers, rows)
		for _, alias := range []string{"direct", "via-pinned"} {
			provider, model, _, err := r.Resolve(alias, true)
			if err != nil || provider != "plan" || model != "large" {
				t.Errorf("%s, %s: resolved to %s/%s (%v), want plan/large", name, alias, provider, model, err)
			}
		}
	}
}
