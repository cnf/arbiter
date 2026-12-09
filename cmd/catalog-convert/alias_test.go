package main

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/cnf/arbiter/internal/config"
)

// alias_prefix: OpenRouter's "~vendor/model-latest" forwarding names reuse the
// row for the name without "~", only for declared models that have no row.

func aliasRows() []config.ModelCatalogEntry {
	return []config.ModelCatalogEntry{
		{Provider: "or", Model: "deepseek/deepseek-flash-latest", InputCostPerMTok: 0.3, LatencyMsP50: 800},
		{Provider: "or", Model: "openai/gpt-luna"},
	}
}

func TestAliasPrefixCopiesTargetRow(t *testing.T) {
	m := mapping{Providers: map[string]providerMap{"or": {AliasPrefix: "~"}}}
	declared := map[string][]string{"or": {"~deepseek/deepseek-flash-latest", "openai/gpt-luna"}}
	added, notes := applyAliasPrefix(aliasRows(), declared, m, []string{"or"})
	if len(added) != 1 {
		t.Fatalf("added = %+v, want one row", added)
	}
	got := added[0]
	if got.Provider != "or" || got.Model != "~deepseek/deepseek-flash-latest" || got.InputCostPerMTok != 0.3 || got.LatencyMsP50 != 800 {
		t.Errorf("row = %+v, want the target's row under the ~ name", got)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "deepseek/deepseek-flash-latest") {
		t.Errorf("notes = %v", notes)
	}
}

// An exact row for the ~ name wins; a ~ name whose target has no row stays
// unmatched; undeclared and un-prefixed names are untouched.
func TestAliasPrefixLeavesOthersAlone(t *testing.T) {
	rows := append(aliasRows(), config.ModelCatalogEntry{Provider: "or", Model: "~openai/gpt-luna", InputCostPerMTok: 9})
	m := mapping{Providers: map[string]providerMap{"or": {AliasPrefix: "~"}}}
	declared := map[string][]string{"or": {"~openai/gpt-luna", "~typesafe/jev-latest", "openai/gpt-luna"}}
	if added, _ := applyAliasPrefix(rows, declared, m, []string{"or"}); len(added) != 0 {
		t.Errorf("added = %+v, want none", added)
	}
}

// Without alias_prefix on the provider, nothing happens even for ~ names.
func TestAliasPrefixUnsetIsInert(t *testing.T) {
	m := mapping{Providers: map[string]providerMap{"or": {}}}
	declared := map[string][]string{"or": {"~deepseek/deepseek-flash-latest"}}
	if added, _ := applyAliasPrefix(aliasRows(), declared, m, []string{"or"}); len(added) != 0 {
		t.Errorf("added = %+v, want none", added)
	}
}

// A per-model latency override written against the ~ name applies to its row.
func TestAliasPrefixLatencyOverride(t *testing.T) {
	m := mapping{
		Providers:    map[string]providerMap{"or": {AliasPrefix: "~"}},
		LatencyMsP50: map[string]int{"or/~deepseek/deepseek-flash-latest": 1500},
	}
	declared := map[string][]string{"or": {"~deepseek/deepseek-flash-latest"}}
	added, _ := applyAliasPrefix(aliasRows(), declared, m, []string{"or"})
	if len(added) != 1 || added[0].LatencyMsP50 != 1500 {
		t.Errorf("added = %+v, want latency 1500", added)
	}
}

// End to end: the ~ name gets a catalog row and counts as matched in coverage.
func TestRunAliasPrefix(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		t.Helper()
		p := dir + "/" + name
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	mapPath := write("mapping.yaml", `
providers:
  openrouter:
    litellm_provider: openrouter
    key_prefix: "openrouter/"
    alias_prefix: "~"
`)
	cfgPath := write("arbiter.yaml", `
providers:
  openrouter:
    models: ["~deepseek/deepseek-flash-latest", "deepseek/deepseek-flash-latest"]
`)
	jsonPath := write("prices.json", `{
  "openrouter/deepseek/deepseek-flash-latest": {"litellm_provider": "openrouter", "mode": "chat", "input_cost_per_token": 3e-07, "output_cost_per_token": 1.2e-06}
}`)
	var stdout, stderr bytes.Buffer
	if err := run([]string{"-mapping", mapPath, "-config", cfgPath, "-strict", jsonPath}, &stdout, &stderr); err != nil {
		t.Fatalf("run: %v\nstderr:\n%s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), `model: ~deepseek/deepseek-flash-latest`) {
		t.Errorf("~ row missing:\n%s", stdout.String())
	}
	if !strings.Contains(stderr.String(), "alias openrouter: ~deepseek/deepseek-flash-latest uses the row for deepseek/deepseek-flash-latest") {
		t.Errorf("alias note missing:\n%s", stderr.String())
	}
}
