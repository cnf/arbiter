package pipeline

import (
	"context"
	"strings"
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

// shapingRouter routes to primary with a fixed shaping, as a matched
// `set:` rule would.
type shapingRouter struct{ shaping *types.ReasoningShaping }

func (r shapingRouter) Route(context.Context, *types.NormalizedRequest, types.Signals) (types.Route, error) {
	route := primaryRoute()
	route.Shaping = r.shaping
	return route, nil
}

// #88 phase 2, end to end: a rule's shaping reaches the request record as
// the sent value with the rule named, and the client's own value is kept.
func TestRuleShapingIsRecorded(t *testing.T) {
	w := &capturingWriter{}
	p := newEffortPipeline(shapingRouter{&types.ReasoningShaping{
		Effort: types.ShapeKnob{Set: true, Value: "low", Rule: `router "policy" rule 2`},
	}}, nil)
	p.store = w

	if _, err := p.Execute(context.Background(), captureOpenAIMsg("", "high"), "openai", "t1", ""); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	ev, _ := w.last()
	if ev.ClientEffort != "high" || ev.SentEffort != "low" {
		t.Errorf("client %q sent %q, want high → low", ev.ClientEffort, ev.SentEffort)
	}
	if !strings.Contains(ev.ReasoningNote, `router "policy" rule 2 set effort high → low`) {
		t.Errorf("note = %q, want the rule and the change named", ev.ReasoningNote)
	}
}

// #89: the serving provider's billing is recorded on the request at the time
// it is served; an unset billing records as metered.
func TestBillingIsRecordedFromTheServingProvider(t *testing.T) {
	for _, tc := range []struct{ billing, want string }{{"subscription", "subscription"}, {"", "metered"}} {
		providers := map[string]types.ProviderConfig{
			"claude": {Name: "claude", Type: "anthropic", Models: []string{"claude-x"}, Billing: tc.billing},
		}
		w := &capturingWriter{}
		p := NewPipeline(
			translator.NewDefaultTranslator(), translator.NewDefaultTranslator(), translator.NewDefaultTranslator(),
			nil, &effortRecordingRouter{}, &fakeUpstream{resp: &types.NormalizedResponse{}},
			providers, nil, nil, nil, fakeLogger{}, time.Minute,
			nil, w, nil, nil, nil)
		if _, err := p.Execute(context.Background(), captureOpenAIMsg("claude-x", "high"), "openai", "t1", ""); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		ev, _ := w.last()
		if ev.Billing != tc.want {
			t.Errorf("billing %q: recorded %q, want %q", tc.billing, ev.Billing, tc.want)
		}
	}
}
