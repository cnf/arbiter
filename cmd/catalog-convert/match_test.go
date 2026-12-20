package main

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// match: maps a declared name to the source row key it should copy, for models
// a source carries under another key — a different name in the same provider
// section (OpenRouter's mongodb/voyage-4-lite = Voyage's voyage/voyage-4-lite),
// a row in another provider's section, or a forwarding name pointing at one
// concrete version. No prefix or namespace rule can express "leaf name differs".

// TestMatchCopiesRowFromAnotherProvider covers the cross-provider case: the row
// lives under another provider key in the same source.
func TestMatchCopiesRowFromAnotherProvider(t *testing.T) {
	rows := []modelRow{
		{Key: "voyage/voyage-4-lite", Provider: "vercel", InputCostPerMTok: 0.12},
		{Key: "google/gemini-4-hydrogen", Provider: "google", InputCostPerMTok: 1.5},
	}
	sources := map[string][]modelRow{"md": rows}
	m := mapping{
		Sources: []sourceSpec{{Path: "md", Kind: "modelsdev-api"}},
		Providers: map[string]providerMap{"openrouter": {
			Source: "md", Provider: "openrouter",
			Match: map[string]string{
				"mongodb/voyage-4-lite":          "voyage/voyage-4-lite",
				"~google/gemini-hydrogen-latest": "google/gemini-4-hydrogen",
			},
		}},
	}
	got, skips, _ := buildCatalog(sources, []string{"md"}, testKinds(m), m, []string{"openrouter"})
	if len(skips) != 0 {
		t.Fatalf("unexpected skips: %v", skips)
	}
	if len(got) != 2 {
		t.Fatalf("got %d rows, want 2: %+v", len(got), got)
	}
	byModel := map[string]int{}
	for i, r := range got {
		byModel[r.Model] = i
	}
	i, ok := byModel["mongodb/voyage-4-lite"]
	if !ok {
		t.Fatalf("matched name missing: %+v", got)
	}
	if got[i].Provider != "openrouter" {
		t.Errorf("Provider = %q, want openrouter (the mapping provider)", got[i].Provider)
	}
	if got[i].InputCostPerMTok != 0.12 {
		t.Errorf("InputCostPerMTok = %v, want the target row's 0.12", got[i].InputCostPerMTok)
	}
	if _, ok := byModel["~google/gemini-hydrogen-latest"]; !ok {
		t.Errorf("forwarding name missing: %+v", got)
	}
}

// TestMatchNeverReplacesAnExactRow proves an exact row wins over a match for the
// same name, so a stale match: entry cannot silently override the source.
func TestMatchNeverReplacesAnExactRow(t *testing.T) {
	rows := []modelRow{
		{Key: "openrouter/free", Provider: "openrouter", InputCostPerMTok: 0},
		{Key: "other/paid", Provider: "openrouter", InputCostPerMTok: 9},
	}
	sources := map[string][]modelRow{"md": rows}
	m := mapping{
		Sources: []sourceSpec{{Path: "md", Kind: "modelsdev-api"}},
		Providers: map[string]providerMap{"openrouter": {
			Source: "md", Provider: "openrouter",
			Match: map[string]string{"openrouter/free": "other/paid"},
		}},
	}
	got, skips, _ := buildCatalog(sources, []string{"md"}, testKinds(m), m, []string{"openrouter"})
	if len(skips) != 0 {
		t.Fatalf("unexpected skips: %v", skips)
	}
	if len(got) != 2 {
		t.Fatalf("got %d rows, want 2: %+v", len(got), got)
	}
	for _, r := range got {
		if r.Model == "openrouter/free" && r.InputCostPerMTok != 0 {
			t.Errorf("exact row was overridden by match: %+v", r)
		}
	}
}

// TestMatchTargetMissingIsASkip proves a match pointing at a key the source does
// not carry is reported, not silently dropped: an unmatched declared model stays
// a coverage miss and the skip says why.
func TestMatchTargetMissingIsASkip(t *testing.T) {
	rows := []modelRow{{Key: "a/b", Provider: "openrouter"}}
	sources := map[string][]modelRow{"md": rows}
	m := mapping{
		Sources: []sourceSpec{{Path: "md", Kind: "modelsdev-api"}},
		Providers: map[string]providerMap{"openrouter": {
			Source: "md", Provider: "openrouter",
			Match: map[string]string{"mongodb/voyage-4-lite": "voyage/voyage-4-lite"},
		}},
	}
	got, skips, _ := buildCatalog(sources, []string{"md"}, testKinds(m), m, []string{"openrouter"})
	if len(got) != 1 {
		t.Fatalf("got %d rows, want the one native row", len(got))
	}
	if len(skips) != 1 || !strings.Contains(skips[0], "mongodb/voyage-4-lite") || !strings.Contains(skips[0], "no row with that key") {
		t.Fatalf("skips = %v, want one naming the match and its missing target", skips)
	}
}

// TestMatchIsDeterministic proves multiple match entries emit in sorted order,
// so regenerating the same inputs produces the same file byte for byte.
func TestMatchIsDeterministic(t *testing.T) {
	rows := []modelRow{{Key: "x", Provider: "p"}, {Key: "y", Provider: "p"}}
	sources := map[string][]modelRow{"md": rows}
	m := mapping{
		Sources: []sourceSpec{{Path: "md", Kind: "modelsdev-api"}},
		Providers: map[string]providerMap{"p": {
			Source: "md", Provider: "p",
			Match: map[string]string{"z": "x", "a": "y"},
		}},
	}
	first, _, _ := buildCatalog(sources, []string{"md"}, testKinds(m), m, []string{"p"})
	second, _, _ := buildCatalog(sources, []string{"md"}, testKinds(m), m, []string{"p"})
	if len(first) != 4 || len(second) != 4 {
		t.Fatalf("rows = %d/%d, want 4 each (two native, two matched)", len(first), len(second))
	}
	if first[2].Model != "a" || second[2].Model != "a" {
		t.Errorf("order = %q/%q, want the match names sorted (a then z)", first[2].Model, second[2].Model)
	}
}

// TestMatchYAMLDecodes proves the field parses from a mapping file under
// KnownFields, so a typo in the key (match vs matches) still fails loudly.
func TestMatchYAMLDecodes(t *testing.T) {
	var m mapping
	dec := yaml.NewDecoder(strings.NewReader(`
sources:
  - {name: md, kind: modelsdev-api}
providers:
  openrouter:
    source: md
    provider: openrouter
    match:
      "mongodb/voyage-4-lite": "voyage/voyage-4-lite"
      "~google/gemini-hydrogen-latest": "google/gemini-4-hydrogen"
`))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got := m.Providers["openrouter"].Match["mongodb/voyage-4-lite"]; got != "voyage/voyage-4-lite" {
		t.Errorf("Match = %v, want the target key", m.Providers["openrouter"].Match)
	}
}

// TestMatchPrefersOwnProviderSection proves the provider's own section beats a
// reseller's copy of the same key: google/gemini-4-hydrogen exists under 11
// providers at different prices in models.dev, and the openrouter row (1.5)
// is the one meant, not whichever provider sorts first.
func TestMatchPrefersOwnProviderSection(t *testing.T) {
	rows := []modelRow{
		{Key: "google/gemini-4-hydrogen", Provider: "aaa-reseller", InputCostPerMTok: 0.75},
		{Key: "google/gemini-4-hydrogen", Provider: "openrouter", InputCostPerMTok: 1.5},
		{Key: "google/gemini-4-hydrogen", Provider: "zzz-reseller", InputCostPerMTok: 9},
	}
	sources := map[string][]modelRow{"md": rows}
	m := mapping{
		Sources: []sourceSpec{{Path: "md", Kind: "modelsdev-api"}},
		Providers: map[string]providerMap{"openrouter": {
			Source: "md", Provider: "openrouter",
			Match: map[string]string{"~google/gemini-hydrogen-latest": "google/gemini-4-hydrogen"},
		}},
	}
	got, skips, _ := buildCatalog(sources, []string{"md"}, testKinds(m), m, []string{"openrouter"})
	if len(skips) != 0 {
		t.Fatalf("unexpected skips: %v", skips)
	}
	var found bool
	for _, r := range got {
		if r.Model == "~google/gemini-hydrogen-latest" {
			found = true
			if r.InputCostPerMTok != 1.5 {
				t.Errorf("InputCostPerMTok = %v, want 1.5 (the provider's own section, not a reseller's)", r.InputCostPerMTok)
			}
		}
	}
	if !found {
		t.Errorf("match row missing: %+v", got)
	}
}
