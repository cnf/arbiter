package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/internal/logging"
	"github.com/cnf/arbiter/internal/pipeline"
	"github.com/cnf/arbiter/internal/store"
	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// #14 end to end through the real wiring: spend recorded in the store before a
// restart caps the provider afterwards, for the request and for the
// classifier's own call, and the total cap reaches the pipeline.
func TestBudgetWiring(t *testing.T) {
	var mu sync.Mutex
	hits := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[strings.Split(r.URL.Path, "/")[1]]++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"id":"x","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"chat"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer srv.Close()

	dir := t.TempDir()
	db := filepath.Join(dir, "events.db")
	logger := logging.NewStdoutLogger("error")
	w, err := store.NewSQLiteWriter(db, logger)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"capped", "spare"} {
		w.Record(store.Event{TraceID: "old", Format: "openai", Provider: p, Model: "m", Billing: "metered", Usage: types.Usage{CostUSD: 2}})
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	run := func(total string) error {
		t.Helper()
		path := filepath.Join(dir, "arbiter.yaml")
		body := fmt.Sprintf(`
version: "1.0"
providers:
  capped: { type: "openai", endpoint: "%[1]s/capped", models: ["m-capped"], budget: { month: 2 } }
  spare: { type: "openai", endpoint: "%[1]s/spare", models: ["m-spare"] }
aliases:
  judge:
    type: "group"
    select: "ordered"
    members:
      - { provider: "capped", model: "m-capped" }
      - { provider: "spare", model: "m-spare" }
classifiers:
  - name: "words"
    type: "heuristic"
    config: { keywords: { chat: ["hello"] } }
  - name: "judge"
    type: "llm"
    config: { alias: "judge", labels: ["chat", "code"], fallback: "words" }
routers:
  - name: "r"
    type: "simple"
    config: { default_provider: "capped" }
routing: { fallback_providers: ["spare"] }
%[2]s
`, srv.URL, total)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.Load(path)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		reader, err := store.OpenReader(db)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = reader.Close() }()
		spend := pipeline.NewSpendLedger()
		if err := spend.Seed(context.Background(), reader); err != nil {
			t.Fatalf("Seed: %v", err)
		}
		p, err := buildPipeline(cfg, logger, store.NoopWriter{}, nil, reader, nil, spend)
		if err != nil {
			t.Fatalf("buildPipeline: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err = p.Execute(ctx, []byte(`{"messages":[{"role":"user","content":"hello"}]}`), "openai", "t", "")
		return err
	}

	if err := run(""); err != nil {
		t.Fatalf("with a spare provider: %v", err)
	}
	if hits["capped"] != 0 || hits["spare"] != 2 {
		t.Fatalf("hits = %v, want the classifier and the request both on spare", hits)
	}
	if err := run("budget: { month: 4 }"); arbitererrors.StatusFor(err) != 402 {
		t.Fatalf("with the total cap reached: err = %v, want a 402", err)
	}
	if hits["capped"] != 0 || hits["spare"] != 2 {
		t.Errorf("hits = %v, want no further upstream calls", hits)
	}
}
