package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/pkg/types"
)

// dryRunConfig points every provider at srv, so any upstream call — a
// classifier's or the routed request's — is counted.
func dryRunConfig(t *testing.T, srv string) *config.Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "arbiter.yaml")
	if err := os.WriteFile(path, []byte(`
providers:
  up:
    type: "openai"
    endpoint: "`+srv+`"
    models: ["big", "small", "judge"]
  dec:
    type: "openai"
    endpoint: "`+srv+`"
    decisions_url: "`+srv+`"
    decisions: ["decider"]
aliases:
  cheap: { type: "pinned", provider: "up", model: "small" }
  classify: { type: "pinned", provider: "up", model: "judge" }
  coding: { force: { domain: ["code"] } }
classifiers:
  - name: "title"
    type: "heuristic"
    config:
      match: "You are a title generator"
      request_kind: "title"
      decisive: true
  - name: "kw"
    type: "heuristic"
    axis: "domain"
    config:
      keywords: { code: ["refactor"], chat: ["hello"] }
  - name: "domain-llm"
    type: "llm"
    axis: "domain"
    only_if_unset: true
    config:
      alias: "classify"
      labels: ["code", "chat", "research"]
      fallback: "kw"
  - name: "difficulty"
    type: "decisions"
    config:
      model: "decider"
      fallback: "kw"
      questions:
        level:
          type: "score"
          axis: "difficulty"
          levels: ["easy", "hard"]
routers:
  - name: "rules"
    type: "policy"
    config:
      rules:
        - when: { request_kind: "title" }
          target: "cheap"
        - when: { domain: "research", difficulty: "hard" }
          provider: "up"
          model: "big"
          set: { effort: "high" }
        - when: { domain: "unmatched" }
          target: { stop: { error: 406, message: "no such domain here" } }
        - when: {}
          target: "cheap"
`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	return cfg
}

func newDryRunUpstream(t *testing.T) (*httptest.Server, *atomic.Int32) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "a dry run must not call upstream", http.StatusTeapot)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func userReq(model, system, text string) *types.NormalizedRequest {
	return &types.NormalizedRequest{
		Model: model, SystemPrompt: system,
		Messages: []types.Message{{Role: "user", Content: []types.ContentBlock{types.TextBlock(text)}}},
	}
}

// The dry run follows the real routing code: supplied labels reach the
// rules, a decisive match short-circuits, a stop rule refuses — and none of
// it sends a single request upstream.
func TestDryRunTracesWithoutUpstreamTraffic(t *testing.T) {
	srv, calls := newDryRunUpstream(t)
	cfg := dryRunConfig(t, srv.URL)
	ctx := context.Background()

	// Supplied answers drive the rule: research + hard -> up/big, effort set.
	tr, err := dryRun(ctx, cfg, userReq("coding", "", "compare these papers"), map[string]map[string]string{
		"domain-llm": {"domain": "research"},
		"difficulty": {"difficulty": "hard"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The force alias coding sets domain=code AFTER classification, so the
	// supplied research label is overridden: the real precedence.
	if tr.Err != nil || tr.Route.Model != "small" || tr.Signals.Domain != "code" {
		t.Errorf("force alias must override the supplied domain: route=%+v sig=%+v err=%v", tr.Route, tr.Signals, tr.Err)
	}

	tr, _ = dryRun(ctx, cfg, userReq("", "", "compare these papers"), map[string]map[string]string{
		"domain-llm": {"domain": "research"},
		"difficulty": {"difficulty": "hard"},
	})
	if tr.Err != nil || tr.Route.Model != "big" || tr.Route.Shaping == nil || tr.Route.Shaping.Effort.Value != "high" {
		t.Errorf("supplied labels should match the research rule: route=%+v err=%v", tr.Route, tr.Err)
	}
	if len(tr.Classifiers) != 4 {
		t.Errorf("all four classifiers should report a step, got %d", len(tr.Classifiers))
	}

	// only_if_unset: kw sets domain from "hello", so domain-llm is skipped.
	tr, _ = dryRun(ctx, cfg, userReq("", "", "hello there"), nil)
	if !tr.Classifiers[2].Skipped {
		t.Errorf("domain-llm should be skipped once kw set the domain: %+v", tr.Classifiers[2])
	}

	// A decisive match ends classification: one step, title rule.
	tr, _ = dryRun(ctx, cfg, userReq("", "You are a title generator", "hi"), nil)
	if len(tr.Classifiers) != 1 || !tr.Classifiers[0].Decisive || tr.Route.Model != "small" {
		t.Errorf("decisive title match: steps=%+v route=%+v", tr.Classifiers, tr.Route)
	}

	// A supplied escape fills unmatched and hits the stop rule.
	tr, _ = dryRun(ctx, cfg, userReq("", "", "something"), map[string]map[string]string{"domain-llm": {"domain": ""}})
	if !tr.Stop || tr.Err == nil || !strings.Contains(tr.Err.Error(), "no such domain here") {
		t.Errorf("escape -> unmatched -> stop rule: stop=%v err=%v", tr.Stop, tr.Err)
	}

	// A real model name routes directly. It is still classified (for the
	// record, on a first turn), but the labels do not choose the route.
	tr, _ = dryRun(ctx, cfg, userReq("big", "", "hi"), nil)
	if !tr.ByName || tr.Route.Model != "big" {
		t.Errorf("literal model: byName=%v route=%+v", tr.ByName, tr.Route)
	}
	// A pinned alias routes by name and is not classified at all.
	tr, _ = dryRun(ctx, cfg, userReq("cheap", "", "hi"), nil)
	if !tr.ByName || tr.Classified || tr.Route.Model != "small" {
		t.Errorf("pinned alias: byName=%v classified=%v route=%+v", tr.ByName, tr.Classified, tr.Route)
	}
	// A force alias does not: rules decide.
	tr, _ = dryRun(ctx, cfg, userReq("coding", "", "hi"), nil)
	if tr.ByName {
		t.Error("a force alias is routed by the rules, not by its name")
	}

	if n := calls.Load(); n != 0 {
		t.Fatalf("a dry run sent %d request(s) upstream", n)
	}
}
