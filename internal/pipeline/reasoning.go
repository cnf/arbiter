package pipeline

import (
	"context"

	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/internal/translator"
	"github.com/cnf/arbiter/pkg/types"
)

// stampReasoning records the client's reasoning request and what was actually
// sent to provider (#88). The sent values are recomputed with the same pure
// function the outbound body builder uses (translator.ReasoningFor), so the
// row cannot claim something the wire did not carry. A provider Arbiter does
// not know (or "", a request that never reached an upstream) leaves the sent
// side empty rather than guessing.
func (p *Pipeline) stampReasoning(ev *store.Event, req *types.NormalizedRequest, provider string) {
	ev.ClientThinking = types.ThinkingLabel(req.Thinking)
	cfg, ok := p.providers[provider]
	if !ok {
		return
	}
	wire := translator.WireOf(cfg.Type)
	if wire == "" {
		return
	}
	sent := translator.ReasoningFor(req, wire)
	ev.SentEffort = sent.Effort
	ev.SentThinking = types.ThinkingLabel(sent.Thinking)
	ev.ReasoningNote = sent.Note
	ev.ReasoningShaped = sent.Shaped
}

// recordClient records a client request's event with its reasoning columns
// stamped (see stampReasoning). provider is the one the request was sent to,
// or "" when it never reached an upstream.
func (p *Pipeline) recordClient(req *types.NormalizedRequest, provider string, ev store.Event) {
	p.stampReasoning(&ev, req, provider)
	ev.Billing = p.billingOf(provider)
	ev.UserTurn = req.UserTurn
	p.record(ev)
}

// logReasoningMapped logs, per candidate, a reasoning request that is about
// to reach the upstream in a different shape than the client sent it. The
// stored row carries the same note; the log line is what an operator tailing
// the service sees at the moment it happens.
func (p *Pipeline) logReasoningMapped(ctx context.Context, cand types.Route, req *types.NormalizedRequest) {
	wire := translator.WireOf(cand.Config.Type)
	if wire == "" {
		return
	}
	if note := translator.ReasoningFor(req, wire).Note; note != "" {
		p.logger.LogReasoningMapped(ctx, cand.Provider, note)
	}
}
