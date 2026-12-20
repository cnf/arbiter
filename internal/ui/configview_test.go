package ui

import (
	"strings"
	"testing"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/internal/configref"
)

func loadRef(t *testing.T) *configref.Reference {
	t.Helper()
	ref, err := configref.Load()
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

// flatten walks the rendered tree in display order.
func flatten(nodes []cfgNode) []cfgLine {
	var out []cfgLine
	for _, n := range nodes {
		if !n.Group {
			out = append(out, n.Line)
		}
		out = append(out, flatten(n.Children)...)
	}
	return out
}

func findLine(t *testing.T, lines []cfgLine, path string) cfgLine {
	t.Helper()
	for _, l := range lines {
		if l.Path == path && l.Key != "" {
			return l
		}
	}
	t.Fatalf("no line with path %q", path)
	return cfgLine{}
}

// Every key the config sets is tied to its reference entry, including
// inside a component's config: block, whose shape depends on its type.
func TestAnnotateConfigDescribesKeys(t *testing.T) {
	yamlText := `version: "1.0"
providers:
  claude:
    type: anthropic
    endpoint: https://api.anthropic.com
    timeout: 30s
routers:
  - name: main
    type: policy
    config:
      rules:
        - when:
            domain: code
          target: coder
guardrails:
  pre:
    - name: limit
      type: rate_limit
      config:
        per_minute: 10
`
	lines := flatten(annotateConfig(yamlText, loadRef(t)))

	timeout := findLine(t, lines, "providers.claude.timeout")
	if !timeout.Known || !strings.Contains(timeout.Doc, "Request timeout") {
		t.Errorf("provider timeout not described: %+v", timeout)
	}
	claude := findLine(t, lines, "providers.claude")
	if !strings.HasPrefix(claude.Doc, "A name you chose.") {
		t.Errorf("a provider's name should be explained as a chosen name, got %q", claude.Doc)
	}
	domain := findLine(t, lines, "routers[].config.rules[].when.domain")
	if !strings.Contains(domain.Doc, "domain axis") {
		t.Errorf("policy when.domain not described through the type: policy variant: %+v", domain)
	}
	perMinute := findLine(t, lines, "guardrails.pre[].config.per_minute")
	if perMinute.Type != "whole number" || perMinute.Doc == "" {
		t.Errorf("rate_limit per_minute not described: %+v", perMinute)
	}
	cfg := findLine(t, lines, "guardrails.pre[].config")
	if cfg.Type != "settings for type rate_limit" {
		t.Errorf("config: block should name its variant, got %q", cfg.Type)
	}
}

// Keys a block could set but does not are listed as unset (hidden unless
// the user asks for them), so the page doubles as "what else is possible".
func TestAnnotateConfigListsUnsetOptions(t *testing.T) {
	lines := flatten(annotateConfig("version: \"1.0\"\nproviders:\n  p:\n    type: openai\n", loadRef(t)))
	retry := findLine(t, lines, "providers.p.retry_max")
	if !retry.Unset || retry.Doc == "" {
		t.Errorf("unset provider option should be listed with its doc: %+v", retry)
	}
	affinity := findLine(t, lines, "session_affinity")
	if !affinity.Unset {
		t.Errorf("an absent top-level block should be listed as unset: %+v", affinity)
	}
	typ := findLine(t, lines, "providers.p.type")
	if typ.Unset {
		t.Error("a set key must not be marked unset")
	}
}

// A list of mappings puts the dash on the first key only.
func TestAnnotateConfigListItemDash(t *testing.T) {
	lines := flatten(annotateConfig("routers:\n  - name: a\n    type: simple\n", loadRef(t)))
	name := findLine(t, lines, "routers[].name")
	typ := findLine(t, lines, "routers[].type")
	if !name.Dash || typ.Dash {
		t.Errorf("dash on first key only: name.Dash=%v type.Dash=%v", name.Dash, typ.Dash)
	}
	if typ.Indent != name.Indent+"  " {
		t.Errorf("second key should align under the first: %q vs %q", typ.Indent, name.Indent)
	}
}

// The page renders the annotated tree, still redacts the key, and keeps
// the plain YAML available.
func TestConfigHandlerAnnotated(t *testing.T) {
	h := newTestHandler()
	h.SetConfig(&config.Config{
		Version: "1.0",
		Providers: map[string]config.ProviderConfig{
			"claude": {Type: "anthropic", Endpoint: "https://api.anthropic.com", Key: "***", Models: []string{"claude-3-haiku"}},
		},
	})
	rec := serve(t, h, "GET", "/admin/ui/config", false)
	body := rec.Body.String()
	if strings.Contains(body, "***") {
		t.Fatal("annotated config page leaked a provider API key")
	}
	for _, want := range []string{`id="cfgTree"`, `data-path="providers.claude.endpoint"`, "Base URL of the upstream API", "plain YAML", "configview.js"} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
}
