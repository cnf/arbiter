package config

import (
	"strings"
	"testing"

	"github.com/cnf/arbiter/pkg/types"
)

func budgetConfig(provider, top string) string {
	return `
version: "1.0"
providers:
  p:
    type: "openai"
    endpoint: "http://localhost:1"
    models: ["m"]
` + provider + `
routers:
  - name: "r"
    type: "simple"
    config: { default_provider: "p" }
` + top
}

func TestBudgetConfig(t *testing.T) {
	cfg := loadConfigOK(t, budgetConfig("    budget: { day: 5 }", "budget: { day: 10, month: 100 }"))
	if got := cfg.Providers["p"].Budget.Caps(); got != (types.Budget{Day: 5}) {
		t.Errorf("provider caps = %+v", got)
	}
	if got := cfg.Budget.Caps(); got != (types.Budget{Day: 10, Month: 100}) {
		t.Errorf("total caps = %+v", got)
	}
	none := loadConfigOK(t, budgetConfig("", ""))
	if got := none.Budget.Caps(); got != (types.Budget{}) {
		t.Errorf("no budget block capped something: %+v", got)
	}
	if none.Epoch() == cfg.Epoch() {
		t.Error("a budget change kept the same epoch")
	}
}

func TestBudgetConfigRejects(t *testing.T) {
	for name, tt := range map[string]struct{ provider, top, want string }{
		"negative provider cap": {"    budget: { day: -1 }", "", `provider "p": budget.day`},
		"negative total cap":    {"", "budget: { month: -1 }", "budget.month"},
		"not a number":          {"", "budget: { month: .nan }", "budget.month"},
		"on a subscription":     {"    billing: subscription\n    budget: { day: 1 }", "", "no effect"},
	} {
		err := loadConfig(t, budgetConfig(tt.provider, tt.top))
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want it to mention %q", name, err, tt.want)
		}
	}
}

func TestRequestLimitConfig(t *testing.T) {
	cfg := loadConfigOK(t, budgetConfig(`    limits: [ { models: ["*:free", "m"], per_minute: 20, per_day: 1000 } ]`, ""))
	got := cfg.Providers["p"].RequestLimits()
	if len(got) != 1 || got[0].PerMinute != 20 || got[0].PerDay != 1000 || len(got[0].Models) != 2 {
		t.Errorf("limits = %+v", got)
	}
	for name, tt := range map[string]struct{ yaml, want string }{
		"no period":        {`{ models: ["m"] }`, "set per_minute, per_day or both"},
		"negative":         {`{ per_day: -1 }`, "0 or more"},
		"undeclared model": {`{ models: ["typo"], per_day: 1 }`, `model "typo" is not declared`},
	} {
		err := loadConfig(t, budgetConfig("    limits: [ "+tt.yaml+" ]", ""))
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want it to mention %q", name, err, tt.want)
		}
	}
}
