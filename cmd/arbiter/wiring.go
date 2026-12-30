package main

import (
	"context"
	"fmt"
	"time"

	"github.com/cnf/arbiter/internal/classifier"
	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/internal/guardrail"
	"github.com/cnf/arbiter/internal/logging"
	"github.com/cnf/arbiter/internal/pipeline"
	"github.com/cnf/arbiter/internal/router"
	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/internal/translator"
	"github.com/cnf/arbiter/internal/upstream"
	"github.com/cnf/arbiter/pkg/types"
)

// buildPipeline turns config into a fully wired Pipeline: provider table,
// translator, classifiers, router, guardrails, upstream client. This is the
// one place that knows how config type-names map to concrete constructors —
// adding a new classifier/router/guardrail type means adding a case here.
func buildPipeline(cfg *config.Config, logger logging.Logger, writer store.Writer, cooldowns *pipeline.CooldownStore, reader *store.Reader, quotaLookup router.QuotaLookup, ledger *pipeline.UsageLedger) (*pipeline.Pipeline, error) {
	providers := make(map[string]types.ProviderConfig, len(cfg.Providers))
	for name, pc := range cfg.Providers {
		timeout := 60 * time.Second
		if pc.Timeout != "" {
			if d, err := time.ParseDuration(pc.Timeout); err == nil {
				timeout = d
			}
		}
		var cacheTTL time.Duration
		if pc.CacheTTL != "" {
			if d, err := time.ParseDuration(pc.CacheTTL); err == nil {
				cacheTTL = d
			}
		}
		providers[name] = types.ProviderConfig{
			Name:          name,
			Type:          pc.Type,
			Endpoint:      pc.Endpoint,
			APIKey:        pc.Key,
			Models:        pc.Models,
			Embeddings:    pc.Embeddings,
			Rerank:        pc.Rerank,
			Decisions:     pc.Decisions,
			DecisionsURL:  pc.DecisionsURL,
			DecisionsType: pc.DecisionsType,
			Headers:       pc.Headers,
			Timeout:       timeout,
			RetryMax:      pc.RetryMax,
			CacheTTL:      cacheTTL,

			SendSessionID: pc.SendSessionID,
			Billing:       pc.Billing,
			Budget:        pc.Budget.Caps(),
			Limits:        pc.RequestLimits(),
		}
	}

	catalog := modelCostEntries(cfg.ModelCatalog)
	resolver := buildAliasResolver(cfg.Aliases, providers, catalog)
	resolver.SetQuota(quotaLookup)

	// The catalog also answers the pipeline's cost computation: when an
	// upstream reports no cost (plain Anthropic/OpenAI), the pipeline prices
	// the request from these same rows. nil when no catalog is configured.
	var costLookup router.CostLatencyLookup
	if len(catalog) > 0 {
		costLookup = router.NewStaticCatalog(catalog)
	}

	// Built here rather than lower down: a model-backed classifier ("llm",
	// "decisions") needs a real client to route its own classification calls
	// through, and resolver/providers to resolve the alias it's configured
	// against — the same three things every other classifier type doesn't need
	// at all. One HTTPClient serves both roles: a decisions call is a third
	// method on it, not a second client.
	t := translator.NewDefaultTranslator()
	u := upstream.NewHTTPClient(t)
	u.SetRateLimitHeaderObserver(logger.LogRateLimitHeaders)
	if ledger != nil {
		u.SetRequestCounter(ledger.CountRequest)
	}

	classifiers, err := buildClassifiers(cfg.Classifiers, resolver, providers, u, u)
	if err != nil {
		return nil, err
	}

	routers := make([]router.Router, 0, len(cfg.Routers))
	for _, rc := range cfg.Routers {
		r, err := buildRouter(rc, providers, resolver, costLookup, quotaLookup)
		if err != nil {
			return nil, fmt.Errorf("router %q: %w", rc.Name, err)
		}
		routers = append(routers, r)
	}
	if len(routers) == 0 {
		return nil, fmt.Errorf("no routers configured")
	}
	mainRouter := combineRouters(routers)

	preGuardrails := make([]guardrail.Guardrail, 0, len(cfg.Guardrails.Pre))
	// pinClearers collects pre-guardrails that clear session-affinity pins (an
	// unpin directive). They are wired to the pipeline's affinity store after
	// it is built, below — the store does not exist yet here.
	var pinClearers []guardrail.PinClearer
	for _, gc := range cfg.Guardrails.Pre {
		g, err := buildGuardrail(gc, countSource(reader))
		if err != nil {
			return nil, fmt.Errorf("guardrail %q: %w", gc.Name, err)
		}
		preGuardrails = append(preGuardrails, g)
		if c, ok := g.(guardrail.PinClearer); ok {
			pinClearers = append(pinClearers, c)
		}
	}
	postGuardrails := make([]guardrail.PostGuardrail, 0, len(cfg.Guardrails.Post))
	var flaggers []guardrail.ReplyFlagger
	for _, gc := range cfg.Guardrails.Post {
		g, f, err := buildPostGuardrail(gc)
		if err != nil {
			return nil, fmt.Errorf("guardrail %q: %w", gc.Name, err)
		}
		if f != nil {
			flaggers = append(flaggers, f)
			continue
		}
		postGuardrails = append(postGuardrails, g)
	}

	var defaultCacheTTL time.Duration
	if cfg.SessionAffinity.DefaultTTL != "" {
		if d, err := time.ParseDuration(cfg.SessionAffinity.DefaultTTL); err == nil {
			defaultCacheTTL = d
		}
	}

	// Affinity pins are persisted so they survive a reload (which rebuilds this
	// whole pipeline) and a restart. With no store configured there is nothing
	// to persist to, and pins stay in memory — today's behaviour, and the
	// correct degradation.
	var pinner pipeline.Pinner
	if sp, ok := writer.(store.Pinner); ok {
		pinner = affinityPinner{sp}
	}

	p := pipeline.NewPipeline(t, t, t, classifiers, mainRouter, u, providers, cfg.Routing.FallbackProviders, preGuardrails, postGuardrails, logger, defaultCacheTTL, resolver, writer, costLookup, pinner, cooldowns)
	// Every event this pipeline records is stamped with the hash of the config
	// that built it, so spend can be compared across config changes.
	p.SetConfigEpoch(cfg.Epoch())
	// Validated at load; unset keeps the pipeline's default.
	if d, err := time.ParseDuration(cfg.Routing.MaxRetryWait); err == nil {
		p.SetMaxRetryWait(d)
	}
	// Body capture is wiring-time policy, so it rides the same path as the
	// epoch rather than joining the constructor's positional arguments.
	p.SetCaptureContent(cfg.Storage.CaptureContent)
	// /v1/embeddings (#127) goes through the same HTTP client, on its own
	// method: its body and reply are not a chat completion.
	p.SetEmbeddingsClient(u)
	// Same reasoning: no_pin is config policy decided at wiring time, not a
	// per-request computation, so it is set once here rather than threaded
	// through the constructor.
	p.SetNoPin(cfg.SessionAffinity.NoPin)
	// A pre-guardrail that clears pins (unpin) needs the pipeline's affinity
	// store, which only exists once the pipeline is built — so it is handed
	// over here, after construction, not through the guardrail constructors.
	p.SetGuardrailPins(pinClearers...)
	p.SetReplyFlaggers(flaggers...)
	// Budget caps and request limits (#14). The ledger is shared across reloads like the
	// cooldowns; classifiers pick their own provider, so they get the check.
	p.SetLedger(ledger)
	p.SetBudget(cfg.Budget.Caps())
	for _, c := range classifiers {
		if pc, ok := c.(classifier.ProviderChecked); ok {
			pc.SetProviderCheck(p.CheckCaps)
		}
	}
	return p, nil
}

// affinityPinner adapts the store's pin API onto the pipeline's narrow Pinner
// interface.
//
// The two use different record types on purpose — the store must not import the
// pipeline (the pipeline already imports the store), and a shared type would
// make the persisted format and the pipeline's internal struct change together
// by accident. The adapter is the one place that knows both, so a change to
// either surface is a compile error here rather than silent data drift.
type affinityPinner struct{ s store.Pinner }

func (a affinityPinner) SavePin(ctx context.Context, p pipeline.AffinityPinRecord) error {
	return a.s.SavePin(ctx, store.AffinityPin{
		SessionKey:     p.SessionKey,
		PromptHash:     p.PromptHash,
		RequestedModel: p.RequestedModel,
		RequestKind:    p.RequestKind,
		ShapingJSON:    p.ShapingJSON,
		OriginJSON:     p.OriginJSON,
		Provider:       p.Provider,
		Model:          p.Model,
		ExpiresAt:      p.ExpiresAt,
	})
}

func (a affinityPinner) LoadPin(ctx context.Context, sessionKey, promptHash string) (pipeline.AffinityPinRecord, bool, error) {
	rec, ok, err := a.s.LoadPin(ctx, sessionKey, promptHash)
	if err != nil || !ok {
		return pipeline.AffinityPinRecord{}, ok, err
	}
	return pipeline.AffinityPinRecord{
		SessionKey:     rec.SessionKey,
		PromptHash:     rec.PromptHash,
		RequestedModel: rec.RequestedModel,
		RequestKind:    rec.RequestKind,
		ShapingJSON:    rec.ShapingJSON,
		OriginJSON:     rec.OriginJSON,
		Provider:       rec.Provider,
		Model:          rec.Model,
		ExpiresAt:      rec.ExpiresAt,
	}, true, nil
}

func (a affinityPinner) DeletePin(ctx context.Context, sessionKey, promptHash string) error {
	return a.s.DeletePin(ctx, sessionKey, promptHash)
}

func combineRouters(routers []router.Router) router.Router {
	if len(routers) == 1 {
		return routers[0]
	}
	return router.NewChainedRouter("chained", routers)
}
