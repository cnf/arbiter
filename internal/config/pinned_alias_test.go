package config

import (
	"strings"
	"testing"
)

const pinnedChainModels = `"claude-opus-5-6", "claude-sonnet-5-6"`

// A pinned alias naming another pinned alias loads as that alias's target, so
// the router only ever sees a configured provider (#161).
func TestPinnedAliasNamingPinnedAlias(t *testing.T) {
	aliases := opusAlias + `
  inner: { type: "pinned", provider: "claude", model: "claude-sonnet-5-6" }
  bare: { type: "pinned", provider: "claude" }
  outer: { type: "pinned", provider: "inner" }
  a-far: { type: "pinned", provider: "outer" }
  z-far: { type: "pinned", provider: "outer" }
  own-model: { type: "pinned", provider: "inner", model: "claude-opus-5-6" }
  via-own-model: { type: "pinned", provider: "own-model" }
  via-latest: { type: "pinned", provider: "opus" }
  via-bare: { type: "pinned", provider: "bare" }
`
	cfg := loadConfigOK(t, latestConfig(pinnedChainModels, aliases))
	for name, want := range map[string]string{
		"outer":         "claude-sonnet-5-6",
		"a-far":         "claude-sonnet-5-6",
		"z-far":         "claude-sonnet-5-6",
		"own-model":     "claude-opus-5-6",
		"via-own-model": "claude-opus-5-6",
		"via-latest":    "claude-opus-5-6",
		"via-bare":      "", // the router sends the provider's first model
	} {
		a := cfg.Aliases[name]
		if a.Type != "pinned" || a.Provider != "claude" || a.Model != want {
			t.Errorf("%s resolved to %s %s/%s, want pinned claude/%s", name, a.Type, a.Provider, a.Model, want)
		}
	}
	if m := cfg.Aliases["via-latest"].Match; m != "" {
		t.Errorf("via-latest match = %q, want only the latest alias to carry it", m)
	}
}

// What the router could not resolve is refused at load, and the error names
// the alias that is wrong, not one that reaches it (#161).
func TestAliasNamingUnusableAliasRejected(t *testing.T) {
	const others = `
  auto: { force: {} }
  pool: { type: "group", members: [{ provider: "claude" }] }
`
	for _, tc := range []struct{ name, aliases, want string }{
		{"pinned to group", `x: { type: "pinned", provider: "pool" }`, `alias "x": a pinned alias cannot name the group alias "pool"`},
		{"pinned to force", `x: { type: "pinned", provider: "auto" }`, `alias "x": cannot name the force alias "auto"`},
		{"group member to force", `x: { type: "group", members: [{ provider: "claude" }, { provider: "auto" }] }`, `alias "x": cannot name the force alias "auto"`},
		{"group through a pinned alias", "outer: { type: pinned, provider: x }\n  x: { type: pinned, provider: pool }", `alias "x": a pinned alias cannot name`},
		{"pinned cycle", "x: { type: pinned, provider: y }\n  y: { type: pinned, provider: x }", "cycle detected"},
		{"pinned to itself", `x: { type: "pinned", provider: "x" }`, "cycle detected"},
		{"undeclared model on the outer alias", "x: { type: pinned, provider: inner, model: nope }\n  inner: { type: pinned, provider: claude }", `alias "x": member model "nope" is not declared`},
		{"undeclared model on the inner alias", "outer: { type: pinned, provider: x }\n  x: { type: pinned, provider: claude, model: nope }", `alias "x": member model "nope" is not declared`},
		{"unconfigured provider on the inner alias", "outer: { type: pinned, provider: x }\n  x: { type: pinned, provider: nope }", `alias "x": member provider "nope" is not configured`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := loadConfig(t, latestConfig(pinnedChainModels, others+"  "+tc.aliases+"\n"))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want one containing %q", err, tc.want)
			}
		})
	}
}
