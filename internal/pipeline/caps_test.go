package pipeline

import (
	"context"
	"errors"
	"math"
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
func ledgerAt(now *time.Time) *UsageLedger {
	return &UsageLedger{now: func() time.Time { return *now }}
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

func raise(t *testing.T, l *UsageLedger, provider, period string, limit float64) {
	t.Helper()
	if err := l.RaiseBudget(provider, period, limit); err != nil {
		t.Fatal(err)
	}
}

func TestRaiseBudget(t *testing.T) {
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	five := types.Budget{Day: 5}
	l := ledgerAt(&now)
	l.add("p", 5)

	raise(t, l, "p", "day", 8)
	if got := l.Blocked("p", "", five, types.Budget{}); got != nil {
		t.Errorf("blocked under the raised cap: %v", got)
	}
	if m := l.BudgetMeters("p", five); len(m) != 1 || m[0].Limit != 8 || !m[0].Raised {
		t.Errorf("meter = %+v, want a raised limit of 8", m)
	}
	if l.Blocked("p", "", types.Budget{Month: 5}, types.Budget{}) == nil {
		t.Error("raising the day lifted the month's cap")
	}
	if l.Blocked("p", "", types.Budget{}, five) == nil {
		t.Error("raising a provider's cap lifted the total cap")
	}
	if m := l.BudgetMeters("p", types.Budget{}); m != nil {
		t.Errorf("a raise made a cap where none is configured: %+v", m)
	}

	l.add("p", 3)
	if got := l.Blocked("p", "", five, types.Budget{}); got == nil || !strings.Contains(got.Message, "$8.00 daily budget") {
		t.Errorf("at the raised cap: %v, want a refusal naming $8.00", got)
	}

	// The config's cap wins once it is higher: a raise never lowers it.
	if m := l.BudgetMeters("p", types.Budget{Day: 20}); m[0].Limit != 20 || m[0].Raised {
		t.Errorf("meter = %+v, want the configured 20, not raised", m)
	}

	if had, err := l.ClearBudgetRaise("p", "day"); !had || err != nil {
		t.Errorf("clear = %v, %v; want a raise dropped", had, err)
	}
	if m := l.BudgetMeters("p", five); m[0].Limit != 5 || m[0].Raised {
		t.Errorf("meter = %+v, want the configured 5 back", m)
	}
	if had, err := l.ClearBudgetRaise("p", "day"); had || err != nil {
		t.Errorf("second clear = %v, %v; want nothing to drop", had, err)
	}
}

func TestRaiseTotalBudget(t *testing.T) {
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	five := types.Budget{Day: 5}
	l := ledgerAt(&now)
	l.add("p", 5)
	raise(t, l, "", "day", 8)
	if got := l.Blocked("p", "", types.Budget{}, five); got != nil {
		t.Errorf("blocked under the raised total: %v", got)
	}
	if l.Blocked("p", "", five, types.Budget{}) == nil {
		t.Error("raising the total lifted the provider's own cap")
	}
	if m := l.BudgetMeters("", five); m[0].Limit != 8 || !m[0].Raised {
		t.Errorf("meter = %+v, want a raised limit of 8", m)
	}
}

func TestRaiseEndsWithItsPeriod(t *testing.T) {
	now := time.Date(2026, 12, 30, 23, 59, 0, 0, time.UTC)
	l := ledgerAt(&now)
	b := types.Budget{Day: 5, Month: 50}
	raise(t, l, "p", "day", 8)
	raise(t, l, "p", "month", 80)

	now = now.Add(2 * time.Minute) // Dec 31
	if m := l.BudgetMeters("p", b); m[0].Raised || m[0].Limit != 5 || !m[1].Raised || m[1].Limit != 80 {
		t.Errorf("next day: %+v, want only the month still raised", m)
	}
	now = now.Add(24 * time.Hour) // Jan 1
	if m := l.BudgetMeters("p", b); m[1].Raised || m[1].Limit != 50 {
		t.Errorf("next month: %+v, want no raise", m)
	}
}

func TestRaiseBudgetRefusesBadInput(t *testing.T) {
	l := NewUsageLedger()
	for _, limit := range []float64{0, -1, math.NaN(), math.Inf(1)} {
		if l.RaiseBudget("p", "day", limit) == nil {
			t.Errorf("limit %v was accepted", limit)
		}
	}
	if l.RaiseBudget("p", "minute", 5) == nil {
		t.Error("an unknown period was accepted")
	}
	if _, err := l.ClearBudgetRaise("p", "minute"); err == nil {
		t.Error("clearing an unknown period was accepted")
	}
}

// A reload builds a new pipeline around the same ledger, so the raise holds.
func TestRaiseSurvivesAReload(t *testing.T) {
	fu := &fakeUpstream{resp: &types.NormalizedResponse{}}
	before, _ := budgetPipeline(fu, fakeNormalizer{model: "auto"}, nil, nil)
	if before.CheckCaps("primary", "m-primary") == nil {
		t.Fatal("the cap is not reached to begin with")
	}
	raise(t, before.ledger, "primary", "day", 5)

	after, _ := budgetPipeline(fu, fakeNormalizer{model: "auto"}, nil, nil)
	after.SetLedger(before.ledger)
	if _, err := after.Execute(context.Background(), []byte("hello there"), "openai", "t1", ""); err != nil {
		t.Fatalf("after a reload: %v", err)
	}
	if strings.Join(fu.calls, ",") != "primary" {
		t.Errorf("calls = %v, want primary", fu.calls)
	}
}

// Every reached cap is named, or raising the only one named would run into the
// next. The total budget is named once however many candidates it stops.
func TestRefusalNamesEveryReachedCap(t *testing.T) {
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	l := ledgerAt(&now)
	l.add("a", 5)
	l.add("b", 5)
	own, total := types.Budget{Day: 5, Month: 5}, types.Budget{Month: 10}
	var s capSkips
	for _, p := range []string{"a", "b"} {
		e := l.Blocked(p, "", own, total)
		if e == nil {
			t.Fatalf("%s is not blocked", p)
		}
		if want := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC); !e.Until.Equal(want) {
			t.Errorf("Until = %v, want the last reset, %v", e.Until, want)
		}
		s.add(e)
	}
	msg := s.err().Error()
	for _, want := range []string{
		`provider "a" spent $5.00 of the $5.00 daily`, `provider "a" spent $5.00 of the $5.00 monthly`,
		`provider "b" spent $5.00 of the $5.00 daily`, `provider "b" spent $5.00 of the $5.00 monthly`,
		"all providers together", "POST /admin/caps/raise",
	} {
		if strings.Count(msg, want) != 1 {
			t.Errorf("message names %q %d times, want once: %s", want, strings.Count(msg, want), msg)
		}
	}
}

type fakeSpend struct {
	day, month map[string]float64
	sent       map[string]map[string]int
	dayStart   time.Time
	err        error
}

func (f fakeSpend) RequestsSince(context.Context, time.Time) (map[string]map[string]int, error) {
	return f.sent, f.err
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
	p.ledger.add("primary", 1)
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
	var be *arbitererrors.LimitError
	if !errors.As(err, &be) || arbitererrors.StatusFor(err) != 402 {
		t.Fatalf("err = %v, want a 402 LimitError", err)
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
	spent := p.ledger
	p.ledger = NewUsageLedger()
	msg := []byte("explain how the custom parser handles nesting")
	turn := func(id string) {
		t.Helper()
		if _, err := p.Execute(context.Background(), msg, "openai", id, "chat-1"); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
	}
	turn("t1")
	p.ledger = spent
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
	if p.ledger.Blocked("a", "", types.Budget{Day: 2}, types.Budget{}) == nil {
		t.Error("a classifier's cost was not counted")
	}
	if p.ledger.Blocked("b", "", types.Budget{Day: 2}, types.Budget{}) != nil {
		t.Error("virtual cost was counted as money spent")
	}
}

func TestBudgetOnOneShotCalls(t *testing.T) {
	p, fe, w := newEmbedPipeline(t, nil, nil, nil)
	capped := func(name string) {
		cfg := p.providers[name]
		cfg.Budget = types.Budget{Day: 1}
		p.providers[name] = cfg
		p.ledger.add(name, 1)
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
	c.SetProviderCheck(p.CheckCaps)
	req := &types.NormalizedRequest{Messages: []types.Message{{Role: "user", Content: []types.ContentBlock{types.TextBlock("hi")}}}}

	sig, err := c.Classify(context.Background(), req)
	if err != nil || sig.Domain != "chat" {
		t.Fatalf("domain = %q, err = %v", sig.Domain, err)
	}
	if len(fu.calls) != 1 || fu.calls[0] != "fallback1" {
		t.Fatalf("calls = %v, want only fallback1", fu.calls)
	}

	p.budget = types.Budget{Day: 1}
	p.ledger.add("fallback1", 1)
	sig, _ = c.Classify(context.Background(), req)
	if len(fu.calls) != 1 {
		t.Errorf("a capped provider was called: %v", fu.calls)
	}
	if len(sig.ClassifierCalls) != 1 || !strings.Contains(sig.ClassifierCalls[0].Error, "budget cap reached") {
		t.Errorf("the reason was not recorded: %+v", sig.ClassifierCalls)
	}
}

func TestRequestLimits(t *testing.T) {
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	l := ledgerAt(&now)
	free := types.RequestLimit{Models: []string{"*:free"}, PerMinute: 2, PerDay: 3}
	reached := func() *arbitererrors.LimitError {
		if got := l.LimitsReached("or", []types.RequestLimit{free}); len(got) > 0 {
			return got[0]
		}
		return nil
	}
	send := func(model string) { l.CountRequest("or", model) }

	send("a/x:free")
	send("a/paid")
	send("a/paid")
	if e := reached(); e != nil {
		t.Fatalf("models the limit does not cover were counted: %v", e)
	}
	now = now.Add(20 * time.Second)
	send("b/y:free") // counted together with a/x:free
	e := reached()
	if e == nil || e.StatusCode != 429 {
		t.Fatalf("two in a minute: %v, want a 429", e)
	}
	if want := now.Add(40 * time.Second); !e.Until.Equal(want) {
		t.Errorf("free again at %v, want %v (when the first one is a minute old)", e.Until, want)
	}
	now = now.Add(40 * time.Second)
	if e := reached(); e != nil {
		t.Fatalf("still limited once the first request aged out: %v", e)
	}
	send("a/x:free")
	e = reached()
	midnight := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	if e == nil || !e.Until.Equal(midnight) || !strings.Contains(e.Message, "3 requests today, limit 3") {
		t.Fatalf("three in a day: %v, want the daily limit until 00:00 UTC", e)
	}
	now = midnight
	if e := reached(); e != nil {
		t.Errorf("yesterday's requests count today: %v", e)
	}
}

// The day is the upstream's (UTC), whatever zone the server is in.
func TestRequestLimitDayIsUTC(t *testing.T) {
	now := time.Date(2026, 12, 25, 0, 30, 0, 0, time.FixedZone("CET", 3600)) // 23:30 UTC on the 24th
	l := ledgerAt(&now)
	l.CountRequest("p", "m")
	got := l.LimitsReached("p", []types.RequestLimit{{PerDay: 1}})
	if len(got) != 1 || !got[0].Until.Equal(time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("got %v, want a reset at 00:00 UTC", got)
	}
}

func TestSeedRequests(t *testing.T) {
	now := time.Now()
	l := ledgerAt(&now)
	if err := l.Seed(context.Background(), fakeSpend{sent: map[string]map[string]int{"p": {"m": 4, "n": 1}}}); err != nil {
		t.Fatal(err)
	}
	if len(l.LimitsReached("p", []types.RequestLimit{{PerDay: 5}})) != 1 {
		t.Error("recorded requests were not seeded")
	}
	if len(l.LimitsReached("p", []types.RequestLimit{{PerMinute: 1}})) != 0 {
		t.Error("the day's requests were counted as the last minute's")
	}
}

// A limit on some of a provider's models leaves the others alone.
func TestRequestLimitRoutesAroundOnlyTheCoveredModel(t *testing.T) {
	limited := func(models ...string) (*Pipeline, *fakeUpstream, *capturingWriter) {
		fu, w := &fakeUpstream{resp: &types.NormalizedResponse{}}, &capturingWriter{}
		p, _ := budgetPipeline(fu, fakeNormalizer{model: "auto"}, []string{"fallback1"}, w)
		cfg := p.providers["primary"]
		cfg.Budget = types.Budget{}
		cfg.Limits = []types.RequestLimit{{Models: models, PerMinute: 1}}
		p.providers["primary"] = cfg
		p.ledger.CountRequest("primary", "m-primary")
		return p, fu, w
	}
	run := func(p *Pipeline) error {
		_, err := p.Execute(context.Background(), []byte("hello there"), "openai", "t1", "")
		return err
	}

	p, fu, _ := limited("m-*")
	if err := run(p); err != nil || strings.Join(fu.calls, ",") != "fallback1" {
		t.Errorf("covered model: calls = %v, err = %v; want fallback1", fu.calls, err)
	}
	p, fu, _ = limited("other-*")
	if err := run(p); err != nil || strings.Join(fu.calls, ",") != "primary" {
		t.Errorf("model not covered: calls = %v, err = %v; want primary", fu.calls, err)
	}

	p, fu, w := limited()
	p.fallbacks = nil
	err := run(p)
	var le *arbitererrors.LimitError
	if !errors.As(err, &le) || arbitererrors.StatusFor(err) != 429 || !strings.Contains(le.Message, "Arbiter did not send") {
		t.Fatalf("nothing left: err = %v, want Arbiter's own 429", err)
	}
	if ev, _ := w.last(); ev.StatusCode != 429 || ev.ErrorOrigin != "arbiter" || len(fu.calls) != 0 {
		t.Errorf("row = %d from %q, calls = %v", ev.StatusCode, ev.ErrorOrigin, fu.calls)
	}
}

// One candidate out of budget and one at a request limit: worth retrying.
func TestMixedCapsAreA429(t *testing.T) {
	var s capSkips
	soon := time.Now().Add(time.Minute)
	s.add(arbitererrors.NewBudgetError("spent", soon.Add(time.Hour)))
	if arbitererrors.StatusFor(s.err()) != 402 {
		t.Error("only a budget: want 402")
	}
	s.add(arbitererrors.NewRequestLimitError("limited", soon))
	var le *arbitererrors.LimitError
	if err := s.err(); !errors.As(err, &le) || le.StatusCode != 429 || !le.Until.Equal(soon) {
		t.Errorf("mixed: %v, want a 429 until the earlier reset", err)
	}
}

func TestCapMeters(t *testing.T) {
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	l := ledgerAt(&now)
	l.add("a", 3)
	l.add("b", 2)
	l.CountRequest("a", "x:free")
	l.CountRequest("a", "paid")

	total := l.BudgetMeters("", types.Budget{Month: 100})
	if len(total) != 1 || total[0].Used != 5 || total[0].Period != "month" || !total[0].ResetsAt.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("total = %+v, want 5 of 100 this month", total)
	}
	if own := l.BudgetMeters("a", types.Budget{Day: 4}); len(own) != 1 || own[0].Used != 3 || own[0].Limit != 4 {
		t.Errorf("own = %+v, want 3 of 4 today", own)
	}
	got := l.LimitMeters("a", []types.RequestLimit{{Models: []string{"*:free"}, PerMinute: 20, PerDay: 1000}})
	if len(got) != 2 || got[0].Used != 1 || got[1].Used != 1 {
		t.Fatalf("limits = %+v, want one covered request in each period", got)
	}
	if !got[0].ResetsAt.IsZero() || got[1].ResetsAt.IsZero() {
		t.Errorf("resets = %v / %v, want none for the sliding minute and one for the day", got[0].ResetsAt, got[1].ResetsAt)
	}
	if none := l.BudgetMeters("a", types.Budget{}); none != nil {
		t.Errorf("no cap configured, got %+v", none)
	}
}
