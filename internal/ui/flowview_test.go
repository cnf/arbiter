package ui

import (
	"os"
	"strings"
	"testing"

	"github.com/cnf/arbiter/internal/config"
)

func loadFlowConfig(t *testing.T, yaml string) *config.Config {
	t.Helper()
	path := t.TempDir() + "/arbiter.yaml"
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	return cfg
}

const flowYAML = `
version: "1.0"
providers:
  claude:
    type: anthropic
    endpoint: https://api.anthropic.com
    models: ["opus", "haiku"]
  local:
    type: ollama
    endpoint: http://localhost:11434/v1
    models: ["llama"]
aliases:
  cheap: { type: pinned, provider: claude, model: haiku }
  newest: { type: latest, provider: claude, match: "op*" }
  coding: { force: { domain: ["code"] }, request_kind: subagent }
  big: { force: {}, context_window: 100000, context_window_mode: fit }
model_catalog:
  - { provider: claude, model: opus, input_cost_per_mtok: 15, output_cost_per_mtok: 75, max_input_tokens: 200000 }
classifiers:
  - name: kw
    type: heuristic
    axis: domain
    config:
      keywords: { code: ["write"], chat: ["hello"] }
  - name: title
    type: heuristic
    config:
      match: "You are a title generator"
      request_kind: title
      decisive: true
session_affinity:
  no_pin: ["title"]
routers:
  - name: main
    type: policy
    config:
      rules:
        - when: { request_kind: title }
          target: cheap
        - set: { effort: low }
        - when: {}
          provider: claude
          model: opus
        - when: { domain: chat }
          provider: local
routing:
  fallback_providers: ["local"]
guardrails:
  pre:
    - name: limit
      type: rate_limit
      config: { per_minute: 30 }
`

// The flow states, from config alone, what each model name does, what each
// classifier can produce, and which rule sends what where.
func TestBuildFlow(t *testing.T) {
	v := buildFlow(loadFlowConfig(t, flowYAML))

	names := map[string]flowName{}
	for _, n := range v.Names {
		names[n.Name] = n
	}
	if n := names["cheap"]; n.Kind != "pinned" || n.Effect != "always claude / haiku" {
		t.Errorf("pinned alias: %+v", n)
	}
	if n := names["newest"]; n.Kind != "latest" || n.Effect != "first model matching op*, now claude / opus" {
		t.Errorf("latest alias: %+v", n)
	}
	if n := names["coding"]; n.Kind != "force" || !strings.Contains(n.Effect, "domain=code") || n.Kinds != "subagent" {
		t.Errorf("force alias: %+v", n)
	}
	if n := names["big"]; strings.HasPrefix(n.Effect, "sets ,") || !strings.HasPrefix(n.Effect, "classify + rules") {
		t.Errorf("force alias with no forced labels: %+v", n)
	}
	if n := names["3 real model names"]; n.Kind != "model" {
		t.Errorf("real models summary missing: %+v", v.Names)
	}

	if got := v.Classifiers[0].Produces; strings.Join(got, ",") != "chat,code" {
		t.Errorf("keyword classifier produces %v, want chat,code", got)
	}
	// A match that only records a request kind fills no axis.
	if c := v.Classifiers[1]; c.Axis != "request_kind" || strings.Join(c.Produces, ",") != "title" || !strings.Contains(strings.Join(c.Notes, " | "), "decisive") {
		t.Errorf("request-kind matcher: %+v", c)
	}

	rules := v.Routers[0].Rules
	if rules[0].When != "request_kind = title" || rules[0].Target != "cheap" {
		t.Errorf("rule 1: %+v", rules[0])
	}
	if rules[1].Target != "(shapes only, keeps matching)" || rules[1].Set != "effort=low" || rules[1].Shadowed {
		t.Errorf("shape-only rule must not end matching: %+v", rules[1])
	}
	if rules[2].When != "always" || rules[2].Shadowed {
		t.Errorf("catch-all rule: %+v", rules[2])
	}
	if !rules[3].Shadowed {
		t.Errorf("rule after a catch-all must be marked never reached: %+v", rules[3])
	}
	if len(v.Warnings) != 1 || !strings.Contains(v.Warnings[0], "rule 3 matches every request") {
		t.Errorf("warnings = %v", v.Warnings)
	}
	if strings.Join(v.Affinity.NoPin, ",") != "title" || v.Affinity.TTL != "25h" {
		t.Errorf("affinity: %+v", v.Affinity)
	}
	if len(v.Pre) != 1 || v.Pre[0].Summary != "limits requests to 30/min" {
		t.Errorf("pre guardrails: %+v", v.Pre)
	}
}

// The flow renders on the config page above the annotated YAML.
func TestConfigPageShowsFlow(t *testing.T) {
	h := newTestHandler()
	h.SetConfig(loadFlowConfig(t, flowYAML))
	body := serve(t, h, "GET", "/admin/ui/config", false).Body.String()
	for _, want := range []string{"what this config does", "always claude / haiku", "(never reached)", `data-jump="classifiers"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if strings.Index(body, "what this config does") > strings.Index(body, `id="cfgTree"`) {
		t.Error("the flow should come before the annotated config")
	}
}

// #132: a rule's no_pin shows with its set, and a no_pin-only rule keeps
// matching, so a `when: {}` one is not a catch-all.
func TestBuildFlowShowsNoPin(t *testing.T) {
	yaml := strings.Replace(flowYAML, `        - set: { effort: low }
`, `        - set: { effort: low }
        - when: {}
          no_pin: true
`, 1)
	v := buildFlow(loadFlowConfig(t, yaml))
	r := v.Routers[0].Rules[2]
	if r.Target != "(shapes only, keeps matching)" || r.Set != "no_pin" || r.Shadowed {
		t.Errorf("no_pin-only rule: %+v", r)
	}
	if len(v.Warnings) != 1 || !strings.Contains(v.Warnings[0], "rule 4 matches every request") {
		t.Errorf("warnings = %v, want only the provider catch-all (rule 4)", v.Warnings)
	}
}
