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
