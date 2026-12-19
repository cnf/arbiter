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

// SetEmbeddingsClient wires the client /v1/embeddings calls go through
// (#127). Without one, an embeddings request is refused with a 500 rather
// than sent through the chat client, which would POST it to
// /chat/completions. Set by the wiring code after construction, like
// SetCaptureContent.
func (p *Pipeline) SetEmbeddingsClient(c upstream.EmbeddingsClient) {
	p.embeddings = c
}

// ExecuteEmbeddings runs one /v1/embeddings request (#127): resolve the
// model, send it, record it, and return the upstream's reply body.
//
// Most of the chat pipeline does not apply and is skipped: there is no
// conversation, so no session key, affinity pin or user turn; classifiers and
// guardrails read messages, which an embeddings body has none of; and nothing
// is captured, since the input is often a whole document and the reply is
// vectors. What does apply: a literal model, a pinned/group alias, or the
// router's rules (matched on request_kind "embedding", the only signal set),
// then retries and cost from the catalog.
//
// Fallback never changes the model. Vectors from two models live in different
// spaces, so a memory store whose request silently fell back to another model
// would store vectors its later searches cannot match, with no error
// anywhere. A candidate is tried only if it is the same model as the routed
// one (same last path segment, see types.EmbeddingModelKey) on some provider.
// routing.fallback_providers is not used: its fallback takes the provider's
// first model, which is a model change.
func (p *Pipeline) ExecuteEmbeddings(ctx context.Context, payload []byte, traceID string) ([]byte, error) {
	ctx = p.logger.WithTraceID(ctx, traceID)
	start := time.Now().UTC()
	headers := headersFromContext(ctx)
	ctx, _ = upstream.WithReplyHeaders(ctx)

	req, err := types.ParseEmbeddingsRequest(payload)
	if err != nil {
		return nil, arbitererrors.NewTranslationError("pre_routing", err.Error(), err)
	}
	sig := types.Signals{RequestKind: types.RequestKindEmbedding}
	failed := func(model string, route types.Route, err error) {
		provider := upstreamFailureProvider(err)
		if provider == "" {
			provider = route.Provider
		}
		p.record(store.Event{
			TraceID:          traceID,
			Format:           types.FormatEmbeddings,
			Provider:         provider,
			Model:            model,
			AliasUsed:        p.aliasName(req.Model),
			RoutingRationale: route.Rationale,
			RouteSource:      route.Source,
			RequestKind:      sig.RequestKind,
			Billing:          p.billingOf(provider),
			ArrivalTs:        start,
			LatencyMs:        time.Since(start).Milliseconds(),
			StatusCode:       arbitererrors.StatusFor(err),
			Error:            err.Error(),
			Headers:          headers,
			ReplyHeaders:     upstream.ReplyHeadersFrom(ctx).Get(),
		})
	}

	if p.embeddings == nil {
		err := arbitererrors.NewRoutingError("embeddings: no embeddings client configured", nil)
		failed(req.Model, types.Route{}, err)
		return nil, err
	}

	route, err := p.resolveEmbeddingsRoute(ctx, req.Model, sig)
	if err != nil {
		failed(req.Model, types.Route{}, err)
		return nil, err
	}

	resp, raw, served, err := p.tryEmbeddings(ctx, route, req)
	if err != nil {
		p.logger.LogError(ctx, "error", err, map[string]interface{}{"provider": route.Provider})
		failed(route.Model, route, err)
		return nil, err
	}

	usage := types.Usage{InputTokens: resp.Usage.PromptTokens, CostUSD: resp.Usage.Cost}
	if usage.InputTokens == 0 {
		usage.InputTokens = resp.Usage.TotalTokens
	}
	usage.CostUSD = p.computeCost(served.Provider, served.Model, usage)
	actualModel := ""
	if resp.Model != "" && resp.Model != served.Model {
		actualModel = resp.Model
	}
	p.record(store.Event{
		TraceID:          traceID,
		Format:           types.FormatEmbeddings,
		Provider:         served.Provider,
		Model:            served.Model,
		ActualModel:      actualModel,
		AliasUsed:        p.aliasName(req.Model),
		RoutingRationale: served.Rationale,
		RouteSource:      served.Source,
		RequestKind:      sig.RequestKind,
		Billing:          p.billingOf(served.Provider),
		Usage:            usage,
		ArrivalTs:        start,
		LatencyMs:        time.Since(start).Milliseconds(),
		StatusCode:       http.StatusOK,
		Headers:          headers,
		ReplyHeaders:     upstream.ReplyHeadersFrom(ctx).Get(),
	})
	return raw, nil
}

// resolveEmbeddingsRoute picks the target for an embeddings request: a
// provider's declared embedding model named literally, else a pinned/group
// alias whose target is one, else the router's rules. Whatever it lands on
// must be an embedding model; a chat model is refused rather than sent an
// embeddings body.
func (p *Pipeline) resolveEmbeddingsRoute(ctx context.Context, model string, sig types.Signals) (types.Route, error) {
	if route, ok := p.literalEmbeddingRoute(model); ok {
		p.logger.LogRouting(ctx, route, sig, 0)
		return route, nil
	}
	if route, ok := p.aliasRoute(model); ok {
		if why := types.WrongModeTarget(route.Config, route.Model, sig.RequestKind); why != "" {
			return types.Route{}, arbitererrors.NewUnknownModelError(fmt.Sprintf("model %q: alias resolves to %s, which cannot serve /v1/embeddings", model, why))
		}
		route.Fallbacks = p.sameModelFallbacks(route)
		p.logger.LogRouting(ctx, route, sig, 0)
		return route, nil
	}
	// A declared chat model, or an unknown name, is a client mistake: say
	// which, so the client is not left guessing why its model "vanished".
	if _, chat := p.literalModelRoute(model); chat {
		return types.Route{}, arbitererrors.NewUnknownModelError(fmt.Sprintf("model %q is a chat model; list it under a provider's embeddings to use it here", model))
	}
	if model != "" && (p.aliasResolver == nil || !p.aliasResolver.Has(model)) {
		return types.Route{}, arbitererrors.NewUnknownModelError(fmt.Sprintf("model %q is not a configured embedding model or alias", model))
	}

	// No model, or a force alias: the router decides. Its rules see only
	// request_kind (no classifier runs), and skip any target that is not an
	// embedding model.
	routeStart := time.Now()
	route, err := p.router.Route(ctx, &types.NormalizedRequest{Model: model}, sig)
	if err != nil {
		var stopErr *arbitererrors.StopError
		if errors.As(err, &stopErr) {
			return types.Route{}, err
		}
		return types.Route{}, arbitererrors.NewRoutingError("route embeddings request", err)
	}
	if why := types.WrongModeTarget(route.Config, route.Model, sig.RequestKind); why != "" {
		// A simple router has no rules to skip; it lands on its default.
		return types.Route{}, arbitererrors.NewRoutingError(fmt.Sprintf("route embeddings request: the router chose %s; add a rule matching request_kind %q", why, types.RequestKindEmbedding), nil)
	}
	route.Fallbacks = p.sameModelFallbacks(route)
	p.logger.LogRouting(ctx, route, sig, time.Since(routeStart))
	return route, nil
}

// literalEmbeddingRoute is literalModelRoute for embedding models: a name
// some provider lists under embeddings (variant suffixes allowed), on the
// alphabetically first such provider. Other providers listing the same model
// become its fallbacks.
func (p *Pipeline) literalEmbeddingRoute(model string) (types.Route, bool) {
	if model == "" || (p.aliasResolver != nil && p.aliasResolver.Has(model)) {
		return types.Route{}, false
	}
	for _, name := range p.sortedProviders() {
		cfg := p.providers[name]
		if !cfg.ServesEmbedding(model) {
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
		route.Fallbacks = p.sameModelFallbacks(route)
		return route, true
	}
	return types.Route{}, false
}

// sameModelFallbacks lists every other provider serving route's embedding
// model (by types.EmbeddingModelKey), in provider-name order, each sending
// its own declared name. This replaces the route's own fallbacks: a group
// alias's other members are different models (load rejects a group mixing
// embedding models), and routing.fallback_providers would pick a provider's
// first model.
func (p *Pipeline) sameModelFallbacks(route types.Route) []types.Route {
	want := types.EmbeddingModelKey(route.Model)
	var out []types.Route
	for _, name := range p.sortedProviders() {
		if name == route.Provider {
			continue
		}
		cfg := p.providers[name]
		for _, m := range cfg.Embeddings {
			if types.EmbeddingModelKey(m) != want {
				continue
			}
			out = append(out, types.Route{
				Provider:  name,
				Model:     m,
				Config:    cfg,
				Rationale: fmt.Sprintf("same embedding model on provider %q, after %q failed", name, route.Provider),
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

// tryEmbeddings sends to route, then its same-model fallbacks, with the
// provider's retries and the shared cooldowns. It reuses
// classifyUpstreamError so a 429 cools a provider for chat and embeddings
// alike. An explicit model's 429 does not fall through to another provider
// for chat; here the next candidate is the same model, so it does.
func (p *Pipeline) tryEmbeddings(ctx context.Context, route types.Route, req *types.EmbeddingsRequest) (*types.EmbeddingsResponse, []byte, types.Route, error) {
	candidates := append([]types.Route{route}, route.Fallbacks...)
	replyHeaders := upstream.ReplyHeadersFrom(ctx)
	replyHeaders.Reset()

	var lastErr error
	var cooling []string
candidates:
	for _, cand := range candidates {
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
			resp, raw, err := p.embeddings.Embed(ctx, cand, req)
			if err == nil {
				p.logger.LogUpstream(ctx, cand.Provider, http.StatusOK, time.Since(sent), types.Usage{InputTokens: resp.Usage.PromptTokens})
				return resp, raw, cand, nil
			}
			lastErr = err
			// Judged as a routed (non-explicit) candidate: the alternative is
			// the same model, so moving on is not a substitution.
			probe := cand
			probe.ExplicitModel = false
			switch p.classifyUpstreamError(ctx, probe, err, time.Since(sent)) {
			case actionRetrySame:
				continue
			case actionFailFast:
				return nil, nil, types.Route{}, err
			default:
				continue candidates
			}
		}
	}
	if lastErr == nil {
		lastErr = arbitererrors.NewUpstreamError(route.Provider, http.StatusTooManyRequests,
			fmt.Sprintf("every provider serving %s is in cooldown (%s)", route.Model, strings.Join(cooling, ", ")), nil)
	}
	return nil, nil, types.Route{}, lastErr
}
