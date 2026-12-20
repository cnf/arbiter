package main

import (
	"strings"
	"testing"

	"github.com/cnf/arbiter/internal/classifier"
	"github.com/cnf/arbiter/internal/config"
)

func llmClassifierConfig(set interface{}) config.ClassifierConfig {
	cfg := map[string]interface{}{
		"model":    "m",
		"labels":   []interface{}{"chat", "code_generation"},
		"fallback": "h",
	}
	if set != nil {
		cfg["set"] = set
	}
	return config.ClassifierConfig{Name: "domain-llm", Type: "llm", Config: cfg}
}

// The classifier's `set:` reaches the built classifier, attributed to it, so
// a classification call to a think-by-default model can turn thinking off.
func TestBuildLLMClassifierReadsSet(t *testing.T) {
	byName := map[string]classifier.Classifier{"h": classifier.NewHeuristicClassifier("h", "", map[string][]string{"chat": {"hi"}})}
	c, err := buildLLMClassifier(llmClassifierConfig(map[string]interface{}{"thinking": "disabled", "effort": "low"}), nil, nil, nil, byName)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	s := c.(*classifier.LLMClassifier).Shaping()
	if s == nil || s.Thinking.Value != "disabled" || s.Effort.Value != "low" {
		t.Fatalf("shaping = %+v, want thinking disabled, effort low", s)
	}
	if s.Thinking.Rule != `classifier "domain-llm"` {
		t.Errorf("rule = %q, want the classifier named", s.Thinking.Rule)
	}
}

// Same strictness as a rule's set: a typo must fail the load, not silently
// leave thinking on.
func TestBuildLLMClassifierRejectsBadSet(t *testing.T) {
	byName := map[string]classifier.Classifier{"h": classifier.NewHeuristicClassifier("h", "", map[string][]string{"chat": {"hi"}})}
	_, err := buildLLMClassifier(llmClassifierConfig(map[string]interface{}{"thinking": "off"}), nil, nil, nil, byName)
	if err == nil || !strings.Contains(err.Error(), `classifier "domain-llm"`) {
		t.Fatalf("err = %v, want a set.thinking error naming the classifier", err)
	}
}

func TestBuildLLMClassifierWithoutSetHasNoShaping(t *testing.T) {
	byName := map[string]classifier.Classifier{"h": classifier.NewHeuristicClassifier("h", "", map[string][]string{"chat": {"hi"}})}
	c, err := buildLLMClassifier(llmClassifierConfig(nil), nil, nil, nil, byName)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if s := c.(*classifier.LLMClassifier).Shaping(); s != nil {
		t.Fatalf("shaping = %+v, want nil", s)
	}
}
