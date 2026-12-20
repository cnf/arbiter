package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Source binding. A provider's models come from the one source it names, and
// which source that was is reported on every run. Both halves exist because the
// old behaviour guessed the source from file contents and printed nothing: a
// provider silently bound to the wrong price list and coverage reported 0/N
// matched with no hint why.

// TestNamedSourceIsReferencedByName proves a source entry's name: is the handle
// a provider's source: refers to (so one URL is written once, not once per
// provider), and that a bare path still works as its own key.
func TestNamedSourceIsReferencedByName(t *testing.T) {
	rows := []modelRow{{Key: "vendor/model", Provider: "openrouter", InputCostPerMTok: 1}}
	sources := map[string][]modelRow{"md": rows}
	kinds := map[string]sourceKind{"md": kindModelsDevAPI}
	m := mapping{
		Sources:   []sourceSpec{{Name: "md", Path: "https://models.dev/api.json?type=all", Kind: "modelsdev-api"}},
		Providers: map[string]providerMap{"openrouter": {Source: "md", Provider: "openrouter"}},
	}
	got, skips, bindings := buildCatalog(sources, []string{"md"}, kinds, m, []string{"openrouter"})
	if len(skips) != 0 || len(got) != 1 {
		t.Fatalf("rows=%d skips=%v, want one row and no skips", len(got), skips)
	}
	if len(bindings) != 1 || bindings[0].Source != "md" || bindings[0].Kind != kindModelsDevAPI {
		t.Errorf("bindings = %+v, want one for md (modelsdev-api)", bindings)
	}
	if s := bindings[0].String(); !strings.Contains(s, "openrouter <- md (modelsdev-api, provider openrouter") {
		t.Errorf("binding line = %q, want provider <- source (kind, provider, rows)", s)
	}
}

// TestBindingCountsEmittedRows proves the binding line states how many rows
// the provider actually emitted from its source — the number that reads 0 when
// the source or provider key is wrong.
func TestBindingCountsEmittedRows(t *testing.T) {
	rows := []modelRow{
		{Key: "a", Provider: "p"},
		{Key: "b", Provider: "p"},
		{Key: "c", Provider: "other"},
	}
	m := mapping{Providers: map[string]providerMap{"prov": {Provider: "p"}}}
	_, _, bindings := buildCatalog(map[string][]modelRow{"src": rows}, []string{"src"}, map[string]sourceKind{"src": kindLitellm}, m, []string{"prov"})
	if len(bindings) != 1 || bindings[0].Rows != 2 {
		t.Fatalf("bindings = %+v, want one with 2 rows", bindings)
	}
	if !strings.Contains(bindings[0].String(), "2 rows") {
		t.Errorf("binding line = %q, want it to say 2 rows", bindings[0].String())
	}
}

// TestBindingCarriesTheNoMatchReason proves a provider bound to a source that
// yields nothing is reported WITH the reason, so the log shows both which file
// was read and why nothing came out of it.
func TestBindingCarriesTheNoMatchReason(t *testing.T) {
	m := mapping{Providers: map[string]providerMap{"prov": {Provider: "absent"}}}
	rows, skips, bindings := buildCatalog(map[string][]modelRow{"src": {{Key: "x", Provider: "p"}}}, []string{"src"}, map[string]sourceKind{"src": kindLitellm}, m, []string{"prov"})
	if len(rows) != 0 || len(skips) != 1 {
		t.Fatalf("rows=%d skips=%v, want none and one skip", len(rows), skips)
	}
	if len(bindings) != 1 || bindings[0].Rows != 0 || !strings.Contains(bindings[0].String(), "no models found for provider key") {
		t.Errorf("bindings = %+v, want one carrying the no-match reason", bindings)
	}
}

// TestSourceNameIsDistinctError covers two sources sharing a name: the second
// would silently replace the first in the loaded map, so the run fails instead.
func TestSourceNameIsDistinctError(t *testing.T) {
	dir := t.TempDir()
	mapPath := filepath.Join(dir, "mapping.yaml")
	if err := os.WriteFile(mapPath, []byte(`
sources:
  - {name: a, path: x.json}
  - {name: a, path: y.json}
providers:
  claude:
    provider: anthropic
`), 0o644); err != nil {
		t.Fatal(err)
	}
	jsonPath := filepath.Join(dir, "x.json")
	if err := os.WriteFile(jsonPath, []byte(`{"m":{"litellm_provider":"anthropic"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	err := run([]string{"-mapping", mapPath, jsonPath}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "two sources") {
		t.Fatalf("err = %v, want a duplicate-source-name error", err)
	}
}

// TestRunReportsSourceBinding proves the binding lines reach stderr on a real
// run, one per provider, so the fact is not only available in tests.
func TestRunReportsSourceBinding(t *testing.T) {
	dir := t.TempDir()
	mapPath := filepath.Join(dir, "mapping.yaml")
	if err := os.WriteFile(mapPath, []byte(`
sources:
  - {name: prices, path: prices.json}
providers:
  claude:
    source: prices
    litellm_provider: anthropic
`), 0o644); err != nil {
		t.Fatal(err)
	}
	jsonPath := filepath.Join(dir, "prices.json")
	if err := os.WriteFile(jsonPath, []byte(sampleLitellm), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err := run([]string{"-mapping", mapPath}, &stdout, &stderr); err != nil {
		t.Fatalf("run: %v\nstderr:\n%s", err, stderr.String())
	}
	if !strings.Contains(stderr.String(), "source claude <- prices (litellm, provider anthropic") {
		t.Errorf("stderr missing the source binding line:\n%s", stderr.String())
	}
}

// TestRunRejectsOmittedSourceWithTwoSources proves the mapping-level rule
// reaches the CLI: with two sources and no source: on a provider, the run
// refuses rather than guessing. Nothing is written.
func TestRunRejectsOmittedSourceWithTwoSources(t *testing.T) {
	dir := t.TempDir()
	mapPath := filepath.Join(dir, "mapping.yaml")
	if err := os.WriteFile(mapPath, []byte(`
sources:
  - a.json
  - b.json
providers:
  claude:
    litellm_provider: anthropic
`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a.json", "b.json"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(`{"m":{"litellm_provider":"anthropic"}}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	outPath := filepath.Join(dir, "catalog.yaml")
	var stdout, stderr bytes.Buffer
	err := run([]string{"-mapping", mapPath, "-out", outPath, "-strict"}, &stdout, &stderr)
	if err == nil {
		t.Fatalf("run succeeded despite no source: given; stderr:\n%s", stderr.String())
	}
	if !strings.Contains(stderr.String(), "no source:") {
		t.Errorf("stderr does not say the provider names no source:\n%s", stderr.String())
	}
	if strings.Contains(stdout.String(), "anthropic") {
		t.Errorf("stdout has rows despite no source being named:\n%s", stdout.String())
	}
}

// TestCoverageReportsTheSource proves the resolved source lands in the coverage
// report too (text and json), so a reader of the report alone can see which
// file a provider's figures came from.
func TestCoverageReportsTheSource(t *testing.T) {
	declared := map[string][]string{"claude": {"claude-sonnet-5"}}
	rows := rowsOf("claude", "claude-sonnet-5")
	rep := buildCoverage(declared, rows, nil)
	rep.addSources([]binding{{Provider: "claude", Source: "md", Kind: kindModelsDevAPI, Key: "anthropic", Rows: 1}})

	if rep.Providers["claude"].Source != "md" {
		t.Errorf("Providers[claude].Source = %q, want md", rep.Providers["claude"].Source)
	}
	var buf bytes.Buffer
	if err := renderCoverage(&buf, rep, "text"); err != nil {
		t.Fatalf("renderCoverage text: %v", err)
	}
	if !strings.Contains(buf.String(), "[from md]") {
		t.Errorf("text report missing the source:\n%s", buf.String())
	}
	buf.Reset()
	if err := renderCoverage(&buf, rep, "json"); err != nil {
		t.Fatalf("renderCoverage json: %v", err)
	}
	var got coverageReport
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("json decode: %v\n%s", err, buf.String())
	}
	if got.Providers["claude"].Source != "md" {
		t.Errorf("json report Source = %q, want md", got.Providers["claude"].Source)
	}
}

// TestExampleMappingDecodes keeps the shipped example in step with the
// parser: every sources: entry is referenceable and every provider's source:
// resolves to one, under KnownFields so a stale field fails here.
func TestExampleMappingDecodes(t *testing.T) {
	raw, err := os.ReadFile("mapping.example.yaml")
	if err != nil {
		t.Fatalf("read example: %v", err)
	}
	var m mapping
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("example mapping does not decode: %v", err)
	}
	var order []string
	for _, s := range m.Sources {
		if s.Path == "" {
			t.Fatalf("source %+v has no path", s)
		}
		order = append(order, s.key())
	}
	for name, pm := range m.Providers {
		if _, err := resolveSource(pm, order); err != nil {
			t.Errorf("provider %s: %v", name, err)
		}
	}
}
