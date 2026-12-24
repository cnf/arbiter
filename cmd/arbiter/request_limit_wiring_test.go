package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cnf/arbiter/internal/config"
	arbiterhttp "github.com/cnf/arbiter/internal/http"
	"github.com/cnf/arbiter/internal/logging"
	"github.com/cnf/arbiter/internal/pipeline"
	"github.com/cnf/arbiter/internal/store"
)

// #14 end to end: every HTTP request sent counts, a failed attempt and its
// retry included, across the pipeline rebuild a reload does; at the limit the
// client gets Arbiter's own 429 with a Retry-After.
func TestRequestLimitWiring(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"id":"x","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "arbiter.yaml")
	body := fmt.Sprintf(`
version: "1.0"
providers:
  p:
    type: "openai"
    endpoint: "%s"
    models: ["m"]
    retry_max: 1
    limits: [ { per_minute: 2 } ]
routers:
  - name: "r"
    type: "simple"
    config: { default_provider: "p" }
`, srv.URL)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	logger := logging.NewStdoutLogger("error")
	ledger := pipeline.NewUsageLedger()
	send := func() *httptest.ResponseRecorder {
		t.Helper()
		p, err := buildPipeline(cfg, logger, store.NoopWriter{}, nil, nil, nil, ledger)
		if err != nil {
			t.Fatalf("buildPipeline: %v", err)
		}
		h := arbiterhttp.NewHandler(arbiterhttp.NewRuntime(p, configuredModels(cfg), ""), logger)
		rec := httptest.NewRecorder()
		h.CompletionsHandler(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hello"}]}`)))
		return rec
	}

	if rec := send(); rec.Code != 200 || hits.Load() != 2 {
		t.Fatalf("first request: %d after %d hits, want 200 after a retry", rec.Code, hits.Load())
	}
	rec := send()
	if rec.Code != 429 || hits.Load() != 2 {
		t.Fatalf("second request: %d after %d hits, want a 429 and nothing sent", rec.Code, hits.Load())
	}
	if !strings.Contains(rec.Body.String(), "Arbiter did not send this request, request limit reached") {
		t.Errorf("body = %s", rec.Body)
	}
	if wait, _ := strconv.Atoi(rec.Header().Get("Retry-After")); wait < 1 || wait > 60 {
		t.Errorf("Retry-After = %q, want 1 to 60 seconds", rec.Header().Get("Retry-After"))
	}
}
