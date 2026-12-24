package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/internal/logging"
	"github.com/cnf/arbiter/internal/store"
)

type threadRecorder struct {
	mu     sync.Mutex
	events []store.Event
}

func (r *threadRecorder) Record(ev store.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
}

// Hermes sends one session id for its main thread, its title calls and its
// subagents. Each must still get its own thread: the title call is one-shot
// (no upstream session id, being in no_pin), each subagent keeps its own sticky
// slot across its turns, and the main thread keeps the plain session id.
func TestChildThreadsSplitOneClientSession(t *testing.T) {
	var mu sync.Mutex
	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		mu.Lock()
		sent = append(sent, r.Header.Get("X-Session-Id"))
		mu.Unlock()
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
classifiers:
  - name: "title"
    type: "heuristic"
    config:
      match:
        - mode: "prefix"
          pattern: "You name chat sessions."
      request_kind: "title"
      decisive: true
  - name: "subagent"
    type: "heuristic"
    config:
      match:
        - mode: "prefix"
          pattern: "You are a subagent."
      request_kind: "subagent"
      decisive: true
routers:
  - name: "primary"
    type: "simple"
    config:
      default_provider: "openrouter"
session_affinity:
  no_pin: ["title"]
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
	rec := &threadRecorder{}
	p, err := buildPipeline(cfg, logging.NewStdoutLogger("error"), rec, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("build: %v", err)
	}

	body := func(system, user string) []byte {
		return []byte(`{"model":"vendor/model","messages":[
			{"role":"system","content":"` + system + `"},
			{"role":"user","content":"` + user + `"}]}`)
	}
	const session = "test-session-0001"
	calls := []struct {
		name string
		body []byte
	}{
		{"main", body("You are a helpful assistant for a long test conversation.", "Explain threads.")},
		{"title", body("You name chat sessions. Reply with a short title.", "Explain threads.")},
		{"subagent A", body("You are a subagent. Research the codebase.", "Find the store.")},
		{"subagent A again", body("You are a subagent. Research the codebase.", "Find the store.")},
		{"subagent B", body("You are a subagent. Write the tests.", "Write a test.")},
	}
	for i, c := range calls {
		if _, err := p.Execute(context.Background(), c.body, "openai", "t"+string(rune('a'+i)), session); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
	}
	if len(sent) != len(calls) {
		t.Fatalf("upstream saw %d requests, want %d", len(sent), len(calls))
	}

	if sent[0] != session {
		t.Errorf("main thread sent %q, want the session id %q", sent[0], session)
	}
	if sent[1] != "" {
		t.Errorf("title call sent %q, want no session id (title is in no_pin)", sent[1])
	}
	if !strings.HasPrefix(sent[2], session+"/subagent/") {
		t.Errorf("subagent sent %q, want a child thread of %q", sent[2], session)
	}
	if sent[3] != sent[2] {
		t.Errorf("the same subagent sent %q then %q; its turns must share one thread", sent[2], sent[3])
	}
	if sent[4] == sent[2] || !strings.HasPrefix(sent[4], session+"/subagent/") {
		t.Errorf("a second subagent sent %q; want its own child thread, not %q", sent[4], sent[2])
	}

	// The recorded rows carry the same thread keys, and every row keeps the
	// parent session key — the link back.
	rec.mu.Lock()
	defer rec.mu.Unlock()
	var client []store.Event
	for _, ev := range rec.events {
		if ev.Kind == "" || ev.Kind == "client" {
			client = append(client, ev)
		}
	}
	if len(client) != len(calls) {
		t.Fatalf("recorded %d client rows, want %d", len(client), len(calls))
	}
	for i, ev := range client {
		if ev.SessionKey != session {
			t.Errorf("%s: session key %q, want %q", calls[i].name, ev.SessionKey, session)
		}
	}
	if client[0].ThreadKey != "" {
		t.Errorf("main thread recorded thread key %q, want none", client[0].ThreadKey)
	}
	if !strings.HasPrefix(client[1].ThreadKey, session+"/title/") {
		t.Errorf("title recorded thread key %q, want a title thread", client[1].ThreadKey)
	}
	for i := 2; i < len(calls); i++ {
		if client[i].ThreadKey != sent[i] {
			t.Errorf("%s: recorded thread key %q, sent %q", calls[i].name, client[i].ThreadKey, sent[i])
		}
	}
}
