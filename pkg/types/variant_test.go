package types

import (
	"slices"
	"testing"
)

func TestResolveModelVariant(t *testing.T) {
	declared := []string{"vendor/model", "llama3:8b", "plain"}
	has := func(m string) bool { return slices.Contains(declared, m) }

	cases := []struct {
		in       string
		base     string
		variants []string
		ok       bool
	}{
		{"vendor/model", "vendor/model", nil, true},
		{"vendor/model:free", "vendor/model", []string{"free"}, true},
		{"vendor/model:exacto:free", "vendor/model", []string{"exacto", "free"}, true},
		// A declared name containing a colon matches exactly, never as base+variant.
		{"llama3:8b", "llama3:8b", nil, true},
		{"llama3:8b:nitro", "llama3:8b", []string{"nitro"}, true},
		{"llama3", "", nil, false},
		{"other/model:free", "", nil, false},
		{":free", "", nil, false},
		{"", "", nil, false},
	}
	for _, c := range cases {
		base, variants, ok := ResolveModelVariant(c.in, has)
		if base != c.base || ok != c.ok || !slices.Equal(variants, c.variants) {
			t.Errorf("ResolveModelVariant(%q) = %q, %v, %v; want %q, %v, %v", c.in, base, variants, ok, c.base, c.variants, c.ok)
		}
	}
}
