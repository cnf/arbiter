package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/pipeline"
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
