package ui

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/internal/pipeline"
	"github.com/cnf/arbiter/internal/store"
	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// spendStub rules out one provider over budget, another at a request limit.
type spendStub struct {
	provider string
	err      *arbitererrors.LimitError
	limited  string
}

func (s spendStub) LimitsReached(provider string, _ []types.RequestLimit) []*arbitererrors.LimitError {
	if provider == s.limited {
		return []*arbitererrors.LimitError{arbitererrors.NewRequestLimitError("sent plenty", time.Now().Add(time.Hour))}
	}
	return nil
}

func (s spendStub) Blocked(provider, _ string, _, _ types.Budget) *arbitererrors.LimitError {
	if provider == s.provider {
		return s.err
	}
	return nil
}

func (spendStub) BudgetMeters(string, types.Budget) []pipeline.CapMeter        { return nil }
func (spendStub) LimitMeters(string, []types.RequestLimit) []pipeline.CapMeter { return nil }

// Use is shown whether or not a cap is reached, on the right card.
func TestModelsPageShowsCapUse(t *testing.T) {
	cfg := modelsTestConfig()
	or := cfg.Providers["openrouter"]
	or.Budget = &config.BudgetConfig{Day: 5}
	or.Limits = []config.RequestLimitConfig{{Models: []string{"*:free"}, PerDay: 2}}
	cfg.Providers["openrouter"] = or
	cfg.Budget = &config.BudgetConfig{Month: 100}
	ledger := pipeline.NewUsageLedger()
	ledger.CountRequest("openrouter", "vendor/model:free")
	ledger.CountRequest("openrouter", "vendor/model:free")
	h := newTestHandler()
	h.SetConfig(cfg)
	h.SetLedger(ledger)

	body := serve(t, h, "GET", "/admin/ui/models", false).Body.String()
	card := cardFor(t, body, "openrouter")
	for _, want := range []string{"$0.00 of $5.00 today", `class="near"`, "*:free: 2 of 2 requests today"} {
		if !strings.Contains(card, want) {
			t.Errorf("card lacks %q:\n%s", want, card)
		}
	}
	if !strings.Contains(body, "all providers together: ") || !strings.Contains(body, "of $100.00 this month") {
		t.Error("the total budget's use is not shown")
	}
	if strings.Contains(cardFor(t, body, "claude"), "models-meters") {
		t.Error("a provider with no caps shows meters")
	}
}

func TestMarkUnpriced(t *testing.T) {
	cfg := &config.Config{
		Providers: map[string]config.ProviderConfig{
			"paid":  {Type: "openai"},
			"plan":  {Type: "anthropic", Billing: config.BillingSubscription},
			"local": {Type: "ollama"},
		},
		ModelCatalog: []config.ModelCatalogEntry{{Provider: "paid", Model: "priced"}},
	}
	used := func(provider, model string, cost float64) store.ModelUsage {
		return store.ModelUsage{Provider: provider, Model: model, Requests: 1, InputTokens: 10, CostUSD: cost}
	}
	usage := []store.ModelUsage{used("paid", "unknown", 0), used("paid", "priced", 0), used("paid", "reported", 1),
		used("paid", "gratis:free", 0), used("plan", "m", 0), used("local", "m", 0)}
	marked := func() string {
		providers := []modelsProvider{
			{Name: "paid", Models: []modelsRow{{Model: "unknown"}, {Model: "priced"}, {Model: "reported"}, {Model: "gratis"}, {Model: "idle"}}},
			{Name: "plan", Models: []modelsRow{{Model: "m"}}},
			{Name: "local", Models: []modelsRow{{Model: "m"}}},
		}
		markUnpriced(providers, cfg, usage)
		var out []string
		for _, p := range providers {
			for _, m := range p.Models {
				if m.Unpriced {
					out = append(out, p.Name+"/"+m.Model)
				}
			}
		}
		return strings.Join(out, ",")
	}
	if got := marked(); got != "" {
		t.Errorf("no budget to miss it, but marked %s", got)
	}
	cfg.Budget = &config.BudgetConfig{Month: 10}
	if got := marked(); got != "paid/unknown" {
		t.Errorf("marked %q, want only paid/unknown", got)
	}
}

// Every provider says how it is doing: ok, cooling, or over budget. An absent
// marker used to leave "fine" and "not working" looking the same.
func TestModelsPageAlwaysShowsAStatus(t *testing.T) {
	const ok = `class="models-ok"`
	until := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	h := newTestHandler()
	h.SetConfig(modelsTestConfig())
	h.SetCooldowns(coolingStub{})
	h.SetLedger(spendStub{provider: "openrouter", err: arbitererrors.NewBudgetError("spent it all", until)})

	body := serve(t, h, "GET", "/admin/ui/models", false).Body.String()
	if card := cardFor(t, body, "claude"); !strings.Contains(card, ok) {
		t.Errorf("a provider with nothing wrong does not say ok:\n%s", card)
	}
	// The status sits right after the name, the API type with the details.
	if !regexp.MustCompile(`<h2>claude</h2>\s*<span class="hint models-status"><span class="models-ok"[^>]*>ok</span></span>\s*<span class="hint">anthropic · `).MatchString(body) {
		t.Error("the claude card is not laid out as name, status, then type and details")
	}
	over := cardFor(t, body, "openrouter")
	for _, want := range []string{"budget reached until", "spent it all", `data-expires="` + until.Format(time.RFC3339) + `"`} {
		if !strings.Contains(over, want) {
			t.Errorf("over-budget card lacks %q:\n%s", want, over)
		}
	}
	if strings.Contains(over, ok) {
		t.Error("an over-budget provider says ok")
	}

	h.SetCooldowns(coolingStub{active: []pipeline.Cooling{{Provider: "claude", Until: until}}})
	body = serve(t, h, "GET", "/admin/ui/models", false).Body.String()
	if strings.Contains(cardFor(t, body, "claude"), ok) {
		t.Error("a cooling provider says ok")
	}

	h.SetCooldowns(coolingStub{})
	h.SetLedger(spendStub{limited: "claude"})
	card := cardFor(t, serve(t, h, "GET", "/admin/ui/models", false).Body.String(), "claude")
	if !strings.Contains(card, "request limit reached until") || !strings.Contains(card, "sent plenty") || strings.Contains(card, ok) {
		t.Errorf("a provider at a request limit does not say so:\n%s", card)
	}
}

// A monthly reset that falls on tomorrow's weekday must not read as tomorrow.
func TestFmtResetTime(t *testing.T) {
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.Local)
	for _, tt := range []struct {
		at   time.Time
		want string
	}{
		{time.Date(2026, 12, 24, 18, 30, 0, 0, time.Local), "18:30"},
		{time.Date(2026, 12, 25, 0, 0, 0, 0, time.Local), "Fri 00:00"},
		{time.Date(2027, 1, 1, 0, 0, 0, 0, time.Local), "1 Jan 00:00"},
	} {
		if got := fmtResetTime(tt.at, now); got != tt.want {
			t.Errorf("fmtResetTime(%v) = %q, want %q", tt.at, got, tt.want)
		}
	}
}
