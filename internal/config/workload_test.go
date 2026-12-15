package config

import (
	"strings"
	"testing"
)

// A config written before cost_class was removed must still load: every use
// of the axis is ignored, and each one is reported in Deprecations.
func TestRemovedCostClassLoadsAndIsReported(t *testing.T) {
	cfg := loadConfigOK(t, decisionsBase+`
  budget:
    force: { cost_class: ["budget"], domain: ["chat"] }
classifiers:`+domainHeuristic+`
  - name: "cost-heuristic"
    type: "heuristic"
    axis: "cost_class"
    config:
      keywords: { budget: ["cheap"] }
  - name: "mixed-decisions"
    type: "decisions"
    config:
      alias: "jev"
      questions:
        cost_class:
          axis: "cost_class"
          type: "noul"
          value: "free"
        workload:
          axis: "workload"
          type: "noul"
          value: "one-shot"
      fallback: "domain-heuristic"
  - name: "cost-only-decisions"
    type: "decisions"
    config:
      alias: "jev"
      questions:
        cost_class:
          axis: "cost_class"
          type: "noul"
          value: "free"
      fallback: "domain-heuristic"
`)
	names := classifierNames(cfg.Classifiers)
	if strings.Join(names, ",") != "domain-heuristic,mixed-decisions" {
		t.Errorf("classifiers = %v, want the cost_class-only ones dropped", names)
	}
	for _, cc := range cfg.Classifiers {
		if cc.Name != "mixed-decisions" {
			continue
		}
		qs := cc.Config["questions"].(map[string]interface{})
		if _, ok := qs["cost_class"]; ok || len(qs) != 1 {
			t.Errorf("mixed-decisions questions = %v, want only workload left", qs)
		}
	}
	if f := cfg.Aliases["budget"].Force; len(f) != 1 || f["domain"] == nil {
		t.Errorf("alias force = %v, want only domain left", f)
	}

	joined := strings.Join(cfg.Deprecations, "\n")
	for _, want := range []string{`"cost-heuristic"`, `"mixed-decisions": question "cost_class"`, `"cost-only-decisions" has no questions left`, `alias "budget"`} {
		if !strings.Contains(joined, want) {
			t.Errorf("Deprecations missing %s:\n%s", want, joined)
		}
	}
}

// A policy rule on the removed axis fails load (unlike a classifier, which is
// ignored with a warning): the rule cannot be dropped or narrowed safely.
func TestRemovedCostClassWhenRuleFailsLoad(t *testing.T) {
	for _, key := range []string{"cost_class", "cost_sensitivity"} {
		err := loadConfig(t, strings.Replace(decisionsBase, `routers:
  - name: "primary"`, `routers:
  - name: "rules"
    type: "policy"
    config:
      rules:
        - when: { domain: "chat", `+key+`: "budget" }
          provider: "claude"
  - name: "primary"`, 1)+`
classifiers:`+domainHeuristic)
		if err == nil || !strings.Contains(err.Error(), `router "rules" rule 0`) || !strings.Contains(err.Error(), "use `workload`") {
			t.Errorf("%s: want a load error naming the rule and workload, got %v", key, err)
		}
	}
}

func TestWorkloadVocabularyIsClosed(t *testing.T) {
	cases := map[string]string{
		"heuristic keyword group": `
  - name: "w"
    type: "heuristic"
    axis: "workload"
    config:
      keywords: { long_haul: ["refactor"] }`,
		"decisions noul value": `
  - name: "w"
    type: "decisions"
    config:
      alias: "jev"
      questions:
        w:
          axis: "workload"
          type: "noul"
          value: "batch"
      fallback: "domain-heuristic"`,
		"decisions choice label": `
  - name: "w"
    type: "decisions"
    config:
      alias: "jev"
      questions:
        w:
          axis: "workload"
          labels: { one-shot: "a", marathon: "b" }
      fallback: "domain-heuristic"`,
	}
	for name, classifier := range cases {
		err := loadConfig(t, decisionsBase+`
classifiers:`+domainHeuristic+classifier+"\n")
		if err == nil || !strings.Contains(err.Error(), "is not a workload") || !strings.Contains(err.Error(), "one-shot, interactive, extended, agentic") {
			t.Errorf("%s: want a closed-vocabulary error listing the values, got %v", name, err)
		}
	}

	err := loadConfig(t, decisionsBase+`
  w:
    force: { workload: ["huge"] }
classifiers:`+domainHeuristic)
	if err == nil || !strings.Contains(err.Error(), `alias "w" force`) {
		t.Errorf("force: want a closed-vocabulary error, got %v", err)
	}
}

func TestWorkloadAcceptsKnownValuesAndEscape(t *testing.T) {
	loadConfigOK(t, decisionsBase+`
  agent:
    force: { workload: ["agentic"] }
classifiers:`+domainHeuristic+`
  - name: "w"
    type: "decisions"
    config:
      alias: "jev"
      questions:
        w:
          axis: "workload"
          labels: { one-shot: "a", interactive: "b", extended: "c", agentic: "d", none: "nothing fits" }
          escape: "none"
      fallback: "domain-heuristic"
`)
}
