package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/internal/logging"
	"github.com/cnf/arbiter/internal/pipeline"
	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/pkg/types"
)

// fakeCPAAt serves a CPA credentials listing with claude's 5h window at the
// given utilization, resetting in an hour.
func fakeCPAAt(t *testing.T, utilization string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"files":[{"name":"claude-main.json","provider":"claude","quota":{
			"observed_at":%q,
			"signals":{
				"Anthropic-Ratelimit-Unified-5h-Utilization":%q,
				"Anthropic-Ratelimit-Unified-5h-Status":"allowed",
				"Anthropic-Ratelimit-Unified-5h-Reset":%q
			}}}]}`,
			time.Now().UTC().Format(time.RFC3339),
			utilization,
			strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
	}))
}

// quotaGuardTrace builds the real pipeline over a policy router guarded on
// `quota_used_below: {"5h": 0.9}` against a fake CPA at utilization, waits for
// the tracker to see that reading, and returns the traced route's provider.
func quotaGuardTrace(t *testing.T, utilization string) string {
	t.Helper()
	// An empty model reaches rule matching: a declared model would route
	// literally and bypass the policy router — by design.
	return quotaTrace(t, utilization, "", `
routers:
  - name: "primary"
    type: "policy"
    config:
      rules:
        - when: { quota_used_below: { "5h": 0.9 } }
          provider: "sub"
        - when: {}
          provider: "metered"
`).Provider
}

// quotaTrace is the route a request for model gets from the real pipeline, with
// the providers sub (its 5h window at utilization) and metered, and routing as
// the rest of the config.
func quotaTrace(t *testing.T, utilization, model, routing string) types.Route {
	t.Helper()
	cpa := fakeCPAAt(t, utilization)
	defer cpa.Close()

	cfgPath := filepath.Join(t.TempDir(), "arbiter.yaml")
	yaml := `
providers:
  sub:
    type: "anthropic"
    endpoint: "http://localhost:1"
    models: ["sub-model"]
    billing: "subscription"
    quota:
      cliproxyapi:
        url: "` + cpa.URL + `"
        management_key: "k"
        poll_every: "10s"
  metered:
    type: "openai"
    endpoint: "http://localhost:2/v1"
    models: ["metered-model"]
` + routing + "\n"
	if err := os.WriteFile(cfgPath, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	logger := logging.NewStdoutLogger("error")
	quotas := newQuotaTracker(logger, nil)
	defer quotas.Stop()
	configureQuota(quotas, cfg)
	// Wait for the first poll so the reading the guard consults is real.
	want, _ := strconv.ParseFloat(utilization, 64)
	deadline := time.Now().Add(2 * time.Second)
	for {
		if u, ok := quotas.WindowUtilization("sub", "5h"); ok && u == want {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("tracker never observed the 5h window (%s) from the fake CPA", utilization)
		}
		time.Sleep(10 * time.Millisecond)
	}

	p, err := buildPipeline(cfg, logger, store.NoopWriter{}, pipeline.NewCooldownStore(), nil, quotas, nil)
	if err != nil {
		t.Fatalf("buildPipeline: %v", err)
	}
	tr := p.Trace(context.Background(), &types.NormalizedRequest{Model: model})
	if tr.Err != nil {
		t.Fatalf("Trace: %v", tr.Err)
	}
	return tr.Route
}

// #90 phase 3 end to end, through the real wiring: the tracker polls a fake
// CLIProxyAPI, and a policy rule guarded on `quota_used_below: {"5h": 0.9}`
// takes traffic while the window is under the threshold and is SKIPPED once it
// is at or over it, so the catch-all rule after it takes over. Both halves are
// asserted: without the under-threshold half, "no quota source at all" (which
// also skips the rule) would pass the test.
func TestQuotaGuardWiringTakesTrafficOffAFullSubscription(t *testing.T) {
	if got := quotaGuardTrace(t, "0.50"); got != "sub" {
		t.Errorf("at 50%% used: provider = %q, want sub (the guarded rule applies)", got)
	}
	if got := quotaGuardTrace(t, "0.95"); got != "metered" {
		t.Errorf("at 95%% used: provider = %q, want metered (the guarded rule must be skipped)", got)
	}
	if got := quotaGuardTrace(t, "0.90"); got != "metered" {
		t.Errorf("at exactly the 0.9 threshold: provider = %q, want metered (at the threshold is not below it)", got)
	}
}

// #157 end to end: a group member's quota_used_below, whether the client names
// the group or a rule targets it. Over the threshold the member is no fallback
// either.
func TestMemberQuotaGuardWiring(t *testing.T) {
	const routing = `
aliases:
  coding:
    type: "group"
    select: "ordered"
    members:
      - { provider: "sub", model: "sub-model", quota_used_below: { "5h": 0.9 } }
      - { provider: "metered", model: "metered-model" }
routers:
  - name: "primary"
    type: "policy"
    config:
      rules:
        - when: {}
          target: "coding"
`
	for _, model := range []string{"coding", ""} {
		if r := quotaTrace(t, "0.50", model, routing); r.Provider != "sub" || len(r.Fallbacks) != 1 || strings.Contains(r.Rationale, "quota") {
			t.Errorf("model %q at 50%% used: %s with %d fallbacks (%s), want sub with 1 and no quota note", model, r.Provider, len(r.Fallbacks), r.Rationale)
		}
		if r := quotaTrace(t, "0.95", model, routing); r.Provider != "metered" || len(r.Fallbacks) != 0 ||
			!strings.HasSuffix(r.Rationale, "metered/metered-model (skipped, over quota limit: sub/sub-model 5h 95% used)") {
			t.Errorf("model %q at 95%% used: %s with %d fallbacks (%s), want metered with none and sub named as skipped", model, r.Provider, len(r.Fallbacks), r.Rationale)
		}
	}
}
