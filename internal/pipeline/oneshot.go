package pipeline

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/internal/upstream"
	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// SetEmbeddingsClient wires the client one-shot calls (#127: /v1/embeddings)
// go through. Without one, such a request is refused with a 500 rather than
// sent through the chat client, which would POST it to /chat/completions. Set
// by the wiring code after construction, like SetCaptureContent.
func (p *Pipeline) SetEmbeddingsClient(c upstream.RelayClient) {
	p.embeddings = c
}

// ExecuteEmbeddings runs one /v1/embeddings request; see ExecuteOneShot.
func (p *Pipeline) ExecuteEmbeddings(ctx context.Context, payload []byte, traceID string) ([]byte, error) {
	return p.ExecuteOneShot(ctx, types.EndpointEmbeddings, payload, traceID)
}

// ExecuteOneShot runs one request to a one-shot endpoint (#127): resolve the
// model, send it, record it, and return the upstream's reply body.
//
// Most of the chat pipeline does not apply and is skipped: there is no
// conversation, so no session key, affinity pin or user turn; classifiers and
// guardrails read messages, which these bodies have none of; and nothing is
// captured, since the input is often whole documents and the reply is vectors
// or scores. What does apply: a literal model, a pinned/group alias, or the
// router's rules (matched on the endpoint's request_kind, the only signal
// set), then retries and cost from the catalog.
//
// Fallback never changes the model. Vectors from two models live in different
// spaces, so a memory store whose request silently fell back to another model
// would store vectors its later searches cannot match, with no error
// anywhere. A candidate is tried only if it is the same model as the routed
// one (same last path segment, see types.EmbeddingModelKey) on some provider.
// routing.fallback_providers is not used: its fallback takes the provider's
// first model, which is a model change.
func (p *Pipeline) ExecuteOneShot(ctx context.Context, e *types.Endpoint, payload []byte, traceID string) ([]byte, error) {
	ctx = p.logger.WithTraceID(ctx, traceID)
	start := time.Now().UTC()
	headers := headersFromContext(ctx)
	ctx, _ = upstream.WithReplyHeaders(ctx)

	req, err := types.ParseRelayRequest(e, payload)
	if err != nil {
		return nil, arbitererrors.NewTranslationError("pre_routing", err.Error(), err)
	}
	sig := types.Signals{RequestKind: e.Kind}
	failed := func(model string, route types.Route, origin string, err error) {
		p.record(store.Event{
			TraceID:          traceID,
			Format:           e.Format,
			Provider:         route.Provider,
			Model:            model,
			AliasUsed:        p.aliasName(req.Model),
			RoutingRationale: route.Rationale,
			RouteSource:      route.Source,
			FailedAttempts:   route.Failed,
			RequestKind:      sig.RequestKind,
			ItemCount:        req.ItemCount,
			Billing:          p.billingOf(route.Provider),
			ArrivalTs:        start,
			LatencyMs:        time.Since(start).Milliseconds(),
			StatusCode:       arbitererrors.StatusFor(err),
			Error:            err.Error(),
			ErrorOrigin:      origin,
			Headers:          headers,
			ReplyHeaders:     upstream.ReplyHeadersFrom(ctx).Get(),
		})
	}

	if p.embeddings == nil {
		err := arbitererrors.NewRoutingError(e.Format+": no relay client configured", nil)
		failed(req.Model, types.Route{}, refusalOrigin(err), err)
		return nil, err
	}

	route, err := p.resolveOneShotRoute(ctx, e, req.Model, sig)
	if err != nil {
		failed(req.Model, types.Route{}, refusalOrigin(err), err)
		return nil, err
	}

	resp, raw, served, err := p.tryOneShot(ctx, e, route, req)
	upstreamMs := sinceSentMs(served.SentAt)
	if err != nil {
		p.logger.LogError(ctx, "error", err, map[string]interface{}{"provider": route.Provider})
		on, origin := failedOn(route, served, err)
		failed(on.Model, on, origin, err)
		return nil, err
	}

	usage := types.Usage{InputTokens: resp.InputTokens(), CostUSD: resp.Usage.Cost}
	reported := usage.CostUSD > 0
	usage.CostUSD = p.computeCost(served.Provider, served.Model, usage)
	if !reported {
		usage.CostUSD += p.queryCost(served, resp.SearchUnits)
	}
	actualModel := ""
	if resp.Model != "" && resp.Model != served.Model {
		actualModel = resp.Model
	}
	p.record(store.Event{
		TraceID:          traceID,
		Format:           e.Format,
		Provider:         served.Provider,
		Model:            served.Model,
		ActualModel:      actualModel,
		AliasUsed:        p.aliasName(req.Model),
		RoutingRationale: served.Rationale,
		RouteSource:      served.Source,
		FailedAttempts:   served.Failed,
		RequestKind:      sig.RequestKind,
		ItemCount:        req.ItemCount,
		Billing:          p.billingOf(served.Provider),
		Usage:            usage,
		ArrivalTs:        start,
		LatencyMs:        time.Since(start).Milliseconds(),
		UpstreamMs:       upstreamMs,
		StatusCode:       http.StatusOK,
		Headers:          headers,
		ReplyHeaders:     upstream.ReplyHeadersFrom(ctx).Get(),
	})
	return raw, nil
}

// resolveOneShotRoute picks the target for a one-shot request: a model listed
// for the endpoint named literally, else a pinned/group alias whose target is
// one, else the router's rules. Whatever it lands on must be listed for the
// endpoint; any other model is refused rather than sent the wrong body.
func (p *Pipeline) resolveOneShotRoute(ctx context.Context, e *types.Endpoint, model string, sig types.Signals) (types.Route, error) {
	if route, ok := p.literalOneShotRoute(e, model); ok {
		p.logger.LogRouting(ctx, route, sig, 0)
		return route, nil
	}
	route, ok, err := p.aliasRoute(model, false)
	if err != nil {
		return types.Route{}, err
	}
	if ok {
		if why := types.WrongModeTarget(route.Config, route.Model, sig.RequestKind); why != "" {
			return types.Route{}, arbitererrors.NewUnknownModelError(fmt.Sprintf("model %q: alias resolves to %s, which cannot serve %s", model, why, e.Route))
		}
		route.Fallbacks = p.sameModelFallbacks(e, route)
		p.logger.LogRouting(ctx, route, sig, 0)
		return route, nil
	}
	// A model declared for something else, or an unknown name, is a client
	// mistake: say which, so the client is not left guessing why its model
	// "vanished".
	if _, chat := p.literalModelRoute(model); chat {
		return types.Route{}, arbitererrors.NewUnknownModelError(fmt.Sprintf("model %q is a chat model; list it under a provider's %s to use it here", model, e.List))
	}
	if p.declaredAnywhere(model) {
		return types.Route{}, arbitererrors.NewUnknownModelError(fmt.Sprintf("model %q is not %s; list it under a provider's %s to use it here", model, e.Noun, e.List))
	}
	if model != "" && (p.aliasResolver == nil || !p.aliasResolver.HasPublic(model)) {
		return types.Route{}, arbitererrors.NewUnknownModelError(fmt.Sprintf("model %q is not a configured %s or alias", model, strings.TrimPrefix(strings.TrimPrefix(e.Noun, "an "), "a ")))
	}

	// No model, or a force alias: the router decides. Its rules see only
	// request_kind (no classifier runs), and skip any target not listed for
	// this endpoint.
	routeStart := time.Now()
	route, err = p.router.Route(ctx, &types.NormalizedRequest{Model: model}, sig)
	if err != nil {
		var stopErr *arbitererrors.StopError
		if errors.As(err, &stopErr) {
			return types.Route{}, err
		}
		return types.Route{}, arbitererrors.NewRoutingError("route "+e.Format+" request", err)
	}
	if why := types.WrongModeTarget(route.Config, route.Model, sig.RequestKind); why != "" {
		// A simple router has no rules to skip; it lands on its default.
		return types.Route{}, arbitererrors.NewRoutingError(fmt.Sprintf("route %s request: the router chose %s; add a rule matching request_kind %q", e.Format, why, e.Kind), nil)
	}
	route.Fallbacks = p.sameModelFallbacks(e, route)
	p.logger.LogRouting(ctx, route, sig, time.Since(routeStart))
	return route, nil
}

// literalOneShotRoute is literalModelRoute for an endpoint's models: a name
// some provider lists for it (variant suffixes allowed), on the
// alphabetically first such provider. Other providers listing the same model
// become its fallbacks.
func (p *Pipeline) literalOneShotRoute(e *types.Endpoint, model string) (types.Route, bool) {
	if model == "" || (p.aliasResolver != nil && p.aliasResolver.HasPublic(model)) {
		return types.Route{}, false
	}
	for _, name := range p.sortedProviders() {
		cfg := p.providers[name]
		if !e.Serves(cfg, model) {
			continue
		}
		route := types.Route{
			Provider:      name,
			Model:         model,
			Config:        cfg,
			Rationale:     fmt.Sprintf("explicit model %q -> provider %q", model, name),
			Source:        "explicit",
			ExplicitModel: true,
		}
		route.Fallbacks = p.sameModelFallbacks(e, route)
		return route, true
	}
	return types.Route{}, false
}

// sameModelFallbacks lists every other provider serving route's model for
// the endpoint (by types.EmbeddingModelKey), in provider-name order, each
// sending its own declared name. This replaces the route's own fallbacks: a
// group alias's other members are different models (load rejects a group
// mixing them), and routing.fallback_providers would pick a provider's first
// model.
func (p *Pipeline) sameModelFallbacks(e *types.Endpoint, route types.Route) []types.Route {
	want := types.EmbeddingModelKey(route.Model)
	var out []types.Route
	for _, name := range p.sortedProviders() {
		if name == route.Provider {
			continue
		}
		cfg := p.providers[name]
		for _, m := range e.Models(cfg) {
			if types.EmbeddingModelKey(m) != want {
				continue
			}
			out = append(out, types.Route{
				Provider:  name,
				Model:     m,
				Config:    cfg,
				Rationale: fmt.Sprintf("same model on provider %q, after %q failed", name, route.Provider),
				Source:    "fallback",
			})
			break
		}
	}
	return out
}

func (p *Pipeline) sortedProviders() []string {
	names := make([]string, 0, len(p.providers))
	for name := range p.providers {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// tryOneShot sends to route, then its same-model fallbacks, with the
// provider's retries and the shared cooldowns. It reuses
// classifyUpstreamError so a 429 cools a provider for chat and one-shot calls
// alike. An explicit model's 429 does not fall through to another provider
// for chat; here the next candidate is the same model, so it does.
func (p *Pipeline) tryOneShot(ctx context.Context, e *types.Endpoint, route types.Route, req *types.RelayRequest) (*types.RelayResponse, []byte, types.Route, error) {
	candidates := append([]types.Route{route}, route.Fallbacks...)
	replyHeaders := upstream.ReplyHeadersFrom(ctx)
	replyHeaders.Reset()

	var lastErr error
	var trail attemptTrail
	var cooling []string
	var caps capSkips
candidates:
	for _, cand := range candidates {
		if over := p.capped(cand.Provider, cand.Model); over != nil {
			p.logCapSkip(ctx, cand, over)
			caps.add(over)
			continue
		}
		if until, on := p.onCooldown(cand.Provider); on {
			p.logger.LogUpstreamCooldown(ctx, cand.Provider, until, 0, "skipped")
			cooling = append(cooling, cand.Provider)
			continue
		}
		attempts := 1
		if cand.Config.RetryMax > 0 {
			attempts = cand.Config.RetryMax + 1
		}
		for attempt := 1; attempt <= attempts; attempt++ {
			sent := time.Now()
			replyHeaders.Reset()
			resp, raw, err := p.embeddings.Relay(ctx, e, cand, req)
			if err == nil {
				p.logger.LogUpstream(ctx, cand.Provider, http.StatusOK, time.Since(sent), types.Usage{InputTokens: resp.InputTokens()})
				cand.SentAt = sent
				return resp, raw, trail.served(cand), nil
			}
			lastErr = err
			trail.fail(cand, err, time.Since(sent))
			// Judged as a routed (non-explicit) candidate: the alternative is
			// the same model, so moving on is not a substitution.
			probe := cand
			probe.ExplicitModel = false
			switch p.classifyUpstreamError(ctx, probe, err, time.Since(sent)) {
			case actionRetrySame:
				continue
			case actionFailFast:
				return nil, nil, trail.gaveUp(), err
			default:
				continue candidates
			}
		}
	}
	if lastErr == nil && caps.any() && len(cooling) == 0 {
		return nil, nil, trail.gaveUp(), caps.err()
	}
	if lastErr == nil {
		msg := fmt.Sprintf("every provider serving %s is in cooldown (%s)", route.Model, strings.Join(cooling, ", "))
		if caps.any() {
			msg = fmt.Sprintf("no provider serving %s is available: in cooldown: %s; at a cap: %s", route.Model, strings.Join(cooling, ", "), caps.String())
		}
		lastErr = arbitererrors.NewUpstreamError(route.Provider, http.StatusTooManyRequests, msg, nil)
	}
	return nil, nil, trail.gaveUp(), lastErr
}

// declaredAnywhere reports whether some provider lists model for chat or for
// any one-shot endpoint.
func (p *Pipeline) declaredAnywhere(model string) bool {
	if model == "" {
		return false
	}
	for _, cfg := range p.providers {
		if types.ModelDeclaredIn(cfg.Models, model) || types.WrongModeTarget(cfg, model, "") != "" {
			return true
		}
	}
	return false
}

// queryCost is the per-query part of a one-shot call's price (#127): the
// catalog's cost_per_query times the billed search units a Cohere-shaped
// reply reports, or times 1. Only added when the price comes from the
// catalog: a provider-reported cost already includes it.
func (p *Pipeline) queryCost(served types.Route, searchUnits int) float64 {
	if p.costCatalog == nil {
		return 0
	}
	mc, ok := p.costCatalog.Lookup(served.Provider, served.Model)
	if !ok || mc.CostPerQuery == 0 {
		return 0
	}
	units := searchUnits
	if units <= 0 {
		units = 1
	}
	return float64(units) * mc.CostPerQuery
}
