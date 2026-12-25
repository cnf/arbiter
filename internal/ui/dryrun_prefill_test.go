package ui

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/internal/logging"
	"github.com/cnf/arbiter/internal/pipeline"
	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/pkg/types"
)

// "try in dry run" on a recorded request opens the config page with the form
// filled from that request (#110).
func TestDryRunPrefillFromRecordedRequest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	logger := logging.NewStdoutLogger("error")
	w, err := store.NewSQLiteWriter(path, logger)
	if err != nil {
		t.Fatal(err)
	}
	req := &types.NormalizedRequest{
		Model:        "coding",
		SystemPrompt: "You are a careful engineer.",
		Tools:        []types.Tool{{Name: "read_file", Description: "Read a file"}},
		Messages: []types.Message{
			{Role: "user", Content: []types.ContentBlock{
				types.TextBlock("refactor the parser"),
				types.AttachmentImageBlock("image/png", "ZmFrZS1wbmc=", "", false),
			}},
			{Role: "assistant", Content: []types.ContentBlock{types.TextBlock("done")}},
			{Role: "user", Content: []types.ContentBlock{types.TextBlock("now add tests")}},
		},
	}
	now := time.Now().UTC()
	w.Record(store.Event{TraceID: "t1", Kind: "client", Provider: "claude", Model: "opus", AliasUsed: "coding",
		ClientEffort: "high", StatusCode: 200, Ts: now, ArrivalTs: now, LatencyMs: 1,
		Content: &store.CapturedContent{Request: store.CaptureRequest(req)}})
	w.Record(store.Event{TraceID: "t2", Kind: "client", Provider: "claude", Model: "haiku",
		StatusCode: 200, Ts: now, ArrivalTs: now, LatencyMs: 1})
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r, err := store.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })

	h := New(r, logger)
	h.SetConfig(loadFlowConfig(t, flowYAML))
	// The form only renders with a tracer wired; this one is never called.
	h.SetTracer(func(context.Context, *config.Config, *types.NormalizedRequest, map[string]map[string]string) (pipeline.Trace, error) {
		return pipeline.Trace{}, nil
	})

	f, note := h.prefillFrom(t.Context(), 1)
	if f.Model != "coding" || f.Effort != "high" || f.System != "You are a careful engineer." ||
		f.User != "refactor the parser" || !f.Tools || !f.Image {
		t.Errorf("prefill = %+v", f)
	}
	if !strings.Contains(note, "request 1") {
		t.Errorf("note = %q", note)
	}

	// No captured content: model filled (the recorded model, no alias), and
	// the note says why the rest is empty.
	f, note = h.prefillFrom(t.Context(), 2)
	if f.Model != "haiku" || f.User != "" || !strings.Contains(note, "no content was captured") {
		t.Errorf("uncaptured prefill = %+v, note %q", f, note)
	}

	page := serve(t, h, "GET", "/admin/ui/config?from=1", false).Body.String()
	for _, want := range []string{`value="coding"`, "refactor the parser", "filled from request 1", `name="tools" checked`} {
		if !strings.Contains(page, want) {
			t.Errorf("config page missing %q", want)
		}
	}
}

// The llm/decisions pickers are set to what those classifiers answered on the
// recorded request, matched to their classifier by call target.
func TestDryRunPrefillClassifierAnswers(t *testing.T) {
	cfg := loadFlowConfig(t, `
version: "1.0"
providers:
  claude:
    type: anthropic
    endpoint: https://api.anthropic.com
    models: ["opus", "haiku"]
  dec:
    type: openai
    endpoint: http://localhost:9000
    decisions_url: http://localhost:9000
    decisions: ["judge"]
aliases:
  cls: { type: pinned, provider: claude, model: haiku }
classifiers:
  - name: kw
    type: heuristic
    config: { keywords: { code: ["write"] } }
  - name: domain-llm
    type: llm
    axis: domain
    config: { alias: cls, labels: [code, chat], escape: chat, fallback: kw }
  - name: decide
    type: decisions
    config:
      model: judge
      fallback: kw
      questions:
        level: { type: score, axis: difficulty, levels: [low, high] }
        load: { axis: workload, labels: [one-shot, agentic] }
routers:
  - name: r
    type: simple
    config: { default_provider: claude }
`)
	path := filepath.Join(t.TempDir(), "test.db")
	logger := logging.NewStdoutLogger("error")
	w, err := store.NewSQLiteWriter(path, logger)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	rec := func(e store.Event) { e.Ts, e.ArrivalTs, e.LatencyMs = now, now, 1; w.Record(e) }
	// Request 1: both classifiers answered. The llm row's axis columns hold
	// the MERGED domain (debug), which must not be mistaken for its answer.
	rec(store.Event{TraceID: "a", Kind: "client", Provider: "claude", Model: "opus", StatusCode: 200})
	rec(store.Event{TraceID: "a", Kind: "classifier", Provider: "claude", Model: "haiku", StatusCode: 200,
		Domain: "debug", RoutingRationale: `LLM classifier replied "Code" — input "write it"`})
	rec(store.Event{TraceID: "a", Kind: "classifier", Provider: "dec", Model: "judge", StatusCode: 200,
		Difficulty: "high", Workload: "agentic", RoutingRationale: "decisions classifier answered ..."})
	// Request 2: the llm call failed, so its fallback answered then.
	rec(store.Event{TraceID: "b", Kind: "client", Provider: "claude", Model: "opus", StatusCode: 200})
	rec(store.Event{TraceID: "b", Kind: "classifier", Provider: "claude", Model: "haiku", StatusCode: 502,
		Error: "upstream 502", RoutingRationale: "LLM classifier failed (upstream 502), fell back to heuristic"})
	// Request 3: one candidate failed, the next answered (#138 records both).
	// That is not a fallback: the answer counts.
	rec(store.Event{TraceID: "c", Kind: "client", Provider: "claude", Model: "opus", StatusCode: 200})
	rec(store.Event{TraceID: "c", Kind: "classifier", Provider: "claude", Model: "haiku", StatusCode: 503,
		Error: "down", RoutingRationale: "classifier call to claude/haiku failed (down); tried the next candidate"})
	rec(store.Event{TraceID: "c", Kind: "classifier", Provider: "claude", Model: "haiku", StatusCode: 200,
		RoutingRationale: `LLM classifier replied "code" — input "hi"`})
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r, err := store.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, logger)
	h.SetConfig(cfg)

	picked := func(f dryRunForm) map[string]string {
		out := map[string]string{}
		for _, q := range f.Supplied {
			out[q.Classifier+"/"+q.Axis] = q.Picked
		}
		return out
	}

	f, note := h.prefillFrom(t.Context(), 1)
	got := picked(f)
	if got["domain-llm/domain"] != "code" || got["decide/difficulty"] != "high" || got["decide/workload"] != "agentic" {
		t.Errorf("picks = %v (note %q)", got, note)
	}
	if !strings.Contains(note, "classifier answers as recorded") {
		t.Errorf("note = %q", note)
	}

	f, note = h.prefillFrom(t.Context(), 4)
	if got := picked(f); got["domain-llm/domain"] != "" {
		t.Errorf("a failed call must leave its pickers on fallback: %v", got)
	}
	if !strings.Contains(note, "failed then, so left on fallback: domain-llm") {
		t.Errorf("note = %q", note)
	}

	f, note = h.prefillFrom(t.Context(), 6)
	if got := picked(f); got["domain-llm/domain"] != "code" {
		t.Errorf("the answering attempt must fill the picker: %v (note %q)", got, note)
	}
	if strings.Contains(note, "left on fallback") {
		t.Errorf("a failed attempt followed by an answer is not a fallback: note %q", note)
	}
}

func TestLLMReply(t *testing.T) {
	for in, want := range map[string]string{
		`LLM classifier replied "code" — input "x"`: "code",
		`LLM classifier replied "a \"b\""`:          `a "b"`,
	} {
		if got, ok := llmReply(in); !ok || got != want {
			t.Errorf("llmReply(%q) = %q, %v", in, got, ok)
		}
	}
	if _, ok := llmReply("LLM classifier failed (x), fell back to heuristic"); ok {
		t.Error("a failure rationale has no reply")
	}
}
