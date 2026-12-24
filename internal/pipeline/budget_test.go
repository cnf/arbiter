package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/classifier"
	"github.com/cnf/arbiter/internal/router"
	"github.com/cnf/arbiter/internal/store"
	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// ledgerAt returns a ledger whose clock the test controls.
func ledgerAt(now *time.Time) *SpendLedger {
	return &SpendLedger{now: func() time.Time { return *now }}
}

func TestSpendLedgerBlocked(t *testing.T) {
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	midnight := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	newYear := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name       string
		billing    string
		own, total types.Budget
		until      time.Time // zero = not blocked
		says       string
	}{
		{name: "no caps"},
		{name: "under the cap", own: types.Budget{Day: 5.01}},
		{name: "exactly at the cap", own: types.Budget{Day: 5}, until: midnight, says: `provider "paid" spent $5.00 of the $5.00 daily budget`},
		{name: "month", own: types.Budget{Month: 4}, until: newYear, says: "monthly budget"},
		{name: "both reached: the later reset counts", own: types.Budget{Day: 1, Month: 1}, until: newYear, says: "monthly"},
		{name: "total counts every provider", total: types.Budget{Day: 8}, until: midnight, says: "all providers together spent $8.00"},
		{name: "subscription is never blocked", billing: store.BillingSubscription, own: types.Budget{Day: 1}, total: types.Budget{Day: 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := ledgerAt(&now)
			l.add("paid", 5)
			l.add("other", 3)
			got := l.Blocked("paid", tt.billing, tt.own, tt.total)
			if tt.until.IsZero() {
				if got != nil {
					t.Fatalf("blocked: %v", got)
				}
				return
			}
			if got == nil {
				t.Fatal("not blocked")
			}
			if !got.Until.Equal(tt.until) {
				t.Errorf("Until = %v, want %v", got.Until, tt.until)
			}
			if !strings.Contains(got.Message, tt.says) {
				t.Errorf("message %q does not say %q", got.Message, tt.says)
			}
		})
	}
}

// The total cap must not cut off a provider that costs nothing: billing
// defaults to metered, so a local one looks paid until it has a cost.
func TestTotalBudgetSparesAProviderThatCostNothing(t *testing.T) {
	now := time.Now()
	l := ledgerAt(&now)
	l.add("paid", 50)
	if got := l.Blocked("local", "", types.Budget{}, types.Budget{Month: 10}); got != nil {
		t.Fatalf("a provider with no spend was blocked: %v", got)
	}
}

func TestSpendLedgerRollsOver(t *testing.T) {
	now := time.Date(2026, 12, 30, 23, 59, 0, 0, time.UTC)
	l := ledgerAt(&now)
	l.add("p", 5)
	daily, monthly := types.Budget{Day: 5}, types.Budget{Month: 5}

	now = now.Add(2 * time.Minute) // Dec 31
	if l.Blocked("p", "", daily, types.Budget{}) != nil {
		t.Error("yesterday's spend counts against today's cap")
	}
	if l.Blocked("p", "", monthly, types.Budget{}) == nil {
		t.Error("the month's spend was lost at midnight")
	}
	now = now.Add(24 * time.Hour) // Jan 1
	if l.Blocked("p", "", monthly, types.Budget{}) != nil {
		t.Error("last month's spend counts against this month's cap")
	}
}

type fakeSpend struct {
	day, month map[string]float64
	dayStart   time.Time
	err        error
}

func (f fakeSpend) SpendSince(_ context.Context, since time.Time) (map[string]float64, error) {
	if since.Equal(f.dayStart) {
		return f.day, f.err
	}
	return f.month, f.err
}

func TestSpendLedgerSeed(t *testing.T) {
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	l := ledgerAt(&now)
	src := fakeSpend{day: map[string]float64{"p": 1}, month: map[string]float64{"p": 9}, dayStart: time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)}
	if err := l.Seed(context.Background(), src); err != nil {
		t.Fatal(err)
	}
	if l.Blocked("p", "", types.Budget{Day: 1.5}, types.Budget{}) != nil {
		t.Error("the month's spend was counted as today's")
	}
	if l.Blocked("p", "", types.Budget{Month: 9}, types.Budget{}) == nil {
		t.Error("recorded spend was not seeded")
	}

	empty := ledgerAt(&now)
	if err := empty.Seed(context.Background(), fakeSpend{err: errors.New("locked")}); err == nil {
		t.Error("the store error was swallowed")
	}
	if empty.Blocked("p", "", types.Budget{Day: 1}, types.Budget{}) != nil {
		t.Error("an unreadable store blocked traffic")
	}
}

// budgetPipeline caps "primary" at $1 a day, already spent, with fallback1
// behind it.
func budgetPipeline(fu *fakeUpstream, n fakeNormalizer, fallbacks []string, w store.Writer) (*Pipeline, *recordingRouter) {
	providers := testProviders()
	primary := providers["primary"]
	primary.Budget = types.Budget{Day: 1}
	providers["primary"] = primary
	rr := &recordingRouter{route: primaryRoute()}
	p := NewPipeline(nil, n, fakeDenormalizer{}, nil, rr, fu, providers, fallbacks, nil, nil,
		fakeLogger{}, time.Minute, affinityTestResolver(), w, nil, nil, nil)
	p.spend.add("primary", 1)
	return p, rr
}

func TestBudgetSkipsToTheNextCandidate(t *testing.T) {
	fu := &fakeUpstream{resp: &types.NormalizedResponse{}}
	p, _ := budgetPipeline(fu, fakeNormalizer{model: "auto"}, []string{"fallback1"}, nil)
	if _, err := p.Execute(context.Background(), []byte("hello there"), "openai", "t1", ""); err != nil {
		t.Fatal(err)
	}
	if len(fu.calls) != 1 || fu.calls[0] != "fallback1" {
		t.Fatalf("calls = %v, want only fallback1", fu.calls)
	}
}

// With nothing left, the client is told it was Arbiter, and why; the row
// blames Arbiter too, not the upstream that was never contacted.
func TestBudgetRefusesWhenNothingIsLeft(t *testing.T) {
	fu := &fakeUpstream{resp: &types.NormalizedResponse{}}
	w := &capturingWriter{}
	p, _ := budgetPipeline(fu, fakeNormalizer{model: "auto"}, nil, w)
	_, err := p.Execute(context.Background(), []byte("hello there"), "openai", "t1", "")
	var be *arbitererrors.BudgetError
	if !errors.As(err, &be) || arbitererrors.StatusFor(err) != 402 {
		t.Fatalf("err = %v, want a 402 BudgetError", err)
	}
	for _, want := range []string{"Arbiter did not send", `provider "primary"`, "$1.00 daily budget", "resets"} {
		if !strings.Contains(be.Message, want) {
			t.Errorf("message %q does not say %q", be.Message, want)
		}
	}
	if len(fu.calls) != 0 {
		t.Errorf("upstream was contacted: %v", fu.calls)
	}
	if ev, ok := w.last(); !ok || ev.StatusCode != 402 || ev.ErrorOrigin != "arbiter" {
		t.Errorf("row = status %d origin %q, want 402 from arbiter", ev.StatusCode, ev.ErrorOrigin)
	}
}

func TestBudgetRefusesAnExplicitModel(t *testing.T) {
	fu := &fakeUpstream{resp: &types.NormalizedResponse{}}
	p, _ := budgetPipeline(fu, fakeNormalizer{model: "m-primary"}, []string{"fallback1"}, nil)
	// A cooldown as well: the cap lasts longer, so it is the answer given.
	p.markCooldown("primary", time.Now().Add(time.Minute))
	_, err := p.Execute(context.Background(), []byte("hello there"), "openai", "t1", "")
	if arbitererrors.StatusFor(err) != 402 || len(fu.calls) != 0 {
		t.Fatalf("err = %v, calls = %v; want a 402 and no substitution", err, fu.calls)
	}
}

// A cooldown ends soon, so a mix stays a retryable 429, naming both reasons.
func TestBudgetAndCooldownTogetherStayA429(t *testing.T) {
	p, _ := budgetPipeline(&fakeUpstream{}, fakeNormalizer{model: "auto"}, []string{"fallback1"}, nil)
	p.markCooldown("fallback1", time.Now().Add(time.Minute))
	_, err := p.Execute(context.Background(), []byte("hello there"), "openai", "t1", "")
	if arbitererrors.StatusFor(err) != 429 {
		t.Fatalf("err = %v, want a 429", err)
	}
	if !strings.Contains(err.Error(), "fallback1") || !strings.Contains(err.Error(), "daily budget") {
		t.Errorf("error does not name both reasons: %v", err)
	}
}

// A conversation pinned to a provider that runs out is routed again and stays
// with the provider that took over.
func TestBudgetMovesAPinnedConversation(t *testing.T) {
	fu := &fakeUpstream{resp: &types.NormalizedResponse{}}
	p, rr := budgetPipeline(fu, fakeNormalizer{model: "auto"}, []string{"fallback1"}, nil)
	spent := p.spend
	p.spend = NewSpendLedger()
	msg := []byte("explain how the custom parser handles nesting")
	turn := func(id string) {
		t.Helper()
		if _, err := p.Execute(context.Background(), msg, "openai", id, "chat-1"); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
	}
	turn("t1")
	p.spend = spent
	turn("t2")
	turn("t3")
	if got := strings.Join(fu.calls, ","); got != "primary,fallback1,fallback1" {
		t.Errorf("calls = %s, want primary,fallback1,fallback1", got)
	}
	if rr.calls != 2 {
		t.Errorf("routing calls = %d, want 2 (turn 3 uses the new pin)", rr.calls)
	}
}

// Recorded spend is what a cap counts: client and classifier calls, but not a
// subscription's virtual cost.
func TestRecordFeedsTheLedger(t *testing.T) {
	p, _ := budgetPipeline(&fakeUpstream{}, fakeNormalizer{}, nil, nil)
	p.record(store.Event{Provider: "a", Kind: "classifier", Billing: "metered", Usage: types.Usage{CostUSD: 2}})
	p.record(store.Event{Provider: "b", Billing: store.BillingSubscription, Usage: types.Usage{CostUSD: 2}})
	if p.spend.Blocked("a", "", types.Budget{Day: 2}, types.Budget{}) == nil {
		t.Error("a classifier's cost was not counted")
	}
	if p.spend.Blocked("b", "", types.Budget{Day: 2}, types.Budget{}) != nil {
		t.Error("virtual cost was counted as money spent")
	}
}

func TestBudgetOnOneShotCalls(t *testing.T) {
	p, fe, w := newEmbedPipeline(t, nil, nil, nil)
	capped := func(name string) {
		cfg := p.providers[name]
		cfg.Budget = types.Budget{Day: 1}
		p.providers[name] = cfg
		p.spend.add(name, 1)
	}
	capped("a-openai")
	if _, err := p.ExecuteEmbeddings(context.Background(), embedBody("text-embedding-3-small"), "t1"); err != nil {
		t.Fatal(err)
	}
	if len(fe.calls) != 1 || !strings.HasPrefix(fe.calls[0], "b-router/") {
		t.Fatalf("calls = %v, want the same model on b-router", fe.calls)
	}
	capped("b-router")
	_, err := p.ExecuteEmbeddings(context.Background(), embedBody("text-embedding-3-small"), "t2")
	if arbitererrors.StatusFor(err) != 402 {
		t.Fatalf("err = %v, want a 402", err)
	}
	if ev, _ := w.last(); ev.ErrorOrigin != "arbiter" {
		t.Errorf("origin = %q, want arbiter", ev.ErrorOrigin)
	}
}

// A classifier picks its own provider, so it is given the check: a capped
// group member is passed over, and with none left its fallback answers.
func TestBudgetSkipsClassifierCandidates(t *testing.T) {
	fu := &fakeUpstream{resp: &types.NormalizedResponse{Content: []types.ContentBlock{types.TextBlock("chat")}}}
	p, _ := budgetPipeline(fu, fakeNormalizer{}, nil, nil)
	resolver := router.NewAliasResolver(map[string]router.Alias{
		"classify": {Name: "classify", Type: "group", Select: "ordered", Members: []router.AliasMember{
			{Provider: "primary", Model: "m-primary"}, {Provider: "fallback1", Model: "m-fallback1"}}},
	}, p.providers, nil, nil)
	c := classifier.NewLLMClassifier("c", classifier.AxisDomain, resolver, &classifier.Target{Alias: "classify"}, fu, p.providers,
		[]types.Label{{Name: "chat"}}, "", "", nil, time.Second)
	c.SetProviderCheck(p.CheckBudget)
	req := &types.NormalizedRequest{Messages: []types.Message{{Role: "user", Content: []types.ContentBlock{types.TextBlock("hi")}}}}

	sig, err := c.Classify(context.Background(), req)
	if err != nil || sig.Domain != "chat" {
		t.Fatalf("domain = %q, err = %v", sig.Domain, err)
	}
	if len(fu.calls) != 1 || fu.calls[0] != "fallback1" {
		t.Fatalf("calls = %v, want only fallback1", fu.calls)
	}

	p.budget = types.Budget{Day: 1}
	p.spend.add("fallback1", 1)
	sig, _ = c.Classify(context.Background(), req)
	if len(fu.calls) != 1 {
		t.Errorf("a capped provider was called: %v", fu.calls)
	}
	if len(sig.ClassifierCalls) != 1 || !strings.Contains(sig.ClassifierCalls[0].Error, "budget cap reached") {
		t.Errorf("the reason was not recorded: %+v", sig.ClassifierCalls)
	}
}
