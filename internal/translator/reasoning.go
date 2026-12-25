package translator

import (
	"fmt"
	"strings"

	"github.com/cnf/arbiter/pkg/types"
)

// Wire format names, as carried in NormalizedRequest.OriginalFormat and used
// to pick the outbound body builder.
const (
	wireAnthropic = "anthropic"
	wireOpenAI    = "openai"
)

// WireOf maps a provider type (config `type:`) to the wire format its body is
// built in, or "" for an unknown type. Mirrors upstream.wireFor; "ollama"
// speaks the OpenAI shape, and "openai-responses" counts as OpenAI here: it
// has the same effort dial and the same meaning of input tokens.
func WireOf(providerType string) string {
	switch providerType {
	case "anthropic":
		return wireAnthropic
	case "openai", "ollama", "openai-responses":
		return wireOpenAI
	default:
		return ""
	}
}

// effortNone is the OpenAI-format spelling of "no reasoning". The Anthropic
// wire has no effort value for it; the same request is `thinking: disabled`.
const effortNone = "none"

// ReasoningFor is the reasoning request a client's normalized request becomes
// on the given destination wire format ("anthropic" or "openai"). The outbound
// body builders use it, and the pipeline calls it again to record what was
// sent — one pure function, so the recorded value cannot drift from the wire.
//
// Same format in and out: passed through untouched, Note empty. A request
// with no OriginalFormat (one Arbiter built itself, e.g. a classifier call)
// is treated the same way.
//
// Across formats the two shapes do not line up, so the value is mapped and
// the mapping is described in Note (#88: thinking <-> reasoning is
// translated, never silently):
//
//   - OpenAI client -> Anthropic upstream: `reasoning_effort: none` becomes
//     `thinking: {type: disabled}` with no effort; any other value becomes
//     `output_config.effort` verbatim.
//   - Anthropic client -> OpenAI upstream: the thinking block has no field on
//     this wire. `disabled` with no effort becomes `reasoning_effort: none`;
//     any other thinking block is dropped and the drop is named in Note
//     (a budget, an `adaptive` or `between_tools` type). The effort value
//     rides through verbatim.
//
// Effort VALUES are never translated between vocabularies (Hermes'
// `extrahigh` is not rewritten to Anthropic's `xhigh`): an upstream that
// rejects a value says so with its own error, which is the honest outcome.
func ReasoningFor(req *types.NormalizedRequest, dest string) types.OutboundReasoning {
	// An operator rule's shaping (#88) replaces the client's values first;
	// the wire-format mapping below then works on the shaped request, so a
	// rule that sets `thinking: disabled` reaches an OpenAI upstream as
	// reasoning_effort none exactly as a client-sent one would.
	effort, thinking, shapeNote := applyShaping(req)
	shaped := *req
	shaped.OutputEffort, shaped.Thinking = effort, thinking
	out := mapReasoning(&shaped, dest)
	out.Note = joinNotes(shapeNote, out.Note)
	out.Shaped = shapeNote != ""
	return out
}

// applyShaping returns the effort and thinking the operator's shaping leaves
// on req, and a note naming each knob it actually changed. A knob set to the
// value the client already sent is not a change and gets no note.
func applyShaping(req *types.NormalizedRequest) (string, *types.AnthropicThinking, string) {
	effort, thinking := req.OutputEffort, req.Thinking
	s := req.Shaping
	if s == nil {
		return effort, thinking, ""
	}
	var notes []string
	if s.Effort.Set && s.Effort.Value != effort {
		notes = append(notes, fmt.Sprintf("%s set effort %s → %s", s.Effort.Rule, orNone(effort), orNone(s.Effort.Value)))
		effort = s.Effort.Value
	}
	if s.Thinking.Set {
		var next *types.AnthropicThinking
		if s.Thinking.Value != "" {
			next = &types.AnthropicThinking{Type: s.Thinking.Value}
		}
		if from, to := types.ThinkingLabel(thinking), types.ThinkingLabel(next); from != to {
			notes = append(notes, fmt.Sprintf("%s set thinking %s → %s", s.Thinking.Rule, orNone(from), orNone(to)))
			thinking = next
		}
	}
	return effort, thinking, joinNotes(notes...)
}

func orNone(v string) string {
	if v == "" {
		return "(none)"
	}
	return v
}

func joinNotes(notes ...string) string {
	var kept []string
	for _, n := range notes {
		if n != "" {
			kept = append(kept, n)
		}
	}
	return strings.Join(kept, "; ")
}

// mapReasoning is the wire-format half of ReasoningFor: req's effort and
// thinking as dest expresses them.
func mapReasoning(req *types.NormalizedRequest, dest string) types.OutboundReasoning {
	out := types.OutboundReasoning{Effort: req.OutputEffort, Thinking: req.Thinking}
	// The OpenAI wire has no thinking field whatever the request's origin: a
	// thinking block here (an Anthropic client's, or one a rule set on an
	// OpenAI client's request) must go through the mapping, never be
	// silently left off by the body builder.
	sameFormat := req.OriginalFormat == "" || req.OriginalFormat == dest
	if sameFormat && (dest != wireOpenAI || req.Thinking == nil) {
		return out
	}

	switch dest {
	case wireAnthropic:
		// The OpenAI wire never carries a thinking block, so only the effort
		// can need mapping here.
		if req.OutputEffort == effortNone && req.Thinking == nil {
			out.Effort = ""
			out.Thinking = &types.AnthropicThinking{Type: "disabled"}
			out.Note = "reasoning_effort none → thinking disabled (no effort \"none\" on the Anthropic wire)"
		}
	case wireOpenAI:
		out.Thinking = nil
		t := req.Thinking
		if t == nil {
			return out
		}
		if t.Type == "disabled" && req.OutputEffort == "" {
			out.Effort = effortNone
			out.Note = "thinking disabled → reasoning_effort none (no thinking field on the OpenAI wire)"
			return out
		}
		out.Note = fmt.Sprintf("thinking %s dropped (no thinking field on the OpenAI wire)", types.ThinkingLabel(t))
	}
	return out
}
