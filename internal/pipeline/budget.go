package pipeline

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cnf/arbiter/internal/store"
	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// SpendLedger holds the real dollars spent per provider in the current
// calendar day and month, in the server's time zone (#14).
//
// Like CooldownStore it is injected, so a config reload does not reset it.
// It is seeded from the event store once at startup and then counts in
// memory: the store is written asynchronously, so querying it per request
// would lag behind the spend it is meant to cap.
type SpendLedger struct {
	mu         sync.Mutex
	now        func() time.Time
	dayStart   time.Time
	monthStart time.Time
	day        map[string]float64
	month      map[string]float64
}

// NewSpendLedger returns a ledger with nothing spent.
func NewSpendLedger() *SpendLedger {
	return &SpendLedger{now: time.Now}
}

// SpendSource reports recorded real spend per provider since a time;
// *store.Reader in production.
type SpendSource interface {
	SpendSince(ctx context.Context, since time.Time) (map[string]float64, error)
}

// Seed adds what src recorded for the current day and month. Call it once,
// before traffic. On an error the ledger counts from zero.
func (l *SpendLedger) Seed(ctx context.Context, src SpendSource) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roll()
	day, err := src.SpendSince(ctx, l.dayStart)
	if err != nil {
		return err
	}
	month, err := src.SpendSince(ctx, l.monthStart)
	if err != nil {
		return err
	}
	for provider, usd := range day {
		l.day[provider] += usd
	}
	for provider, usd := range month {
		l.month[provider] += usd
	}
	return nil
}

// roll starts a new day or month when the calendar has moved on. The caller
// holds mu.
func (l *SpendLedger) roll() {
	now := l.now()
	y, m, d := now.Date()
	if start := time.Date(y, m, d, 0, 0, 0, 0, now.Location()); l.day == nil || !start.Equal(l.dayStart) {
		l.dayStart, l.day = start, map[string]float64{}
	}
	if start := time.Date(y, m, 1, 0, 0, 0, 0, now.Location()); l.month == nil || !start.Equal(l.monthStart) {
		l.monthStart, l.month = start, map[string]float64{}
	}
}

// add counts one request's real cost.
func (l *SpendLedger) add(provider string, usd float64) {
	if usd <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roll()
	l.day[provider] += usd
	l.month[provider] += usd
}

// Blocked reports the cap that keeps provider from being used now, or nil.
// own is the provider's cap and total the one for all providers together.
// With several caps reached it returns the one that resets last, since that
// is when the provider is usable again.
//
// The total cap only stops a provider that has cost money this month.
// Billing defaults to metered, so without this a free local provider would be
// cut off by money spent elsewhere.
func (l *SpendLedger) Blocked(provider, billing string, own, total types.Budget) *arbitererrors.BudgetError {
	if billing == store.BillingSubscription {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roll()

	var hit *arbitererrors.BudgetError
	check := func(who, period string, spent, limit float64, until time.Time) {
		if limit <= 0 || spent < limit || (hit != nil && !until.After(hit.Until)) {
			return
		}
		hit = arbitererrors.NewBudgetError(fmt.Sprintf("%s spent %s of the %s %s budget, resets %s",
			who, dollars(spent), dollars(limit), period, until.Format("2006-01-02 15:04 MST")), until)
	}
	dayEnd, monthEnd := l.dayStart.AddDate(0, 0, 1), l.monthStart.AddDate(0, 1, 0)
	who := fmt.Sprintf("provider %q", provider)
	check(who, "daily", l.day[provider], own.Day, dayEnd)
	check(who, "monthly", l.month[provider], own.Month, monthEnd)
	if l.month[provider] > 0 {
		check("all providers together", "daily", sum(l.day), total.Day, dayEnd)
		check("all providers together", "monthly", sum(l.month), total.Month, monthEnd)
	}
	return hit
}

func sum(m map[string]float64) float64 {
	var t float64
	for _, v := range m {
		t += v
	}
	return t
}

// dollars formats an amount, with more digits when cents would hide it.
func dollars(v float64) string {
	if v > 0 && v < 0.1 {
		return fmt.Sprintf("$%.4f", v)
	}
	return fmt.Sprintf("$%.2f", v)
}

// SetSpend installs the shared ledger. Called once at wiring time; without it
// the pipeline counts in a ledger of its own.
func (p *Pipeline) SetSpend(l *SpendLedger) {
	if l != nil {
		p.spend = l
	}
}

// SetBudget sets the cap for all providers together (config's top-level
// budget). Called once at wiring time.
func (p *Pipeline) SetBudget(b types.Budget) {
	p.budget = b
}

// overBudget is the spend cap that rules provider out now, or nil.
func (p *Pipeline) overBudget(provider string) *arbitererrors.BudgetError {
	return p.spend.Blocked(provider, p.billingOf(provider), p.providers[provider].Budget, p.budget)
}

// CheckBudget is overBudget as a plain error, for the classifiers, which pick
// a provider on their own.
func (p *Pipeline) CheckBudget(provider string) error {
	if err := p.overBudget(provider); err != nil {
		return err
	}
	return nil
}

// usable reports whether a pin to provider can be honoured: it is neither
// cooling down nor over budget. When it is not, the conversation is routed
// afresh and pinned to whichever provider serves it.
func (p *Pipeline) usable(provider string) bool {
	_, cooling := p.onCooldown(provider)
	return !cooling && p.overBudget(provider) == nil
}

// budgetSkips collects the caps that ruled out a request's candidates.
type budgetSkips struct {
	details []string
	until   time.Time // the earliest reset
}

func (s *budgetSkips) add(e *arbitererrors.BudgetError) {
	if !slices.Contains(s.details, e.Detail) {
		s.details = append(s.details, e.Detail)
	}
	if s.until.IsZero() || e.Until.Before(s.until) {
		s.until = e.Until
	}
}

func (s *budgetSkips) any() bool { return len(s.details) > 0 }

func (s *budgetSkips) String() string { return strings.Join(s.details, "; ") }

func (s *budgetSkips) err() error { return arbitererrors.NewBudgetError(s.String(), s.until) }

// logBudgetSkip logs a candidate passed over because of a spend cap.
func (p *Pipeline) logBudgetSkip(ctx context.Context, cand types.Route, err error) {
	p.logger.LogError(ctx, "warn", err, map[string]interface{}{
		"stage": "budget_skip", "provider": cand.Provider, "model": cand.Model,
	})
}

// refusalOrigin is the error_origin of a request that failed before any
// stream started: "arbiter" when a spend cap refused it, else unstated.
func refusalOrigin(err error) string {
	var be *arbitererrors.BudgetError
	if errors.As(err, &be) {
		return "arbiter"
	}
	return ""
}
