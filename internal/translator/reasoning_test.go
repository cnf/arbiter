package translator

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cnf/arbiter/pkg/types"
)

// #88 phase 1: the reasoning request crosses wire formats. The two shapes do
// not express reasoning the same way — Anthropic has a thinking block plus
// output_config.effort, OpenAI-format has only reasoning_effort — so a hop
// from one to the other maps the value, and the mapping is always described
// (Note) so the stored row and the UI can show it. Asserted on the marshalled
// wire body, since that is what the upstream actually receives.

func wireOf(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return m
}

func TestReasoningForMapsAcrossWireFormats(t *testing.T) {
	cases := []struct {
		name         string
		req          types.NormalizedRequest
		dest         string
		wantEffort   string
		wantThinking string // types.ThinkingLabel of the sent block
		wantNote     bool
	}{
		{"openai none to anthropic becomes thinking disabled",
			types.NormalizedRequest{OriginalFormat: "openai", OutputEffort: "none"},
			"anthropic", "", "disabled", true},
		{"openai effort value to anthropic passes verbatim",
			types.NormalizedRequest{OriginalFormat: "openai", OutputEffort: "extrahigh"},
			"anthropic", "extrahigh", "", false},
		{"anthropic disabled to openai becomes none",
			types.NormalizedRequest{OriginalFormat: "anthropic", Thinking: &types.AnthropicThinking{Type: "disabled"}},
			"openai", "none", "", true},
		{"anthropic adaptive to openai is dropped and named",
			types.NormalizedRequest{OriginalFormat: "anthropic", Thinking: &types.AnthropicThinking{Type: "adaptive"}, OutputEffort: "high"},
			"openai", "high", "", true},
		{"anthropic budget to openai is dropped and named",
			types.NormalizedRequest{OriginalFormat: "anthropic", Thinking: &types.AnthropicThinking{Type: "enabled", BudgetTokens: 8000}},
			"openai", "", "", true},
		{"anthropic disabled with an effort keeps the effort",
			types.NormalizedRequest{OriginalFormat: "anthropic", Thinking: &types.AnthropicThinking{Type: "disabled"}, OutputEffort: "low"},
			"openai", "low", "", true},
		{"same format is untouched",
			types.NormalizedRequest{OriginalFormat: "anthropic", Thinking: &types.AnthropicThinking{Type: "between_tools"}, OutputEffort: "high"},
			"anthropic", "high", "between_tools", false},
		{"openai to openai none is untouched",
			types.NormalizedRequest{OriginalFormat: "openai", OutputEffort: "none"},
			"openai", "none", "", false},
		{"nothing requested stays nothing",
			types.NormalizedRequest{OriginalFormat: "openai"},
			"anthropic", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ReasoningFor(&tc.req, tc.dest)
			if got.Effort != tc.wantEffort {
				t.Errorf("effort = %q, want %q", got.Effort, tc.wantEffort)
			}
			if l := types.ThinkingLabel(got.Thinking); l != tc.wantThinking {
				t.Errorf("thinking = %q, want %q", l, tc.wantThinking)
			}
			if (got.Note != "") != tc.wantNote {
				t.Errorf("note = %q, want a note: %v", got.Note, tc.wantNote)
			}
		})
	}
}

// The real-client case: Hermes (OpenAI wire) turns thinking off with
// reasoning_effort "none". On an Anthropic upstream there is no effort "none",
// so the body must carry thinking disabled and no output_config at all.
func TestOpenAIClientNoneReachesAnthropicAsThinkingDisabled(t *testing.T) {
	raw := `{"model":"m","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"none"}`
	var in types.OpenAIRequest
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	norm := openAIRequestToNormalized(&in)
	norm.OriginalFormat = "openai"

	wire := wireOf(t, normalizedToAnthropicRequest(norm))
	th, ok := wire["thinking"].(map[string]any)
	if !ok || th["type"] != "disabled" {
		t.Fatalf("thinking = %v, want {type: disabled}", wire["thinking"])
	}
	if _, ok := wire["output_config"]; ok {
		t.Errorf("output_config sent with effort none mapped away: %v", wire["output_config"])
	}
}

// The bug this phase fixes: an Anthropic client's thinking block reaching an
// OpenAI-format upstream. "disabled" now arrives as reasoning_effort none
// instead of vanishing.
func TestAnthropicThinkingDisabledReachesOpenAIAsNone(t *testing.T) {
	norm := &types.NormalizedRequest{
		Model: "m", OriginalFormat: "anthropic",
		Thinking: &types.AnthropicThinking{Type: "disabled"},
	}
	wire := wireOf(t, normalizedToOpenAIRequest(norm))
	if wire["reasoning_effort"] != "none" {
		t.Fatalf("reasoning_effort = %v, want none", wire["reasoning_effort"])
	}
}

// A request with no OriginalFormat is one Arbiter built itself (a classifier
// call). Nothing to map: it goes out exactly as built.
func TestReasoningForWithoutOriginalFormatPassesThrough(t *testing.T) {
	req := &types.NormalizedRequest{OutputEffort: "none"}
	got := ReasoningFor(req, "anthropic")
	if got.Effort != "none" || got.Thinking != nil || got.Note != "" {
		t.Fatalf("got %+v, want effort none passed through untouched", got)
	}
}

// A classifier call's own `set: {thinking: disabled}` (no OriginalFormat)
// must reach both wires: Anthropic as `thinking: {type: disabled}` — Haiku
// 5.5 thinks by default and would otherwise spend the 16-token reply budget
// thinking — and OpenAI as reasoning_effort none.
func TestClassifierShapingReachesBothWires(t *testing.T) {
	norm := &types.NormalizedRequest{
		Model: "m", MaxTokens: 16,
		Messages: []types.Message{{Role: "user", Content: []types.ContentBlock{types.TextBlock("hi")}}},
		Shaping: &types.ReasoningShaping{
			Thinking: types.ShapeKnob{Set: true, Value: "disabled", Rule: `classifier "c"`},
			Effort:   types.ShapeKnob{Set: true, Value: "low", Rule: `classifier "c"`},
		},
	}
	a := wireOf(t, normalizedToAnthropicRequest(norm))
	if th, ok := a["thinking"].(map[string]any); !ok || th["type"] != "disabled" {
		t.Errorf("anthropic thinking = %v, want {type: disabled}", a["thinking"])
	}
	if oc, ok := a["output_config"].(map[string]any); !ok || oc["effort"] != "low" {
		t.Errorf("anthropic output_config = %v, want effort low", a["output_config"])
	}

	onlyThinking := *norm
	onlyThinking.Shaping = &types.ReasoningShaping{Thinking: norm.Shaping.Thinking}
	o := wireOf(t, normalizedToOpenAIRequest(&onlyThinking))
	if o["reasoning_effort"] != "none" {
		t.Errorf("openai reasoning_effort = %v, want none", o["reasoning_effort"])
	}
}

// #88 phase 2: a rule's shaping replaces the client's values before the
// wire-format mapping, and the note names the rule and the change.
func TestShapingAppliesBeforeMapping(t *testing.T) {
	rule := `router "p" rule 0`
	cases := []struct {
		name         string
		req          types.NormalizedRequest
		dest         string
		wantEffort   string
		wantThinking string
		wantNote     string // substring; "" = no note at all
	}{
		{"set effort same format",
			types.NormalizedRequest{OriginalFormat: "openai", OutputEffort: "high",
				Shaping: &types.ReasoningShaping{Effort: types.ShapeKnob{Set: true, Value: "low", Rule: rule}}},
			"openai", "low", "", rule + " set effort high → low"},
		{"clear effort",
			types.NormalizedRequest{OriginalFormat: "anthropic", OutputEffort: "high",
				Shaping: &types.ReasoningShaping{Effort: types.ShapeKnob{Set: true, Rule: rule}}},
			"anthropic", "", "", "set effort high → (none)"},
		{"set thinking on openai client reaching anthropic",
			types.NormalizedRequest{OriginalFormat: "openai", OutputEffort: "none",
				Shaping: &types.ReasoningShaping{Thinking: types.ShapeKnob{Set: true, Value: "between_tools", Rule: rule}}},
			"anthropic", "none", "between_tools", "set thinking (none) → between_tools"},
		{"set thinking disabled on openai client reaching openai maps to none",
			types.NormalizedRequest{OriginalFormat: "openai",
				Shaping: &types.ReasoningShaping{Thinking: types.ShapeKnob{Set: true, Value: "disabled", Rule: rule}}},
			"openai", "none", "", "thinking disabled → reasoning_effort none"},
		{"set to the value already sent is no change",
			types.NormalizedRequest{OriginalFormat: "openai", OutputEffort: "low",
				Shaping: &types.ReasoningShaping{Effort: types.ShapeKnob{Set: true, Value: "low", Rule: rule}}},
			"openai", "low", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ReasoningFor(&tc.req, tc.dest)
			if got.Effort != tc.wantEffort {
				t.Errorf("effort = %q, want %q", got.Effort, tc.wantEffort)
			}
			if l := types.ThinkingLabel(got.Thinking); l != tc.wantThinking {
				t.Errorf("thinking = %q, want %q", l, tc.wantThinking)
			}
			if tc.wantNote == "" && got.Note != "" {
				t.Errorf("note = %q, want none", got.Note)
			}
			if tc.wantNote != "" && !strings.Contains(got.Note, tc.wantNote) {
				t.Errorf("note = %q, want it to contain %q", got.Note, tc.wantNote)
			}
		})
	}
	// The client's own values are never overwritten: the record needs them.
	req := types.NormalizedRequest{OriginalFormat: "openai", OutputEffort: "high",
		Shaping: &types.ReasoningShaping{Effort: types.ShapeKnob{Set: true, Value: "low"}}}
	ReasoningFor(&req, "openai")
	if req.OutputEffort != "high" {
		t.Errorf("client effort mutated to %q", req.OutputEffort)
	}
}

// Shaped tells a rule's set: apart from a wire-format mapping, so the UI can
// mark only deliberate changes.
func TestReasoningShapedOnlyForRuleChanges(t *testing.T) {
	mapped := ReasoningFor(&types.NormalizedRequest{OriginalFormat: "anthropic",
		Thinking: &types.AnthropicThinking{Type: "adaptive"}}, "openai")
	if mapped.Note == "" || mapped.Shaped {
		t.Errorf("wire mapping: note %q shaped %v, want a note and shaped false", mapped.Note, mapped.Shaped)
	}
	shaped := ReasoningFor(&types.NormalizedRequest{OriginalFormat: "openai", OutputEffort: "high",
		Shaping: &types.ReasoningShaping{Effort: types.ShapeKnob{Set: true, Value: "low", Rule: "r"}}}, "openai")
	if !shaped.Shaped {
		t.Errorf("rule set effort: shaped false, want true (note %q)", shaped.Note)
	}
	same := ReasoningFor(&types.NormalizedRequest{OriginalFormat: "openai", OutputEffort: "low",
		Shaping: &types.ReasoningShaping{Effort: types.ShapeKnob{Set: true, Value: "low", Rule: "r"}}}, "openai")
	if same.Shaped {
		t.Error("a set: to the value already sent is no change, but was marked shaped")
	}
}
