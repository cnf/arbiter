package config

import (
	"strings"
	"testing"
)

// latestConfig is a provider listing two opus generations, newest first, with
// an unrelated model ahead of them and an embedder that also fits "claude-*".
func latestConfig(models, aliases string) string {
	return `
version: "1.0"
providers:
  claude:
    type: "openai-chat"
    endpoint: "https://example.com/v1"
    models: [` + models + `]
    embeddings: ["claude-embed-1"]
routers:
  - name: "primary"
    type: "simple"
    config:
      default_provider: "claude"
aliases:
` + aliases
}

const opusAlias = `
  opus: { type: "latest", provider: "claude", match: "claude-opus-*" }
`

func TestLatestAliasTakesFirstMatchInListOrder(t *testing.T) {
	for _, tc := range []struct{ name, models, want string }{
		{"newest listed first", `"claude-sonnet-5-6", "claude-opus-5-6", "claude-opus-5-5"`, "claude-opus-5-6"},
		// List order decides, not the version in the name.
		{"older listed first", `"claude-opus-5-5", "claude-opus-5-6"`, "claude-opus-5-5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := loadConfigOK(t, latestConfig(tc.models, opusAlias)).Aliases["opus"]
			if a.Type != "pinned" || a.Provider != "claude" || a.Model != tc.want {
				t.Errorf("resolved to %s %s/%s, want pinned claude/%s", a.Type, a.Provider, a.Model, tc.want)
			}
			if a.Match != "claude-opus-*" {
				t.Errorf("match = %q, want it kept for the UI", a.Match)
			}
		})
	}
}

// Adding a model is the one edit that moves the alias, and it must show up as
// a new config epoch, since requests now go to a different model.
func TestLatestAliasFollowsAnAddedModel(t *testing.T) {
	before := loadConfigOK(t, latestConfig(`"claude-opus-5-5"`, opusAlias))
	after := loadConfigOK(t, latestConfig(`"claude-opus-5-6", "claude-opus-5-5"`, opusAlias))
	if got := after.Aliases["opus"].Model; got != "claude-opus-5-6" {
		t.Errorf("model = %q, want claude-opus-5-6", got)
	}
	if before.Epoch() == after.Epoch() {
		t.Error("epoch did not change")
	}
}

// Other aliases can name a latest alias, like any pinned one.
func TestLatestAliasAsGroupMember(t *testing.T) {
	loadConfigOK(t, latestConfig(`"claude-opus-5-6"`, opusAlias+`
  best:
    type: "group"
    select: "ordered"
    members: [{ provider: "opus" }]
`))
}

func TestLatestAliasRejected(t *testing.T) {
	for _, tc := range []struct{ name, alias, want string }{
		{"no match", `x: { type: "latest", provider: "claude" }`, "needs match"},
		{"nothing fits", `x: { type: "latest", provider: "claude", match: "gpt-*" }`, "fits none of provider"},
		{"embeddings are not searched", `x: { type: "latest", provider: "claude", match: "claude-embed-*" }`, "fits none of provider"},
		{"model set too", `x: { type: "latest", provider: "claude", match: "claude-*", model: "claude-opus-5-6" }`, "must not also set model"},
		{"unknown provider", `x: { type: "latest", provider: "nope", match: "claude-*" }`, "needs a configured provider"},
		{"missing provider", `x: { type: "latest", match: "claude-*" }`, "needs a configured provider"},
		{"match on pinned", `x: { type: "pinned", provider: "claude", model: "claude-opus-5-6", match: "claude-*" }`, "match needs type"},
		{"match on force", `x: { force: {}, match: "claude-*" }`, "match needs type"},
		{"force and latest", `x: { force: {}, type: "latest", provider: "claude", match: "claude-*" }`, "force alias must not also set type"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := loadConfig(t, latestConfig(`"claude-opus-5-6"`, "  "+tc.alias+"\n"))
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), `alias "x"`) {
				t.Errorf("err = %v, want one naming the alias and containing %q", err, tc.want)
			}
		})
	}
}

// A group may not mix chat and embedding models, also when a member reaches
// one through an alias: it would be a fallback for chat requests.
func TestGroupMixingThroughAliasRejected(t *testing.T) {
	err := loadConfig(t, latestConfig(`"claude-opus-5-6"`, opusAlias+`
  embedder: { type: "pinned", provider: "claude", model: "claude-embed-1" }
  mixed:
    type: "group"
    members: [{ provider: "opus" }, { provider: "embedder" }]
`))
	if err == nil || !strings.Contains(err.Error(), "with chat members") {
		t.Errorf("err = %v, want the mixed group refused", err)
	}
}

// A classifier's model: takes a real model name. Naming an alias there says to
// use alias:, and the error is located on the model: line.
func TestClassifierModelNamingAliasHintsAtAliasKey(t *testing.T) {
	const keywords = `
classifiers:
  - name: "kw"
    type: "heuristic"
    axis: "domain"
    config: { keywords: { code: ["write"] } }
`
	for _, tc := range []struct{ name, classifier string }{
		{"llm", `  - name: "ask"
    type: "llm"
    axis: "domain"
    config:
      model: "opus"
      labels: ["code", "chat"]
      fallback: "kw"
`},
		{"decisions", `  - name: "ask"
    type: "decisions"
    config:
      model: "opus"
      questions: { q: { type: "boolean" } }
      fallback: "kw"
`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := latestConfig(`"claude-opus-5-6"`, opusAlias+keywords+tc.classifier)
			err := loadConfig(t, raw)
			if err == nil || !strings.Contains(err.Error(), `"opus" is an alias; write alias: "opus" instead`) {
				t.Fatalf("err = %v, want the alias: hint", err)
			}
			line := LocateError([]byte(raw), err.Error())
			if got := strings.Split(raw, "\n")[max(line-1, 0)]; !strings.Contains(got, `model: "opus"`) {
				t.Errorf("located at line %d (%q), want the model: line", line, got)
			}
		})
	}

	// The same classifier with alias: loads.
	loadConfigOK(t, latestConfig(`"claude-opus-5-6"`, opusAlias+keywords+`  - name: "ask"
    type: "llm"
    axis: "domain"
    config: { alias: "opus", labels: ["code", "chat"], fallback: "kw" }
`))
}
