package pipeline

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/router"
	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/pkg/types"
)

// TestComputeCostPricesCacheTokens is the missing end-to-end proof for #18 on
// the arbiter side (catalog-convert emitting the rates was verified
// separately): given a catalog entry that states cache rates, computeCost
// must price usage.CacheRead/CacheWrite at those rates and add them to the
// plain input/output cost, not silently drop them.
func TestComputeCostPricesCacheTokens(t *testing.T) {
	catalog := router.NewStaticCatalog([]types.ModelCost{{
		Provider:              "anthropic",
		Model:                 "claude-sonnet-5",
		InputCostPerMTok:      3,
		OutputCostPerMTok:     15,
		CacheReadCostPerMTok:  0.3,
		CacheWriteCostPerMTok: 3.75,
	}})
	p := &Pipeline{costCatalog: catalog}

	usage := types.Usage{
		InputTokens:  1000,
		OutputTokens: 500,
		CacheRead:    100_000,
		CacheWrite:   10_000,
	}
	got := p.computeCost("anthropic", "claude-sonnet-5", usage)

	// Expected, all in USD, at the per-million-token rates above:
	//   input:       1000       * 3    / 1e6 = 0.003
	//   output:      500        * 15   / 1e6 = 0.0075
	//   cache read:  100000     * 0.3  / 1e6 = 0.03
	//   cache write: 10000      * 3.75 / 1e6 = 0.0375
	want := 0.003 + 0.0075 + 0.03 + 0.0375
	if diff := got - want; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("computeCost = %v, want %v (cache tokens must be priced in)", got, want)
	}
}

// TestComputeCostCacheTokensAreZeroWithNoRates proves a catalog entry that
// states no cache pricing (the pre-#18 shape, and any provider whose upstream
// simply doesn't report cache rates) prices cache tokens at 0 rather than
// erroring or falling back to the plain input rate — an unstated rate must
// stay an explicit zero, never a guess.
func TestComputeCostCacheTokensAreZeroWithNoRates(t *testing.T) {
	catalog := router.NewStaticCatalog([]types.ModelCost{{
		Provider:          "anthropic",
		Model:             "claude-sonnet-5",
		InputCostPerMTok:  3,
		OutputCostPerMTok: 15,
	}})
	p := &Pipeline{costCatalog: catalog}

	usage := types.Usage{InputTokens: 1000, OutputTokens: 500, CacheRead: 100_000, CacheWrite: 10_000}
	got := p.computeCost("anthropic", "claude-sonnet-5", usage)

	want := 0.003 + 0.0075
	if diff := got - want; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("computeCost = %v, want %v (cache tokens must cost 0, not be estimated from the plain rate)", got, want)
	}
}

// TestComputeCostLeavesProviderReportedCostAlone proves a provider that
// already reports a real cost_usd (OpenRouter) is never overridden by the
// catalog math, cache-aware or not.
func TestComputeCostLeavesProviderReportedCostAlone(t *testing.T) {
	catalog := router.NewStaticCatalog([]types.ModelCost{{
		Provider: "openrouter", Model: "x", InputCostPerMTok: 999, CacheReadCostPerMTok: 999,
	}})
	p := &Pipeline{costCatalog: catalog}

	usage := types.Usage{InputTokens: 1000, CacheRead: 1000, CostUSD: 0.0042}
	got := p.computeCost("openrouter", "x", usage)
	if got != 0.0042 {
		t.Errorf("computeCost = %v, want 0.0042 (provider-reported cost must win)", got)
	}
}

// A subscription request with no reported cost is recorded at the list price,
// with its billing (#160): together they are the virtual cost. The Models page
// no longer shows that price, but the catalog row is still what prices it.
func TestSubscriptionRequestKeepsListPrice(t *testing.T) {
	providers := testProviders()
	plan := types.ProviderConfig{Name: "plan", Type: "openai", Models: []string{"m"}, Billing: store.BillingSubscription}
	providers["plan"] = plan
	catalog := router.NewStaticCatalog([]types.ModelCost{{Provider: "plan", Model: "m", InputCostPerMTok: 2, OutputCostPerMTok: 10}})
	w := &capturingWriter{}
	p := NewPipeline(
		nil, fakeNormalizer{model: ""}, fakeDenormalizer{},
		nil, &fakeRouter{route: types.Route{Provider: "plan", Model: "m", Config: plan}},
		&fakeUpstream{resp: &types.NormalizedResponse{Usage: types.Usage{InputTokens: 1000, OutputTokens: 100}}},
		providers, nil, nil, nil,
		fakeLogger{}, time.Minute, nil, w, catalog, nil, nil)
	if _, err := p.Execute(context.Background(), []byte("hello"), "openai", "t1", "chat-1"); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	ev, ok := w.last()
	if !ok {
		t.Fatal("no event recorded")
	}
	if ev.Billing != store.BillingSubscription {
		t.Errorf("Billing = %q, want %q", ev.Billing, store.BillingSubscription)
	}
	if want := 0.003; math.Abs(ev.Usage.CostUSD-want) > 1e-9 {
		t.Errorf("CostUSD = %v, want the list price %v", ev.Usage.CostUSD, want)
	}
}

// The OpenAI wire counts cached tokens inside the input tokens (#142): they
// are priced once, at the cache rate when there is one and at the input rate
// when there is not. The Anthropic wire counts them apart, and so does a proxy
// reporting more cached than input tokens: nothing is taken out there.
func TestComputeCostCachedTokensOnce(t *testing.T) {
	inside := types.Usage{InputTokens: 1000, OutputTokens: 100, CacheRead: 600, CacheWrite: 100}
	apart := types.Usage{InputTokens: 50, OutputTokens: 100, CacheRead: 600, CacheWrite: 100}
	for _, tc := range []struct {
		name, wire  string
		usage       types.Usage
		read, write float64
		want        float64 // per million
	}{
		{"chat", "openai", inside, 0.1, 2.5, 300*2 + 100*10 + 600*0.1 + 100*2.5},
		{"ollama", "ollama", inside, 0.1, 2.5, 300*2 + 100*10 + 600*0.1 + 100*2.5},
		{"responses", "openai-responses", inside, 0.1, 2.5, 300*2 + 100*10 + 600*0.1 + 100*2.5},
		{"read rate only", "openai", inside, 0.1, 0, 400*2 + 100*10 + 600*0.1},
		{"no cache rates", "openai", inside, 0, 0, 1000*2 + 100*10},
		{"chat, reported apart", "openai", apart, 0.1, 2.5, 50*2 + 100*10 + 600*0.1 + 100*2.5},
		{"anthropic", "anthropic", inside, 0.1, 2.5, 1000*2 + 100*10 + 600*0.1 + 100*2.5},
	} {
		p := &Pipeline{
			providers: map[string]types.ProviderConfig{"p": {Type: tc.wire}},
			costCatalog: router.NewStaticCatalog([]types.ModelCost{{Provider: "p", Model: "m",
				InputCostPerMTok: 2, OutputCostPerMTok: 10, CacheReadCostPerMTok: tc.read, CacheWriteCostPerMTok: tc.write}}),
		}
		if got := p.computeCost("p", "m", tc.usage) * 1e6; got-tc.want > 1e-6 || tc.want-got > 1e-6 {
			t.Errorf("%s: cost = %v per million, want %v", tc.name, got, tc.want)
		}
	}
}
