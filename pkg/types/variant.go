package types

import "strings"

// Model variant suffixes.
//
// Some upstreams (OpenRouter: ":free", ":nitro", ":floor", ":exacto", ...)
// accept routing/pricing variants appended to a model id with colons, and
// several may be stacked in any order ("vendor/model:exacto:free"). Arbiter
// does not keep a list of them: a requested model is resolved to the DECLARED
// model it names by trying the exact string first, then stripping trailing
// ":segment"s one at a time until a declared name remains. The exact match
// comes first so a declared name that itself contains a colon (an Ollama tag
// like "llama3:8b") is never mistaken for base+variant.
//
// The full string — variants included — is what goes upstream and what gets
// recorded; the base is only used to answer "is this declared?" and "what
// does it cost?". Variants apply to real model names only, never to aliases
// (an alias need not resolve to a provider that understands them).

// ResolveModelVariant returns the declared base model m names and the variant
// segments stripped to reach it (empty when m matched exactly). ok is false
// when neither m nor any colon-truncated prefix of it is declared.
func ResolveModelVariant(m string, declared func(string) bool) (base string, variants []string, ok bool) {
	if m == "" {
		return "", nil, false
	}
	base = m
	for {
		if declared(base) {
			if base == m {
				return base, nil, true
			}
			return base, strings.Split(m[len(base)+1:], ":"), true
		}
		i := strings.LastIndexByte(base, ':')
		if i <= 0 {
			return "", nil, false
		}
		base = base[:i]
	}
}

// ModelDeclaredIn reports whether m, or m with its variant suffixes removed,
// is one of models.
func ModelDeclaredIn(models []string, m string) bool {
	_, _, ok := ResolveModelVariant(m, func(s string) bool {
		for _, d := range models {
			if d == s {
				return true
			}
		}
		return false
	})
	return ok
}

// FreeVariant is the variant segment that marks a model as served at no cost.
const FreeVariant = "free"

// HasVariant reports whether variants contains v.
func HasVariant(variants []string, v string) bool {
	for _, s := range variants {
		if s == v {
			return true
		}
	}
	return false
}
