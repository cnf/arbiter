package router

import (
	"context"
	"testing"

	"github.com/cnf/arbiter/pkg/types"
)

// A suffixed model with no catalog row of its own prices as its base; ":free"
// zeroes the cost but keeps the rest of the row (latency, capabilities).
func TestCatalogLookupVariant(t *testing.T) {
	c := NewStaticCatalog([]types.ModelCost{
		{Provider: "or", Model: "vendor/model", InputCostPerMTok: 3, OutputCostPerMTok: 15, LatencyMsP50: 400, InputModalities: []string{"text", "image"}},
		{Provider: "or", Model: "vendor/other:free", InputCostPerMTok: 0.5},
	})

	mc, ok := c.Lookup("or", "vendor/model:exacto")
	if !ok || mc.InputCostPerMTok != 3 || mc.OutputCostPerMTok != 15 {
		t.Fatalf("exacto lookup = %+v, %v; want base row", mc, ok)
	}
	mc, ok = c.Lookup("or", "vendor/model:exacto:free")
	if !ok || mc.InputCostPerMTok != 0 || mc.OutputCostPerMTok != 0 || mc.LatencyMsP50 != 400 || len(mc.InputModalities) != 2 {
		t.Fatalf("free lookup = %+v, %v; want zero cost, base latency/modalities", mc, ok)
	}
	// An exact row wins over the derived one.
	mc, ok = c.Lookup("or", "vendor/other:free")
	if !ok || mc.InputCostPerMTok != 0.5 {
		t.Fatalf("exact row lookup = %+v, %v; want the exact row", mc, ok)
	}
	if _, ok := c.Lookup("or", "vendor/unknown:free"); ok {
		t.Fatal("undeclared base must not resolve")
	}
	// The base row itself is not mutated by the :free lookup.
	if mc, _ := c.Lookup("or", "vendor/model"); mc.InputCostPerMTok != 3 {
		t.Fatalf("base row mutated: %+v", mc)
	}
}

// cheapest_input ranks a ":free" member first even though its base is pricey.
func TestSelectCheapestPrefersFreeVariant(t *testing.T) {
	members := []AliasMember{
		{Provider: "cheap", Model: "small"},
		{Provider: "pricey", Model: "large:free"},
	}
	got := selectMember(members, "cheapest_input", testCatalog())
	if got.Model != "large:free" {
		t.Fatalf("picked %+v, want the :free member", got)
	}
}

// A simple router forwards a suffixed declared model rather than replacing it
// with the provider default.
func TestSimpleRouterKeepsVariantModel(t *testing.T) {
	provs := map[string]types.ProviderConfig{
		"or": {Name: "or", Models: []string{"vendor/a", "vendor/b"}},
	}
	sr := NewSimpleRouter("s", "or", "", provs)
	route, err := sr.Route(context.Background(), &types.NormalizedRequest{Model: "vendor/b:nitro"}, types.Signals{})
	if err != nil {
		t.Fatal(err)
	}
	if route.Model != "vendor/b:nitro" {
		t.Fatalf("model = %q, want vendor/b:nitro forwarded verbatim", route.Model)
	}
}
