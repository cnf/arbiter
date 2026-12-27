package pipeline

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cnf/arbiter/internal/store"
	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// UsageLedger holds what the caps in #14 count: the real dollars spent per
// provider in the current calendar day and month (server's time zone), and the
// requests sent per provider and model in the last minute and the current UTC
// day. It counts whether or not a cap is configured, so one added by a reload
// applies to what was already used.
//
// Like CooldownStore it is injected, so a config reload does not reset it.
// It is seeded from the event store once at startup and then counts in
// memory: the store is written asynchronously, so querying it per request
// would lag behind the spend it is meant to cap.
type UsageLedger struct {
	mu         sync.Mutex
	now        func() time.Time
	dayStart   time.Time
	monthStart time.Time
	day        map[string]float64
	month      map[string]float64
	// Budget caps raised for the current day and month: provider -> dollars,
	// "" for the budget of all providers together. See RaiseBudget.
	dayRaise   map[string]float64
	monthRaise map[string]float64

	utcDay time.Time
	sent   map[string]map[string]int // provider -> model -> requests this UTC day
	recent map[string][]sentRequest  // provider -> the last minute's, oldest first
}

type sentRequest struct {
	at    time.Time
	model string
}

// NewUsageLedger returns a ledger with nothing spent.
func NewUsageLedger() *UsageLedger {
	return &UsageLedger{now: time.Now}
}

// UsageSource reports what was recorded since a time: real spend per
// provider, and requests per provider and model. *store.Reader in production.
type UsageSource interface {
	SpendSince(ctx context.Context, since time.Time) (map[string]float64, error)
	RequestsSince(ctx context.Context, since time.Time) (map[string]map[string]int, error)
}

// Seed adds what src recorded for the current day and month. Call it once,
// before traffic. On an error the ledger counts from zero. The last minute's
// requests are not seeded: that window has mostly passed after a restart.
func (l *UsageLedger) Seed(ctx context.Context, src UsageSource) error {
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
	sent, err := src.RequestsSince(ctx, l.utcDay)
	if err != nil {
		return err
	}
	for provider, models := range sent {
		for model, n := range models {
			l.count(provider, model, n)
		}
	}
	for provider, usd := range day {
		l.day[provider] += usd
	}
	for provider, usd := range month {
		l.month[provider] += usd
	}
	return nil
}

// roll starts a new day or month when the calendar has moved on, which also
// ends the raises made for the old one. The caller holds mu.
func (l *UsageLedger) roll() {
	now := l.now()
	y, m, d := now.Date()
	if start := time.Date(y, m, d, 0, 0, 0, 0, now.Location()); l.day == nil || !start.Equal(l.dayStart) {
		l.dayStart, l.day, l.dayRaise = start, map[string]float64{}, map[string]float64{}
	}
	if start := time.Date(y, m, 1, 0, 0, 0, 0, now.Location()); l.month == nil || !start.Equal(l.monthStart) {
		l.monthStart, l.month, l.monthRaise = start, map[string]float64{}, map[string]float64{}
	}
	if start := now.UTC().Truncate(24 * time.Hour); l.sent == nil || !start.Equal(l.utcDay) {
		l.utcDay, l.sent = start, map[string]map[string]int{}
	}
}

// count adds n requests to the current day. The caller holds mu.
func (l *UsageLedger) count(provider, model string, n int) {
	if l.sent[provider] == nil {
		l.sent[provider] = map[string]int{}
	}
	l.sent[provider][model] += n
}

// CountRequest counts one request being sent to provider.
func (l *UsageLedger) CountRequest(provider, model string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roll()
	l.count(provider, model, 1)
	if l.recent == nil {
		l.recent = map[string][]sentRequest{}
	}
	l.recent[provider] = append(l.lastMinute(provider), sentRequest{l.now(), model})
}

// lastMinute returns provider's requests of the last minute, oldest first. The
// caller holds mu.
func (l *UsageLedger) lastMinute(provider string) []sentRequest {
	reqs, cutoff := l.recent[provider], l.now().Add(-time.Minute)
	i := 0
	for i < len(reqs) && !reqs[i].at.After(cutoff) {
		i++
	}
	return reqs[i:]
}

// LimitsReached returns a refusal for each of limits that is used up now. One
// with both periods used up reports the later reset.
func (l *UsageLedger) LimitsReached(provider string, limits []types.RequestLimit) []*arbitererrors.LimitError {
	if len(limits) == 0 {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roll()

	var out []*arbitererrors.LimitError
	for _, lim := range limits {
		var hit *arbitererrors.LimitError
		what := fmt.Sprintf("provider %q", provider)
		if len(lim.Models) > 0 {
			what += fmt.Sprintf(" (%s)", strings.Join(lim.Models, ", "))
		}
		if lim.PerMinute > 0 {
			if at := l.minuteUse(provider, lim); len(at) >= lim.PerMinute {
				// The request whose ageing out leaves one free place.
				until := at[len(at)-lim.PerMinute].Add(time.Minute)
				hit = arbitererrors.NewRequestLimitError(fmt.Sprintf("%s was sent %d requests in the last minute, limit %d, free again %s",
					what, len(at), lim.PerMinute, until.Format("15:04:05 MST")), until)
			}
		}
		if lim.PerDay > 0 {
			if n := l.dayUse(provider, lim); n >= lim.PerDay {
				until := l.utcDay.Add(24 * time.Hour)
				hit = arbitererrors.NewRequestLimitError(fmt.Sprintf("%s was sent %d requests today, limit %d, resets %s",
					what, n, lim.PerDay, until.In(l.now().Location()).Format("2006-01-02 15:04 MST")), until)
			}
		}
		if hit != nil {
			out = append(out, hit)
		}
	}
	return out
}

// minuteUse is when each request lim covers was sent in the last minute,
// oldest first. The caller holds mu.
func (l *UsageLedger) minuteUse(provider string, lim types.RequestLimit) []time.Time {
	var at []time.Time
	for _, r := range l.lastMinute(provider) {
		if lim.Matches(r.model) {
			at = append(at, r.at)
		}
	}
	return at
}

// dayUse is how many requests lim covers were sent this UTC day. The caller
// holds mu.
func (l *UsageLedger) dayUse(provider string, lim types.RequestLimit) int {
	n := 0
	for model, c := range l.sent[provider] {
		if lim.Matches(model) {
			n += c
		}
	}
	return n
}

// RaiseBudget raises provider's budget cap, or with provider "" the one for all
// providers together, to limit dollars until the current period ("day" or
// "month") ends. It replaces an earlier raise. A raise only ever lifts a
// configured cap: it does nothing while the config's own is as high or absent.
//
// Raises are kept in memory beside the spend, so a config reload keeps them
// and a restart drops them.
func (l *UsageLedger) RaiseBudget(provider, period string, limit float64) error {
	if math.IsNaN(limit) || math.IsInf(limit, 0) || limit <= 0 {
		return fmt.Errorf("budget limit must be a positive number, got %v", limit)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	raises, err := l.raises(period)
	if err != nil {
		return err
	}
	raises[provider] = limit
	return nil
}

// ClearBudgetRaise puts the configured cap back, and reports whether there was
// a raise to drop.
func (l *UsageLedger) ClearBudgetRaise(provider, period string) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	raises, err := l.raises(period)
	if err != nil {
		return false, err
	}
	_, had := raises[provider]
	delete(raises, provider)
	return had, nil
}

// raises is the current raises for period. The caller holds mu.
func (l *UsageLedger) raises(period string) (map[string]float64, error) {
	l.roll()
	switch period {
	case "day":
		return l.dayRaise, nil
	case "month":
		return l.monthRaise, nil
	}
	return nil, fmt.Errorf("unknown budget period %q, want \"day\" or \"month\"", period)
}

// raised is b with the current raises for provider applied. A period without
// a cap stays without one. The caller holds mu and has called roll.
func (l *UsageLedger) raised(provider string, b types.Budget) types.Budget {
	if b.Day > 0 {
		b.Day = max(b.Day, l.dayRaise[provider])
	}
	if b.Month > 0 {
		b.Month = max(b.Month, l.monthRaise[provider])
	}
	return b
}

// CapMeter is how much of one configured cap is used now.
type CapMeter struct {
	Provider   string   // "" for the budget of all providers together
	Kind       string   // "budget" (US dollars) or "requests"
	Period     string   // "minute", "day" or "month"
	Models     []string // the models a request limit covers; empty = all
	Used       float64  // can exceed Limit: what is in flight at the cap completes
	Limit      float64
	Configured float64   // a budget's cap in the config; Limit is higher when Raised
	Raised     bool      // Limit is a raise for this period, above the configured cap
	ResetsAt   time.Time // zero for "minute", which slides
}

// BudgetMeters reports provider's budget, or with provider "" the budget of
// all providers together. A period with no cap has no meter.
func (l *UsageLedger) BudgetMeters(provider string, b types.Budget) []CapMeter {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roll()
	day, month := l.day[provider], l.month[provider]
	if provider == "" {
		day, month = sum(l.day), sum(l.month)
	}
	eff := l.raised(provider, b)
	var out []CapMeter
	if b.Day > 0 {
		out = append(out, CapMeter{Provider: provider, Kind: "budget", Period: "day", Used: day, Limit: eff.Day, Configured: b.Day, Raised: eff.Day > b.Day, ResetsAt: l.dayStart.AddDate(0, 0, 1)})
	}
	if b.Month > 0 {
		out = append(out, CapMeter{Provider: provider, Kind: "budget", Period: "month", Used: month, Limit: eff.Month, Configured: b.Month, Raised: eff.Month > b.Month, ResetsAt: l.monthStart.AddDate(0, 1, 0)})
	}
	return out
}

// LimitMeters reports provider's request limits.
func (l *UsageLedger) LimitMeters(provider string, limits []types.RequestLimit) []CapMeter {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roll()
	var out []CapMeter
	for _, lim := range limits {
		m := CapMeter{Provider: provider, Kind: "requests", Models: lim.Models}
		if lim.PerMinute > 0 {
			m.Period, m.Used, m.Limit = "minute", float64(len(l.minuteUse(provider, lim))), float64(lim.PerMinute)
			out = append(out, m)
		}
		if lim.PerDay > 0 {
			m.Period, m.Used, m.Limit = "day", float64(l.dayUse(provider, lim)), float64(lim.PerDay)
			m.ResetsAt = l.utcDay.Add(24 * time.Hour)
			out = append(out, m)
		}
	}
	return out
}

// add counts one request's real cost.
func (l *UsageLedger) add(provider string, usd float64) {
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
// own is the provider's configured cap and total the one for all providers
// together; a raise of either applies here.
// With several caps reached it names each, and Until is the last reset, since
// that is when the provider is usable again.
//
// The total cap only stops a provider that has cost money this month.
// Billing defaults to metered, so without this a free local provider would be
// cut off by money spent elsewhere.
func (l *UsageLedger) Blocked(provider, billing string, own, total types.Budget) *arbitererrors.LimitError {
	if billing == store.BillingSubscription {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roll()
	own, total = l.raised(provider, own), l.raised("", total)

	var reached []string
	var last time.Time
	check := func(who, period string, spent, limit float64, until time.Time) {
		if limit <= 0 || spent < limit {
			return
		}
		reached = append(reached, fmt.Sprintf("%s spent %s of the %s %s budget, resets %s",
			who, dollars(spent), dollars(limit), period, until.Format("2006-01-02 15:04 MST")))
		if until.After(last) {
			last = until
		}
	}
	dayEnd, monthEnd := l.dayStart.AddDate(0, 0, 1), l.monthStart.AddDate(0, 1, 0)
	who := fmt.Sprintf("provider %q", provider)
	check(who, "daily", l.day[provider], own.Day, dayEnd)
	check(who, "monthly", l.month[provider], own.Month, monthEnd)
	if l.month[provider] > 0 {
		check("all providers together", "daily", sum(l.day), total.Day, dayEnd)
		check("all providers together", "monthly", sum(l.month), total.Month, monthEnd)
	}
	if len(reached) == 0 {
		return nil
	}
	return arbitererrors.NewBudgetError(strings.Join(reached, capSep), last)
}

// capSep separates the caps one refusal names.
const capSep = "; "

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

// SetLedger installs the shared ledger. Called once at wiring time; without it
// the pipeline counts in a ledger of its own.
func (p *Pipeline) SetLedger(l *UsageLedger) {
	if l != nil {
		p.ledger = l
	}
}

// SetBudget sets the cap for all providers together (config's top-level
// budget). Called once at wiring time.
func (p *Pipeline) SetBudget(b types.Budget) {
	p.budget = b
}

// capped is the spend cap or request limit that rules provider out for model
// now, or nil. Of several limits it returns the one that resets last.
func (p *Pipeline) capped(provider, model string) *arbitererrors.LimitError {
	cfg := p.providers[provider]
	if over := p.ledger.Blocked(provider, p.billingOf(provider), cfg.Budget, p.budget); over != nil {
		return over
	}
	var limits []types.RequestLimit
	for _, lim := range cfg.Limits {
		if lim.Matches(model) {
			limits = append(limits, lim)
		}
	}
	var hit *arbitererrors.LimitError
	for _, e := range p.ledger.LimitsReached(provider, limits) {
		if hit == nil || e.Until.After(hit.Until) {
			hit = e
		}
	}
	return hit
}

// CheckCaps is capped as a plain error, for the classifiers, which pick a
// provider on their own.
func (p *Pipeline) CheckCaps(provider, model string) error {
	if err := p.capped(provider, model); err != nil {
		return err
	}
	return nil
}

// usable reports whether a pin to provider can be honoured: it is neither
// cooling down nor at a cap. When it is not, the conversation is routed
// afresh and pinned to whichever provider serves it.
func (p *Pipeline) usable(provider, model string) bool {
	_, cooling := p.onCooldown(provider)
	return !cooling && p.capped(provider, model) == nil
}

// capSkips collects the caps that ruled out a request's candidates.
type capSkips struct {
	details []string
	until   time.Time // the earliest reset
	limited bool      // at least one is a request limit
}

func (s *capSkips) add(e *arbitererrors.LimitError) {
	// Cap by cap: candidates stopped by the total budget all name it.
	for _, d := range strings.Split(e.Detail, capSep) {
		if !slices.Contains(s.details, d) {
			s.details = append(s.details, d)
		}
	}
	if s.until.IsZero() || e.Until.Before(s.until) {
		s.until = e.Until
	}
	s.limited = s.limited || e.StatusCode == http.StatusTooManyRequests
}

func (s *capSkips) any() bool { return len(s.details) > 0 }

func (s *capSkips) String() string { return strings.Join(s.details, capSep) }

// err is the refusal when only caps stand in the way: a 402 when every one is
// a budget, else a 429, since a request limit is worth retrying.
func (s *capSkips) err() error {
	if s.limited {
		return arbitererrors.NewRequestLimitError(s.String(), s.until)
	}
	return arbitererrors.NewBudgetError(s.String(), s.until)
}

// logCapSkip logs a candidate passed over because of a cap.
func (p *Pipeline) logCapSkip(ctx context.Context, cand types.Route, err error) {
	p.logger.LogError(ctx, "warn", err, map[string]interface{}{
		"stage": "cap_skip", "provider": cand.Provider, "model": cand.Model,
	})
}

// refusalOrigin is the error_origin of a request that failed before any
// stream started: "arbiter" when a cap refused it or no candidate's context
// window can take it, else unstated.
func refusalOrigin(err error) string {
	var be *arbitererrors.LimitError
	var we *arbitererrors.ContextWindowError
	if errors.As(err, &be) || errors.As(err, &we) {
		return "arbiter"
	}
	return ""
}
