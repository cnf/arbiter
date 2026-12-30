package guardrail

import (
	"context"

	"github.com/cnf/arbiter/pkg/types"
)

// Guardrail is a pre-request hook that enforces policies: it runs on the
// NormalizedRequest before routing/upstream. Everything from prompt
// injection to rate limiting to (eventually) memory retrieval is a
// guardrail — there's no special-cased path for any of it.
type Guardrail interface {
	Name() string
	ApplyPre(ctx context.Context, req *types.NormalizedRequest) (*types.NormalizedRequest, error)
	ShouldRun(req *types.NormalizedRequest) bool
}

// PostGuardrail is a hook on the model's complete reply, before any of it is
// sent to the client. An error refuses the reply.
//
// It is separate from Guardrail so that a type which only shapes requests
// cannot be placed in guardrails.post, where it would do nothing (#152).
//
// ApplyPost may change the text of text blocks, but must keep the number and
// order of blocks: a streamed reply is mapped back onto its events by position.
type PostGuardrail interface {
	Name() string
	ApplyPost(ctx context.Context, resp *types.NormalizedResponse, route types.Route) (*types.NormalizedResponse, error)
}

// SystemPromptGuardrail injects or overrides system prompts. With
// override=false (the common case) it prepends the configured prompt ahead
// of whatever the client sent, so Arbiter's baseline personality/instructions
// always apply but client-supplied instructions aren't silently discarded.
// With override=true the client's system prompt is replaced entirely.
type SystemPromptGuardrail struct {
	name     string
	prompt   string
	override bool
}

// NewSystemPromptGuardrail creates a system prompt guardrail.
func NewSystemPromptGuardrail(name, prompt string, override bool) *SystemPromptGuardrail {
	return &SystemPromptGuardrail{
		name:     name,
		prompt:   prompt,
		override: override,
	}
}

func (spg *SystemPromptGuardrail) Name() string {
	return spg.name
}

func (spg *SystemPromptGuardrail) ApplyPre(ctx context.Context, req *types.NormalizedRequest) (*types.NormalizedRequest, error) {
	if spg.override || req.SystemPrompt == "" {
		req.SystemPrompt = spg.prompt
	} else {
		req.SystemPrompt = spg.prompt + "\n\n" + req.SystemPrompt
	}
	return req, nil
}

func (spg *SystemPromptGuardrail) ShouldRun(req *types.NormalizedRequest) bool {
	return true
}
