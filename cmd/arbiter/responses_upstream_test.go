package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/internal/logging"
	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/internal/upstream"
)

// #141 end to end: a Chat Completions client streaming with tools and no cap
// of its own, on an openai-responses provider. This is the request OpenAI
// refused on /chat/completions, for the max_tokens Arbiter adds from the
// catalog.
func TestOpenAIResponsesProviderEndToEnd(t *testing.T) {
	var path, sent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		path, sent = r.URL.Path, string(b)
		for _, e := range []string{
			`{"type":"response.created","response":{"id":"r1","model":"gpt-6.2-sol"}}`,
			`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","call_id":"call_1","name":"read"}}`,
			`{"type":"response.function_call_arguments.delta","output_index":0,"delta":"{\"path\":\"a\"}"}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call"}}`,
			`{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":1000,"input_tokens_details":{"cached_tokens":600},"output_tokens":100}}}`,
		} {
			_, _ = w.Write([]byte("data: " + e + "\n\n"))
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "arbiter.yaml")
	if err := os.WriteFile(cfgPath, []byte(`
version: "1.0"
providers:
  openai:
    type: "openai-responses"
    endpoint: "`+srv.URL+`"
    models: ["gpt-6.2-sol"]
model_catalog:
  - provider: openai
    model: gpt-6.2-sol
    input_cost_per_mtok: 2
    output_cost_per_mtok: 10
    cache_read_cost_per_mtok: 0.1
    max_output_tokens: 128000
routers:
  - name: "primary"
    type: "simple"
    config:
      default_provider: "openai"
logging:
  level: "error"
`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	logger := logging.NewStdoutLogger("error")
	db := filepath.Join(dir, "a.db")
	w, err := store.NewSQLiteWriter(db, logger)
	if err != nil {
		t.Fatal(err)
	}
	p, err := buildPipeline(cfg, logger, w, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("build: %v", err)
	}

	out, err := p.Execute(context.Background(), []byte(`{"model":"gpt-6.2-sol","stream":true,"reasoning_effort":"medium",
		"messages":[{"role":"user","content":"read the file called a"}],
		"tools":[{"type":"function","function":{"name":"read","parameters":{"type":"object"}}}]}`), "openai", "t1", "sess-1")
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	var args string
	for evt := range out.(*upstream.StreamResponse).EventChan {
		args += evt.ToolCallArgs
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	if path != "/responses" || !strings.Contains(sent, `"max_output_tokens":128000`) || strings.Contains(sent, `"max_tokens"`) {
		t.Errorf("sent to %s: %s", path, sent)
	}
	if args != `{"path":"a"}` {
		t.Errorf("tool arguments = %q", args)
	}

	r, err := store.OpenReader(db)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	rows, err := r.ListRequests(context.Background(), store.RequestFilter{Limit: 5})
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows = %d, %v; want 1", len(rows), err)
	}
	row := rows[0]
	// 400 fresh input, 600 cached, 100 output.
	wantCost := (400*2 + 600*0.1 + 100*10) / 1e6
	if row.StatusCode != 200 || row.StopReason != "tool_use" || row.InputTokens != 1000 || row.SentEffort != "medium" ||
		row.CostUSD-wantCost > 1e-12 || wantCost-row.CostUSD > 1e-12 {
		t.Errorf("row = status %d, stop %q, input %d, effort %q, cost %v (want %v)",
			row.StatusCode, row.StopReason, row.InputTokens, row.SentEffort, row.CostUSD, wantCost)
	}
}
