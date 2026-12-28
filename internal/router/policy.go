package router

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// PolicyCondition is the match criteria for a PolicyRule. A zero-value field
// is a wildcard (not checked); a zero-value PolicyCondition matches any
// signals, which is useful as a catch-all rule ahead of a SimpleRouter
// fallback in a ChainedRouter.
type PolicyCondition struct {
	Domain       string
	Difficulty   string
	Capabilities []string // every entry must appear in signals.RequiredCapabilities
	Workload     string   // one of types.KnownWorkloads (or types.UnmatchedValue)

	// Tags matches signals.Tags as a SUBSET requirement, exactly like
	// Capabilities: every listed tag must be present. An unset Tags is a
	// wildcard. Tags are freeform operator-owned labels Arbiter assigns no
	// meaning to — distinct from Capabilities ("the model must be able to do
	// X"); the two are matched against separate signal fields and never
	// conflated. A tag selects which rules a request hits; it never filters
	// which models are viable (that is Capabilities/requires_input_modalities).
	Tags []string

	// RequestKind matches types.Signals.RequestKind exactly ("title", later
	// "subagent"). Unlike Domain/Difficulty/Workload this is not a contested
	// routing axis — it carries no confidence and no force-alias can
	// override it — but it is still a legitimate thing to route ON: a
	// title-generation call is who's asking, not what the request is about,
	// and #11 exists to send that traffic to a cheap/fast alias instead of
	// whatever model the client happened to name.
	RequestKind string

	// Effort matches types.Signals.ClientEffort — the reasoning-effort knob
	// the client itself sent. Like RequestKind it is a request FACT, not a
	// contested axis (no confidence, no classifier fills it), but routing on
	// it is legitimate: "a request that asked for high effort goes to the
	// strong model" is a rule an operator may well want, and it does not
	// require overriding what the client asked for.
	//
	// Note this is the NAME each client uses for its own scale (Anthropic
	// "low"/"medium"/"high", Hermes' longer scale), matched verbatim — there
	// is no cross-vocabulary ordering here, only equality.
	Effort string

	// RequiresInputModalities guards the rule's *target* rather than matching
	// the request: every entry must be something the target model accepts
	// ("text", "image", "file"). A rule whose target cannot satisfy it is
	// SKIPPED and matching continues, which is what lets a chain of rules read
	// as "use the vision model when there is an image, otherwise this one".
	//
	// Deliberately a separate field from Capabilities, which matches the
	// request's own required capabilities. The two vocabularies are different
	// things — signals say what the request NEEDS, modalities say what a model
	// ACCEPTS — and folding them together would silently change what every
	// existing `when: {capabilities: ...}` rule means.
	RequiresInputModalities []string

	// QuotaUsedBelow guards the rule's TARGET provider against its
	// subscription quota windows (#90 phase 3): key is a window name ("5h",
	// "7d"), value a used fraction (0..1) that must be strictly BELOW the
	// threshold for the rule to apply. Like RequiresInputModalities it is a
	// target guard evaluated after the target resolves, so a rule over
	// threshold is skipped and matching continues to the next rule.
	//
	// Only positive evidence skips: a reading OVER the threshold. An unknown
	// reading (nothing observed yet, or a window that has already reset) lets
	// the rule apply — skipping on unknown would stop the very traffic that
	// refreshes the reading, locking the provider out of routing for good.
	// Every skip is bounded: the reading that caused it expires at its
	// window's reset, so nothing can be locked out past the window it was
	// measured in. A request that then really is over gets a 429, which the
	// cooldown store records (also timed).
	QuotaUsedBelow map[string]float64
}

// QuotaLookup answers how much of a subscription window the provider's traffic
// has used (#90 phase 3). ok=false means no evidence: no reading, or a window
// that has already reset (so the new window is empty). A caller deciding
// whether to route on this must read !ok as "no reason to block", never as
// "full".
type QuotaLookup interface {
	WindowUtilization(provider, window string) (utilization float64, ok bool)
}

// Matches reports whether signals satisfy this condition.
func (c PolicyCondition) Matches(sig types.Signals) bool {
	if c.Domain != "" && c.Domain != sig.Domain {
		return false
	}
	if c.Difficulty != "" && c.Difficulty != sig.Difficulty {
		return false
	}
	if c.Workload != "" && c.Workload != sig.Workload {
		return false
	}
	if c.RequestKind != "" && c.RequestKind != sig.RequestKind {
		return false
	}
	if c.Effort != "" && c.Effort != sig.ClientEffort {
		return false
	}
	for _, want := range c.Capabilities {
		found := false
		for _, have := range sig.RequiredCapabilities {
			if want == have {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	// Tags are a subset requirement exactly like capabilities: every listed
	// tag must be present, and an unset Tags field is a wildcard (the loop
	// does not run). Tags and capabilities are matched against their OWN
	// signal set — the two are never conflated, see types.Signals.Tags.
	for _, want := range c.Tags {
		found := false
		for _, have := range sig.Tags {
			if want == have {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// String renders only the configured predicates that participated in a match.
// A condition with no predicates is an explicit catch-all.
func (c PolicyCondition) String() string {
	parts := make([]string, 0, 6)
	if c.Domain != "" {
		parts = append(parts, fmt.Sprintf("domain=%q", c.Domain))
	}
	if c.Difficulty != "" {
		parts = append(parts, fmt.Sprintf("difficulty=%q", c.Difficulty))
	}
	if len(c.Capabilities) > 0 {
		parts = append(parts, fmt.Sprintf("capabilities=%v", c.Capabilities))
	}
	if len(c.Tags) > 0 {
		parts = append(parts, fmt.Sprintf("tags=%v", c.Tags))
	}
	if c.Workload != "" {
		parts = append(parts, fmt.Sprintf("workload=%q", c.Workload))
	}
	if c.RequestKind != "" {
		parts = append(parts, fmt.Sprintf("request_kind=%q", c.RequestKind))
	}
	if c.Effort != "" {
		parts = append(parts, fmt.Sprintf("effort=%q", c.Effort))
	}
	if len(c.RequiresInputModalities) > 0 {
		parts = append(parts, fmt.Sprintf("requires_input_modalities=%v", c.RequiresInputModalities))
	}
	if len(c.QuotaUsedBelow) > 0 {
		// Sorted so the description is stable between renders (a map's order
		// is random) and matches the recorded rationale.
		windows := make([]string, 0, len(c.QuotaUsedBelow))
		for w := range c.QuotaUsedBelow {
			windows = append(windows, w)
		}
		sort.Strings(windows)
		for _, w := range windows {
			parts = append(parts, fmt.Sprintf("quota:%s<%.2g", w, c.QuotaUsedBelow[w]))
		}
	}
	if len(parts) == 0 {
		return "match all"
	}
	return strings.Join(parts, " ")
}

// PolicyRule maps a condition to a routing target. Exactly one of Target
// (an alias name, resolved via AliasResolver), Provider/Model (a literal
// provider reference), or Stop (a terminal refusal) must be set. Model is
// optional within the literal form: if unset, the request's own model (if
// any) is preserved, otherwise the provider's first configured model is
// used — same fallback SimpleRouter uses.
type PolicyRule struct {
	When     PolicyCondition
	Target   string // alias name; mutually exclusive with Provider/Model/Stop
	Provider string
	Model    string

	// Stop makes a matched rule terminal: rather than resolving to a route,
	// it refuses the request outright with its own status and message. Set
	// only via the "stop" target shape — mutually exclusive with
	// Target/Provider/Model. See arbitererrors.StopError for why this
	// short-circuits ChainedRouter instead of falling through it like an
	// ordinary "no rule matched" miss.
	Stop *StopTarget

	// Set is the rule's reasoning shaping (`set: {effort, thinking}`, #88).
	// A rule may route, shape, or both. A shape-only rule (Set with no
	// target) applies its values and matching continues to later rules; a
	// routing rule applies its own Set with its route. Where two matched
	// rules set the same knob the earlier wins, like first-match routing.
	Set *types.ReasoningShaping

	// NoPin opts the request out of session pinning (#132), carried on
	// types.Route.NoPin. A rule targeting an alias that declares no_pin gets
	// it as well. On a rule with no route (phase 2) it works like a
	// shape-only Set: it applies and matching continues, so a classifier's
	// label can opt a request out without the rule choosing where it goes.
	NoPin bool
}

// ShapesOnly reports whether the rule only annotates the request — shapes it
// (Set), opts it out of pinning (NoPin), or both — without choosing a route.
func (r PolicyRule) ShapesOnly() bool {
	return (r.Set != nil || r.NoPin) && r.Stop == nil && r.Target == "" && r.Provider == ""
}

// ShapedMissError is a policy router's "no rule matched" when a shape-only
// rule DID match on the way: the route falls to the next router in a chain,
// but what that rule decided must not be lost with it — a `when:
// {request_kind: title} set: {...}` rule in front of a simple router would
// otherwise silently do nothing. ChainedRouter merges Shaping and NoPin into
// whatever route it finds next.
type ShapedMissError struct {
	Shaping *types.ReasoningShaping
	// NoPin: a matched no_pin-only rule opted the request out (#132).
	NoPin bool
	Err   error
}

func (e *ShapedMissError) Error() string { return e.Err.Error() }
func (e *ShapedMissError) Unwrap() error { return e.Err }

// StopTarget is a rule's terminal-refusal target: `target: {stop: {error,
// message}}`. StatusCode is the HTTP status returned to the client (any
// value the operator chooses — 406 in the ticket's example, but nothing
// requires it to be a 4xx); Message is returned verbatim as the error body.
type StopTarget struct {
	StatusCode int
	Message    string
}

// PolicyRouter picks a provider by matching classifier signals against an
// ordered list of rules — the first match wins. Unlike SimpleRouter, it does
// not fall back to a default: a request that matches no rule is an error,
// which is deliberate — it lets ChainedRouter fall through to a
// SimpleRouter (or another PolicyRouter) configured after it.
type PolicyRouter struct {
	name           string
	rules          []PolicyRule
	providerConfig map[string]types.ProviderConfig
	resolver       *AliasResolver // nil when no aliases are configured

	// catalog answers "what does this model accept", for rules that guard on
	// their target's input modalities. nil when no catalog is configured, in
	// which case a guarded rule cannot be verified and is skipped rather than
	// assumed to pass — an unverifiable claim must not route a request to a
	// model that may reject it.
	catalog CostLatencyLookup

	// quota answers how full a provider's subscription windows are (#90 phase
	// 3), for rules guarding on `quota_used_below`. nil when no quota source
	// is configured: a guards rule cannot be verified then, and is skipped
	// rather than assumed to pass, same as a missing catalog row above.
	quota QuotaLookup
}

// NewPolicyRouter creates a signals-driven router. resolver may be nil when
// the config declares no aliases, in which case rules must use the literal
// provider/model form. catalog may be nil when no cost/latency catalog is
// configured; it is only consulted by rules that set
// RequiresInputModalities. quota may be nil when no quota source is
// configured; it is only consulted by rules that set QuotaUsedBelow.
func NewPolicyRouter(name string, rules []PolicyRule, providerConfig map[string]types.ProviderConfig, resolver *AliasResolver, catalog CostLatencyLookup, quota QuotaLookup) *PolicyRouter {
	return &PolicyRouter{
		name:           name,
		rules:          rules,
		providerConfig: providerConfig,
		resolver:       resolver,
		catalog:        catalog,
		quota:          quota,
	}
}

// Route returns the provider/model from the first matching rule. A matched
// rule with a Stop target returns an *arbitererrors.StopError instead of a
// route — a deliberate refusal, not a routing failure — so the caller
// (ChainedRouter, the pipeline) can tell the two apart. See StopError's own
// doc for why that distinction matters.
func (pr *PolicyRouter) Route(ctx context.Context, req *types.NormalizedRequest, signals types.Signals) (types.Route, error) {
	var shaping *types.ReasoningShaping
	// noPin: a matched no_pin-only rule opted the request out (#132); it
	// sticks to whichever rule (or later router) finally routes.
	var noPin bool
	// sizeMisses are rules that matched the signals but whose target was too
	// small for the request (#98). If routing then ends on a stop rule or on
	// no match, it is reported as a context-window error, not as the stop or
	// the miss: the signals did match a rule, so a "no route" answer would
	// send the operator after a classifier problem that is not there, and
	// the client would not know to compact.
	var sizeMisses []string
	for i, rule := range pr.rules {
		if !rule.When.Matches(signals) {
			continue
		}

		if rule.ShapesOnly() {
			shaping = types.MergeShaping(shaping, rule.Set.WithRule(pr.ruleName(i)))
			noPin = noPin || rule.NoPin
			continue
		}

		if rule.Stop != nil {
			if len(sizeMisses) > 0 {
				return types.Route{}, sizeMissError(sizeMisses)
			}
			return types.Route{}, arbitererrors.NewStopError(rule.Stop.StatusCode, rule.Stop.Message)
		}

		route, err := pr.routeFor(rule, req, signals)
		if err != nil {
			return types.Route{}, fmt.Errorf("router %q: rule %d: %w", pr.name, i, err)
		}

		// A rule whose target cannot accept what the rule demands is skipped,
		// and matching continues to the next rule. This is what makes a chain
		// read as "send image traffic here, everything else there" without the
		// operator having to express the negative case.
		if unmet := pr.unmetModalities(rule.When, route); len(unmet) > 0 {
			continue
		}
		// Same for what the target IS (#127): an embeddings request skips a
		// rule naming a chat model, and a chat request one naming a model
		// that only embeds — a rule matching on tags alone could otherwise
		// send either to the wrong endpoint.
		if types.WrongModeTarget(route.Config, route.Model, signals.RequestKind) != "" {
			continue
		}
		// Same for size (#91): a target whose context window cannot take this
		// request, or cannot back the window the client's alias promises, is
		// skipped so the next rule can name a bigger model.
		if why := pr.windowMiss(req, route); why != "" {
			sizeMisses = append(sizeMisses, fmt.Sprintf("rule %d (%s) -> %s/%s: %s", i, rule.When, route.Provider, route.Model, why))
			continue
		}
		// And for quota (#90 phase 3): a target provider whose subscription
		// window is at or over the rule's threshold — or whose reading is
		// unknown — is skipped, so the rule after it takes the traffic.
		if pr.quotaMiss(rule.When, route) {
			continue
		}

		route.Shaping = types.MergeShaping(shaping, rule.Set.WithRule(pr.ruleName(i)))
		route.NoPin = noPin || rule.NoPin || (rule.Target != "" && pr.resolver.NoPin(rule.Target))
		return route, nil
	}

	if len(sizeMisses) > 0 {
		return types.Route{}, sizeMissError(sizeMisses)
	}
	miss := fmt.Errorf("router %q: no rule matched signals (%s)", pr.name, signalsDescription(signals))
	if shaping != nil || noPin {
		return types.Route{}, &ShapedMissError{Shaping: shaping, NoPin: noPin, Err: miss}
	}
	return types.Route{}, miss
}

// sizeMissError reports rules that matched but were skipped for size (#98).
// Its wording is Arbiter's own: Hermes's error parser does not read a window
// out of it (see the ContextWindowError in the pipeline's tryUpstream).
func sizeMissError(misses []string) *arbitererrors.ContextWindowError {
	return arbitererrors.NewContextWindowError(
		"a routing rule matched, but its model cannot take this request; compact the conversation, or route these requests to a bigger model: " +
			strings.Join(misses, "; "))
}

// ruleName is how a rule is named in the record and the UI.
func (pr *PolicyRouter) ruleName(i int) string {
	return fmt.Sprintf("router %q rule %d", pr.name, i)
}

// unmetModalities returns the required modalities the route's target model does
// not advertise. An empty result means the rule may be used.
//
// Three cases are deliberately distinguished:
//
//   - No requirement, or no catalog to consult: nothing to check. A catalog-less
//     router cannot verify a guarded rule, and an unverifiable guard must not
//     pass silently, so the caller treats a nil catalog as "skip the rule".
//   - The model has no capability data (unknown): also unverifiable. Unknown is
//     not permission — routing image traffic to a model whose support is simply
//     unstated is the guess this whole feature exists to stop.
//   - The model states its modalities: check them directly.
func (pr *PolicyRouter) unmetModalities(when PolicyCondition, route types.Route) []string {
	if len(when.RequiresInputModalities) == 0 {
		return nil
	}
	if pr.catalog == nil {
		return when.RequiresInputModalities
	}
	cost, ok := pr.catalog.Lookup(route.Provider, route.Model)
	if !ok || len(cost.InputModalities) == 0 {
		// No catalog row, or a row that states nothing about modalities.
		return when.RequiresInputModalities
	}
	var unmet []string
	for _, want := range when.RequiresInputModalities {
		found := false
		for _, have := range cost.InputModalities {
			if want == have {
				found = true
				break
			}
		}
		if !found {
			unmet = append(unmet, want)
		}
	}
	return unmet
}

// quotaMiss reports whether route's provider fails the rule's quota guard: a
// window whose reading is at or over its threshold. Only positive evidence
// skips — an unknown reading (no reading, or a window that has already reset)
// lets the rule apply, because skipping on unknown stops the traffic that is
// the only way the reading ever gets refreshed.
//
// Strictly below is the bar: `quota_used_below: {"5h": 0.9}` applies at 0.899
// and stops at 0.9, so the number an operator reads in the config is the
// number the window stops at.
func (pr *PolicyRouter) quotaMiss(when PolicyCondition, route types.Route) bool {
	_, over := overQuota(pr.quota, route.Provider, when.QuotaUsedBelow)
	return over
}

// overQuota reports whether any of provider's windows has a reading at or over
// its threshold in usedBelow, and names the first such window ("5h 93% used").
// It is the one test behind both the rule guard (quotaMiss) and the group
// member guard (QuotaGuard); a nil quota knows nothing, so nothing is over.
func overQuota(quota QuotaLookup, provider string, usedBelow map[string]float64) (string, bool) {
	if quota == nil {
		return "", false
	}
	for _, window := range slices.Sorted(maps.Keys(usedBelow)) {
		used, ok := quota.WindowUtilization(provider, window)
		if ok && used >= usedBelow[window] {
			return fmt.Sprintf("%s %.0f%% used", window, used*100), true
		}
	}
	return "", false
}

// windowMiss says why route's model cannot take req, or "" when it can. See
// types.WindowFit for how an unstated window is treated.
func (pr *PolicyRouter) windowMiss(req *types.NormalizedRequest, route types.Route) string {
	var maxIn *int
	if pr.catalog != nil {
		if c, ok := pr.catalog.Lookup(route.Provider, route.Model); ok {
			maxIn = c.MaxInputTokens
		}
	}
	return types.WindowFit(maxIn, types.EstimateInputTokens(req), pr.resolver.RequiredContextWindow(req.Model))
}

// routeFor turns a matched rule into a concrete Route, resolving a Target
// alias when the rule names one and otherwise using the literal
// provider/model.
func (pr *PolicyRouter) routeFor(rule PolicyRule, req *types.NormalizedRequest, signals types.Signals) (types.Route, error) {
	if rule.Target != "" {
		return pr.routeViaAlias(rule, req, signals)
	}

	cfg, ok := pr.providerConfig[rule.Provider]
	if !ok {
		return types.Route{}, fmt.Errorf("rule matched but provider %q is not configured", rule.Provider)
	}

	// An embeddings request defaults to the provider's first embedding
	// model; everything else to its first chat model (#127).
	models := cfg.ModelsFor(signals.RequestKind)
	model := rule.Model
	if model == "" {
		model = req.Model
		// Unlike rule.Model (the operator's own config, trusted as-is), this
		// came from the client and was neither a literal-model match nor an
		// alias/pin — an opaque routing signal, not necessarily a model this
		// provider declares. Forwarding it verbatim would send an undeclared
		// model upstream, so drop it and fall through to the provider default
		// below, same as an empty model.
		if model != "" && len(models) > 0 && !containsModel(models, model) {
			model = ""
		}
	}
	if model == "" && len(models) > 0 {
		model = models[0]
	}

	return types.Route{
		Provider:  rule.Provider,
		Model:     model,
		Config:    cfg,
		Rationale: fmt.Sprintf("policy router %q: %s -> provider %q", pr.name, rule.When, rule.Provider),
		Source:    "rule",
	}, nil
}

// routeViaAlias resolves a rule's Target alias into provider+model, carrying
// the alias's unselected group members as this route's fallback chain.
func (pr *PolicyRouter) routeViaAlias(rule PolicyRule, req *types.NormalizedRequest, signals types.Signals) (types.Route, error) {
	if pr.resolver == nil {
		return types.Route{}, fmt.Errorf("target %q names an alias, but no aliases are configured", rule.Target)
	}

	chain, ok, err := pr.resolver.Resolve(rule.Target, req.Stream)
	if err != nil {
		return types.Route{}, err
	}
	if !ok {
		return types.Route{}, fmt.Errorf("target %q is not a configured alias", rule.Target)
	}

	provider, model := chain[0].Provider, chain[0].Model
	cfg, ok := pr.providerConfig[provider]
	if !ok {
		return types.Route{}, fmt.Errorf("alias %q resolved to provider %q, which is not configured", rule.Target, provider)
	}
	if model == "" {
		if models := cfg.ModelsFor(signals.RequestKind); len(models) > 0 {
			model = models[0]
		}
	}

	return types.Route{
		Provider:  provider,
		Model:     model,
		Config:    cfg,
		Rationale: fmt.Sprintf("policy router %q: %s -> alias %q -> %s/%s", pr.name, rule.When, rule.Target, provider, model) + chain[0].QuotaNote,
		Source:    "rule",
		Fallbacks: chain[1:],
	}, nil
}

// signalsDescription renders the signal axes routing matches on, for log
// lines and error messages.
func signalsDescription(sig types.Signals) string {
	return fmt.Sprintf("domain=%q difficulty=%q capabilities=%v workload=%q effort=%q", sig.Domain, sig.Difficulty, sig.RequiredCapabilities, sig.Workload, sig.ClientEffort)
}
