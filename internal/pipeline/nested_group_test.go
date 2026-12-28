package pipeline

import (
	"testing"

	"github.com/cnf/arbiter/internal/router"
)

// A client naming a group gets the members of a group inside it as fallbacks,
// after the pick and in the nested group's place (#159).
func TestAliasRouteNestedGroupFallbacks(t *testing.T) {
	providers := testProviders()
	p := &Pipeline{providers: providers, aliasResolver: router.NewAliasResolver(map[string]router.Alias{
		"inner": {Name: "inner", Type: "group", Select: "ordered", Members: []router.AliasMember{{Provider: "fallback1", Model: "m-fallback1"}}},
		"outer": {Name: "outer", Type: "group", Select: "ordered", Members: []router.AliasMember{{Provider: "primary", Model: "m-primary"}, {Provider: "inner"}}},
	}, providers, nil, nil)}

	route, ok, err := p.aliasRoute("outer", false)
	if err != nil || !ok || route.Provider != "primary" || route.Source != "alias" {
		t.Fatalf("route = %+v (ok=%v, err=%v), want primary by alias", route, ok, err)
	}
	if len(route.Fallbacks) != 1 || route.Fallbacks[0].Provider != "fallback1" || route.Fallbacks[0].Model != "m-fallback1" {
		t.Errorf("fallbacks = %+v, want the nested fallback1/m-fallback1", route.Fallbacks)
	}
}
