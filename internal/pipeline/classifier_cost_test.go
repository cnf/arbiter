package pipeline

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/classifier"
	"github.com/cnf/arbiter/internal/router"
	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/pkg/types"
)

// usageClassifier reports one upstream call with the given target and usage.
type usageClassifier struct{ call types.ClassifierCallInfo }

func (c usageClassifier) Classify(context.Context, *types.NormalizedRequest) (types.Signals, error) {
	call := c.call
	return types.Signals{
		Domain: "chat", Confidence: 1.0,
		ClassifierCalls: []*types.ClassifierCallInfo{&call},
	}, nil
}

// TestClassifierCallIsPriced is #14: a classifier's own call is spend like any
// other, so its row carries the provider's billing and a cost. Without the
// billing, a subscription call with a reported cost reads as money paid;
// without the catalog price, a metered one reads as free.
func TestClassifierCallIsPriced(t *testing.T) {
	providers := testProviders()
	providers["metered"] = types.ProviderConfig{Name: "metered", Type: "openai", Models: []string{"m"}}
	providers["plan"] = types.ProviderConfig{Name: "plan", Type: "openai", Models: []string{"m"}, Billing: store.BillingSubscription}
	catalog := router.NewStaticCatalog([]types.ModelCost{
		{Provider: "metered", Model: "m", InputCostPerMTok: 2, OutputCostPerMTok: 10},
		{Provider: "plan", Model: "m", InputCostPerMTok: 2, OutputCostPerMTok: 10},
	})
	tokens := types.Usage{InputTokens: 1000, OutputTokens: 100} // $0.003 at the rates above
	reported := types.Usage{InputTokens: 1000, OutputTokens: 100, CostUSD: 0.5}

	tests := []struct {
		name        string
		call        types.ClassifierCallInfo
		wantBilling string
		wantCost    float64
	}{
		{"metered, priced from the catalog", types.ClassifierCallInfo{Provider: "metered", Model: "m", Usage: tokens}, "metered", 0.003},
		{"subscription keeps the list price", types.ClassifierCallInfo{Provider: "plan", Model: "m", Usage: tokens}, "subscription", 0.003},
		{"a reported cost wins over the catalog", types.ClassifierCallInfo{Provider: "metered", Model: "m", Usage: reported}, "metered", 0.5},
		{"no catalog row records 0", types.ClassifierCallInfo{Provider: "metered", Model: "unpriced", Usage: tokens}, "metered", 0},
		{"no upstream reached has no billing", types.ClassifierCallInfo{Error: "no route"}, "", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := &capturingWriter{}
			p := NewPipeline(
				nil, fakeNormalizer{model: ""}, fakeDenormalizer{},
				[]classifier.Classifier{usageClassifier{tt.call}}, &fakeRouter{route: primaryRoute()},
				&fakeUpstream{resp: &types.NormalizedResponse{}}, providers, nil, nil, nil,
				fakeLogger{}, time.Minute, nil, w, catalog, nil, nil)
			if _, err := p.Execute(context.Background(), []byte("hello"), "openai", "t1", "chat-1"); err != nil {
				t.Fatalf("Execute: %v", err)
			}

			var row *store.Event
			for i := range w.events {
				if w.events[i].Kind == "classifier" {
					row = &w.events[i]
				}
			}
			if row == nil {
				t.Fatal("no classifier event recorded")
			}
			if row.Billing != tt.wantBilling {
				t.Errorf("Billing = %q, want %q", row.Billing, tt.wantBilling)
			}
			if math.Abs(row.Usage.CostUSD-tt.wantCost) > 1e-9 {
				t.Errorf("CostUSD = %v, want %v", row.Usage.CostUSD, tt.wantCost)
			}
		})
	}
}
