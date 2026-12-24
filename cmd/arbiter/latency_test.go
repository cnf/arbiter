package main

import (
	"testing"

	"github.com/cnf/arbiter/internal/config"
)

// fastestGroups reports a config's `select: fastest` groups through the
// resolver the Models page builds, with alias members resolved.
func TestFastestGroupsFromConfig(t *testing.T) {
	cfg := &config.Config{
		Providers: map[string]config.ProviderConfig{"a": {}, "b": {}},
		Aliases: map[string]config.AliasConfig{
			"pin":   {Type: "pinned", Provider: "a", Model: "x"},
			"quick": {Type: "group", Select: "fastest", Members: []config.AliasMemberConfig{{Provider: "pin"}, {Provider: "b", Model: "y"}}},
			"rand":  {Type: "group", Members: []config.AliasMemberConfig{{Provider: "b", Model: "y"}}},
		},
	}
	got := fastestGroups(cfg)
	if len(got) != 1 || got[0].Name != "quick" || len(got[0].Members) != 2 {
		t.Fatalf("got %+v, want one group quick with 2 members", got)
	}
	if m := got[0].Members[0]; m.Alias != "pin" || m.Provider != "a" || m.Model != "x" {
		t.Errorf("alias member = %+v, want pin → a/x", m)
	}
}
