package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/internal/logging"
	"github.com/cnf/arbiter/internal/store"
)

// send_session_id end to end: config key -> provider table -> pipeline's
// session key -> outbound X-Session-Id. Covers the client's own session id
// (passed through unchanged) and the derived key when the client sent none.
func TestSendSessionIDEndToEnd(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		got = append(got, r.Header.Get("X-Session-Id"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","model":"vendor/model",
			"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":5,"completion_tokens":1,"total_tokens":6}}`))
	}))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "arbiter.yaml")
	cfgText := `
version: "1.0"
providers:
  openrouter:
    type: "openai"
    endpoint: "` + srv.URL + `"
    models: ["vendor/model"]
    send_session_id: true
routers:
  - name: "primary"
    type: "simple"
    config:
      default_provider: "openrouter"
logging:
  level: "error"
`
	if err := os.WriteFile(path, []byte(cfgText), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	p, err := buildPipeline(cfg, logging.NewStdoutLogger("error"), store.NoopWriter{}, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("build: %v", err)
	}

	body := []byte(`{"model":"vendor/model","messages":[
		{"role":"system","content":"You are a helpful assistant for a long test conversation."},
		{"role":"user","content":"Please explain how session ids are forwarded upstream."}]}`)

	const clientID = "test-client-session-0001"
	if _, err := p.Execute(context.Background(), body, "openai", "t1", clientID); err != nil {
		t.Fatalf("execute with client id: %v", err)
	}
	if _, err := p.Execute(context.Background(), body, "openai", "t2", ""); err != nil {
		t.Fatalf("execute without client id: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("upstream saw %d requests, want 2", len(got))
	}
	if got[0] != clientID {
		t.Errorf("with client id: X-Session-Id = %q, want %q", got[0], clientID)
	}
	if got[1] == "" || got[1] == clientID {
		t.Errorf("without client id: X-Session-Id = %q, want Arbiter's derived key", got[1])
	}
}
