package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/config"
	arbiterhttp "github.com/cnf/arbiter/internal/http"
	"github.com/cnf/arbiter/internal/logging"
	"github.com/cnf/arbiter/internal/pipeline"
	"github.com/cnf/arbiter/internal/quota"
	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/internal/ui"
)

// spentTwo is a store in which provider "p" has cost $2 today and this month.
type spentTwo struct{}

func (spentTwo) SpendSince(context.Context, time.Time) (map[string]float64, error) {
	return map[string]float64{"p": 2}, nil
}

func (spentTwo) RequestsSince(context.Context, time.Time) (map[string]map[string]int, error) {
	return nil, nil
}

type noQuota struct{}

func (noQuota) Snapshots() []quota.Snapshot { return nil }

// #156 end to end through the real routes: a request refused at a cap goes
// through once the cap is raised, a reload keeps the raise, and clearing it
// refuses again.
func TestCapRaiseWiring(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"id":"x","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "arbiter.yaml")
	body := fmt.Sprintf(`
version: "1.0"
budget: { month: 100 }
providers:
  p: { type: "openai", endpoint: "%s", models: ["m"], budget: { month: 2 } }
  free: { type: "openai", endpoint: "%s", models: ["n"] }
routers:
  - name: "r"
    type: "simple"
    config: { default_provider: "p" }
`, srv.URL, srv.URL)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	logger := logging.NewStdoutLogger("error")
	ledger := pipeline.NewUsageLedger()
	if err := ledger.Seed(context.Background(), spentTwo{}); err != nil {
		t.Fatal(err)
	}
	p, err := buildPipeline(cfg, logger, store.NoopWriter{}, nil, nil, nil, ledger)
	if err != nil {
		t.Fatalf("buildPipeline: %v", err)
	}
	h := arbiterhttp.NewHandler(arbiterhttp.NewRuntime(p, configuredModels(cfg), ""), logger)
	adminUI := ui.New(nil, logger)
	adminUI.SetConfig(cfg)
	adminUI.SetLedger(ledger)
	admin := arbiterhttp.NewAdminHandler(func(ctx context.Context) error {
		return reload(ctx, path, h, logger, store.NoopWriter{}, nil, nil, adminUI, nil, ledger)
	}, logger)
	admin.SetCaps(adminUI.CapMeters, ledger)
	stats := arbiterhttp.NewStatsHandler(nil, logger)
	stats.SetQuota(noQuota{})
	stats.SetCaps(adminUI.CapMeters)
	const gate = "X-Forwarded-User"
	r := newRouter(h, admin, stats, adminUI, gate, "")

	do := func(method, target, body, contentType string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set(gate, "op")
		req.Header.Set("Content-Type", contentType)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	chat := func() *httptest.ResponseRecorder {
		return do("POST", "/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":"hello"}]}`, "application/json")
	}
	post := func(target string, params url.Values) *httptest.ResponseRecorder {
		return do("POST", target, params.Encode(), "application/x-www-form-urlencoded")
	}
	month := func(provider, limit string) url.Values {
		return url.Values{"provider": {provider}, "period": {"month"}, "limit": {limit}}
	}
	providerCap := func(rec *httptest.ResponseRecorder) arbiterhttp.CapUse {
		t.Helper()
		var rep struct{ Caps []arbiterhttp.CapUse }
		if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
			t.Fatalf("decode %s: %v", rec.Body, err)
		}
		for _, c := range rep.Caps {
			if c.Provider == "p" {
				return c
			}
		}
		t.Fatalf("no cap for p in %s", rec.Body)
		return arbiterhttp.CapUse{}
	}

	if rec := chat(); rec.Code != 402 || !strings.Contains(rec.Body.String(), "POST /admin/caps/raise") {
		t.Fatalf("at the cap: %d %s, want a 402 that says how to go on", rec.Code, rec.Body)
	}

	for name, params := range map[string]url.Values{
		"unknown provider":       month("nope", "5"),
		"provider with no cap":   month("free", "5"),
		"provider left out":      {"period": {"month"}, "limit": {"500"}},
		"period with no cap":     {"provider": {"p"}, "period": {"day"}, "limit": {"5"}},
		"unknown period":         {"provider": {"p"}, "period": {"minute"}, "limit": {"5"}},
		"not a number":           month("p", "lots"),
		"no limit":               month("p", ""),
		"NaN":                    month("p", "NaN"),
		"infinite":               month("p", "Inf"),
		"negative":               month("p", "-5"),
		"at the configured cap":  month("p", "2"),
		"below the total budget": month("", "50"),
	} {
		if rec := post("/admin/caps/raise", params); rec.Code != 400 {
			t.Errorf("%s: %d %s, want a 400", name, rec.Code, rec.Body)
		}
	}
	if rec := post("/admin/caps/clear", month("nope", "")); rec.Code != 400 {
		t.Errorf("clearing an unknown provider: %d, want a 400", rec.Code)
	}
	if rec := chat(); rec.Code != 402 || hits.Load() != 0 {
		t.Fatalf("after rejected raises: %d with %d hits, want still a 402", rec.Code, hits.Load())
	}

	rec := post("/admin/caps/raise", month("p", "3"))
	if rec.Code != 200 {
		t.Fatalf("raise: %d %s", rec.Code, rec.Body)
	}
	if c := providerCap(rec); c.Limit != 3 || !c.Raised || c.Reached {
		t.Errorf("raise answered %+v, want a raised limit of 3, not reached", c)
	}
	if !strings.Contains(rec.Body.String(), "restarting Arbiter drops it") {
		t.Errorf("the answer does not say a restart drops the raise: %s", rec.Body)
	}
	if rec := chat(); rec.Code != 200 || hits.Load() != 1 {
		t.Fatalf("after the raise: %d %s, want it served", rec.Code, rec.Body)
	}

	if rec := do("POST", "/admin/reload", "", ""); rec.Code != 200 {
		t.Fatalf("reload: %d %s", rec.Code, rec.Body)
	}
	if c := providerCap(do("GET", "/admin/quota", "", "")); c.Limit != 3 || !c.Raised {
		t.Errorf("/admin/quota after a reload = %+v, want the raise kept", c)
	}
	if rec := chat(); rec.Code != 200 {
		t.Fatalf("after a reload: %d %s, want it served", rec.Code, rec.Body)
	}

	// The query string works too.
	if rec := do("POST", "/admin/caps/clear?provider=p&period=month", "", ""); rec.Code != 200 || providerCap(rec).Raised || !strings.Contains(rec.Body.String(), `"cleared"`) {
		t.Errorf("clear: %d %s", rec.Code, rec.Body)
	}
	if rec := post("/admin/caps/clear", month("p", "")); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"not raised"`) {
		t.Errorf("second clear: %d %s, want it to say nothing was raised", rec.Code, rec.Body)
	}
	if rec := chat(); rec.Code != 402 {
		t.Errorf("after clearing: %d, want a 402 again", rec.Code)
	}

	for _, target := range []string{"/admin/caps/raise", "/admin/caps/clear"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest("POST", target, nil))
		if rec.Code != 401 {
			t.Errorf("ungated POST %s = %d, want 401", target, rec.Code)
		}
		if rec := do("GET", target+"?provider=p&period=month&limit=3", "", ""); rec.Code == 200 {
			t.Errorf("GET %s was accepted; it must be POST-only", target)
		}
	}
}
