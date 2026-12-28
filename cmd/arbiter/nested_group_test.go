package main

import (
	"slices"
	"testing"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/pkg/types"
)

// Groups of one model's providers inside a group of models (#159), through the
// resolver the config builds: a nested group is ranked by the price of its
// pick, and its members are fallbacks.
func TestNestedGroupsRankAndFallBack(t *testing.T) {
	members := func(ms ...config.AliasMemberConfig) []config.AliasMemberConfig { return ms }
	aliases := map[string]config.AliasConfig{
		"sonnet": {Type: "pinned", Provider: "claude", Model: "sonnet-5"},
		"opus":   {Type: "pinned", Provider: "claude", Model: "opus-5"},
		"deepseek": {Type: "group", Select: "ordered", Members: members(
			config.AliasMemberConfig{Provider: "openrouter", Model: "deepseek-flash"},
			config.AliasMemberConfig{Provider: "opencode", Model: "deepseek-flash"})},
		"kimi": {Type: "group", Select: "cheapest_output", Members: members(
			config.AliasMemberConfig{Provider: "openrouter", Model: "kimi"},
			config.AliasMemberConfig{Provider: "opencode", Model: "kimi"})},
		// Lists its dearer member first and always picks it.
		"kimi-dear": {Type: "group", Select: "ordered", Members: members(
			config.AliasMemberConfig{Provider: "openrouter", Model: "kimi"},
			config.AliasMemberConfig{Provider: "opencode", Model: "kimi"})},
		"everyday": {Type: "group", Select: "ordered", Members: members(
			config.AliasMemberConfig{Provider: "sonnet"}, config.AliasMemberConfig{Provider: "deepseek"})},
		"strong": {Type: "group", Select: "cheapest_output", Members: members(
			config.AliasMemberConfig{Provider: "opus"}, config.AliasMemberConfig{Provider: "kimi"})},
		"strong-input": {Type: "group", Select: "cheapest_input", Members: members(
			config.AliasMemberConfig{Provider: "opus"}, config.AliasMemberConfig{Provider: "kimi"})},
		// A subscription reached only through a nested group.
		"plan":        {Type: "group", Select: "ordered", Members: members(config.AliasMemberConfig{Provider: "opus"})},
		"nested-plan": {Type: "group", Select: "cheapest_output", Members: members(config.AliasMemberConfig{Provider: "kimi"}, config.AliasMemberConfig{Provider: "plan"})},
		// Between the two kimi prices: only the pick's price may count.
		"by-pick": {Type: "group", Select: "cheapest_output", Members: members(
			config.AliasMemberConfig{Provider: "kimi-dear"}, config.AliasMemberConfig{Provider: "openrouter", Model: "deepseek-flash"})},
	}
	catalog := []types.ModelCost{
		{Provider: "claude", Model: "opus-5", InputCostPerMTok: 5, OutputCostPerMTok: 25},
		{Provider: "openrouter", Model: "kimi", InputCostPerMTok: 0.5, OutputCostPerMTok: 3},
		{Provider: "opencode", Model: "kimi", InputCostPerMTok: 0.4, OutputCostPerMTok: 2},
		{Provider: "openrouter", Model: "deepseek-flash", InputCostPerMTok: 0.3, OutputCostPerMTok: 2.5},
	}
	const opus, kimiOR, kimiOC = "claude/opus-5", "openrouter/kimi", "opencode/kimi"
	const deepOR, deepOC = "openrouter/deepseek-flash", "opencode/deepseek-flash"

	for _, tc := range []struct {
		alias, billing string
		want           []string
	}{
		{"everyday", "metered", []string{"claude/sonnet-5", deepOR, deepOC}},
		{"strong", "metered", []string{kimiOC, kimiOR, opus}},
		{"strong", config.BillingSubscription, []string{opus, kimiOC, kimiOR}},
		{"strong-input", "metered", []string{kimiOC, kimiOR, opus}},
		{"kimi", "metered", []string{kimiOC, kimiOR}},
		{"nested-plan", "metered", []string{kimiOC, kimiOR, opus}},
		{"nested-plan", config.BillingSubscription, []string{opus, kimiOC, kimiOR}},
		{"by-pick", "metered", []string{deepOR, kimiOR, kimiOC}},
	} {
		t.Run(tc.alias+" "+tc.billing, func(t *testing.T) {
			providers := map[string]types.ProviderConfig{
				"claude":     {Name: "claude", Billing: tc.billing},
				"openrouter": {Name: "openrouter"},
				"opencode":   {Name: "opencode"},
			}
			routes, _, err := buildAliasResolver(aliases, providers, catalog).Resolve(tc.alias, true)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, r := range routes {
				got = append(got, r.Provider+"/"+r.Model)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("tried in order %v, want %v", got, tc.want)
			}
		})
	}
}
