package pipeline

import (
	"context"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/translator"
	"github.com/cnf/arbiter/pkg/types"
)

// #88 phase 1, end to end: an OpenAI-format client (Hermes) turning thinking
// off with reasoning_effort "none", served by an Anthropic-format upstream.
// The recorded row must say what the client sent, what went upstream, and
// that Arbiter changed it — a mapped value is never silent.
func TestCrossFormatReasoningIsRecorded(t *testing.T) {
	providers := map[string]types.ProviderConfig{
		"claude": {Name: "claude", Type: "anthropic", Models: []string{"claude-x"}},
	}
	w := &capturingWriter{}
	p := NewPipeline(
		translator.NewDefaultTranslator(), translator.NewDefaultTranslator(), translator.NewDefaultTranslator(),
		nil, &effortRecordingRouter{}, &fakeUpstream{resp: &types.NormalizedResponse{}},
		providers, nil, nil, nil, fakeLogger{}, time.Minute,
		nil, w, nil, nil, nil)

	if _, err := p.Execute(context.Background(), captureOpenAIMsg("claude-x", "none"), "openai", "t1", ""); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	ev, ok := w.last()
	if !ok {
		t.Fatal("no event recorded")
	}
	if ev.ClientEffort != "none" {
		t.Errorf("client_effort = %q, want none (the client's own value)", ev.ClientEffort)
	}
	if ev.SentEffort != "" || ev.SentThinking != "disabled" {
		t.Errorf("sent = effort %q / thinking %q, want none / disabled", ev.SentEffort, ev.SentThinking)
	}
	if ev.ReasoningNote == "" {
		t.Error("reasoning_note empty: the mapping was not recorded")
	}
}

// Same format in and out: the sent side equals the client side and no note is
// recorded, so the UI does not flag an unchanged request.
func TestSameFormatReasoningRecordsNoNote(t *testing.T) {
	w := &capturingWriter{}
	p := newEffortPipeline(&effortRecordingRouter{}, nil)
	p.store = w

	if _, err := p.Execute(context.Background(), captureOpenAIMsg("m-primary", "high"), "openai", "t1", ""); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	ev, _ := w.last()
	if ev.SentEffort != "high" || ev.ReasoningNote != "" {
		t.Errorf("sent effort %q note %q, want high and no note", ev.SentEffort, ev.ReasoningNote)
	}
}
