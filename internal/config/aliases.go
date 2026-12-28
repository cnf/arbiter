package config

import (
	"fmt"
	"slices"
	"strings"

	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// aliasLatest is the alias type that follows the first of a provider's models
// matching a pattern. It exists only in the file: see resolveLatestAliases.
const aliasLatest = "latest"

// resolveLatestAliases turns every `type: latest` alias into a pinned alias on
// the first entry of its provider's models: that fits match:, so everything
// after load handles it as the pinned alias it is. Match stays set.
//
// List order decides, not a version or release date: names have no common
// version format, and the catalog may not know a model on the day it is added.
// Only models: is searched. An embedding model must not change under stored
// vectors, so the one-shot lists stay pinned by name.
func (c *Config) resolveLatestAliases() error {
	for _, name := range sortedMapKeys(c.Aliases) {
		a := c.Aliases[name]
		if a.Type != aliasLatest {
			if a.Match != "" {
				return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: match needs type \"latest\"", name), nil)
			}
			continue
		}
		if a.Match == "" {
			return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: type \"latest\" needs match, the model names to follow (for example \"claude-opus-*\")", name), nil)
		}
		if a.Model != "" {
			return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: type \"latest\" picks its model through match and must not also set model", name), nil)
		}
		pc, ok := c.Providers[a.Provider]
		if !ok {
			return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: type \"latest\" needs a configured provider, got %q", name, a.Provider), nil)
		}
		i := slices.IndexFunc(pc.Models, func(m string) bool { return types.MatchStar(a.Match, m) })
		if i < 0 {
			return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: match %q fits none of provider %q's models", name, a.Match, a.Provider), nil)
		}
		a.Type, a.Model = "pinned", pc.Models[i]
		c.Aliases[name] = a
	}
	return nil
}

// resolvePinnedAliases points every pinned alias that names another pinned
// alias at that alias's own provider and model, so everything after load sees a
// configured provider (#161). The outermost model set along the way wins. It
// runs after resolveLatestAliases, so a latest alias can be named too.
//
// A chain that ends nowhere usable (a group, a force alias, a cycle, an unknown
// provider or model) stays as written: validateAliases then reports the alias
// that is wrong instead of one that reaches it.
func (c *Config) resolvePinnedAliases() {
	for _, name := range sortedMapKeys(c.Aliases) {
		a := c.Aliases[name]
		if a.Type != "pinned" {
			continue
		}
		modelFrom := name          // the alias that set a.Model
		for range len(c.Aliases) { // bounds a cycle
			inner, ok := c.Aliases[a.Provider]
			if !ok || inner.Type != "pinned" {
				break
			}
			if a.Model == "" {
				a.Model, modelFrom = inner.Model, a.Provider
			}
			a.Provider = inner.Provider
		}
		if _, ok := c.Providers[a.Provider]; !ok {
			continue
		}
		if modelFrom != name && c.validateAliasMember(modelFrom, AliasMemberConfig{Provider: a.Provider, Model: a.Model}) != nil {
			continue
		}
		c.Aliases[name] = a
	}
}

// validateAliases checks the aliases block: names unique and disjoint from
// provider names (an unqualified lookup must be unambiguous), pinned/group
// members reference a configured provider and one of its declared models
// (unless the member instead names another alias, resolved recursively),
// force keys are known axis names, and the alias graph has no cycles.
// request_kind is validated as non-empty only: kinds are an open vocabulary
// (see types.Signals.RequestKind — freeform string by design), and "title"
// vs "subagent" is deployment policy, not schema.
//
// The three shapes are EXCLUSIVE — an alias is either a destination (pinned/
// group) or a metadata declaration (force + optional request_kind), never
// both. A request_kind on a destination alias is rejected: the alias's job
// is to say WHERE the request goes, and stamping what the request IS is the
// force alias's job. (Technically stamping on the pinned/group path would
// work — the plumbing is shared — but it mixes the two concerns in one
// block, and the operator's config should not do in two lines what the shape
// split exists to keep apart.)
// Context window modes for a force alias (#98). See AliasConfig.ContextWindowMode.
const (
	ContextWindowStrict = "strict"
	ContextWindowFit    = "fit"
)

func (c *Config) validateAliases() error {
	if len(c.Aliases) == 0 {
		return nil
	}

	// Since a declared model name takes routing precedence over an alias, an
	// alias sharing a model's name would be silently unreachable — reject it.
	// Embedding models count too (#127): /v1/embeddings resolves them by name.
	declaredModels := make(map[string]string)
	for provider, pc := range c.Providers {
		for _, m := range pc.Models {
			declaredModels[m] = provider
		}
		for _, m := range pc.Embeddings {
			declaredModels[m] = provider
		}
		for _, m := range pc.Decisions {
			declaredModels[m] = provider
		}
		for _, m := range pc.Rerank {
			declaredModels[m] = provider
		}
	}

	for name, a := range c.Aliases {
		if name == "" {
			return arbitererrors.NewConfigError("alias: entry missing name", nil)
		}
		if _, ok := c.Providers[name]; ok {
			return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: name collides with a configured provider", name), nil)
		}
		if provider, ok := declaredModels[name]; ok {
			return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: name collides with a model declared by provider %q (an explicit model name takes precedence, so this alias would be unreachable)", name, provider), nil)
		}
		if strings.TrimSpace(a.RequestKind) == "" && a.RequestKind != "" {
			return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: request_kind must not be empty or whitespace — omit the field if the alias says nothing about the request's kind", name), nil)
		}

		if a.ContextWindow < 0 {
			return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: context_window must be a positive token count", name), nil)
		}
		if a.ContextWindow > 0 && a.Force == nil {
			return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: context_window belongs on a force alias; a pinned/group alias's window is its models' own", name), nil)
		}
		switch a.ContextWindowMode {
		case "", ContextWindowStrict, ContextWindowFit:
		default:
			return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: unknown context_window_mode %q (want %q or %q)", name, a.ContextWindowMode, ContextWindowStrict, ContextWindowFit), nil)
		}
		if a.ContextWindowMode != "" && a.ContextWindow == 0 {
			return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: context_window_mode needs a context_window", name), nil)
		}
		if a.ContextWindow > 0 && len(c.ModelCatalog) == 0 {
			return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: context_window needs a model_catalog stating max_input_tokens; without one no model can be shown to satisfy it", name), nil)
		}

		switch {
		case a.Force != nil:
			// A declared force block, even an empty one (`force: {}`) — the
			// latter is the "full auto" alias: force nothing, let every axis
			// classify and the rules decide.
			if a.Type != "" {
				return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: force alias must not also set type", name), nil)
			}
			// Only a client can name a force alias (rules and classifiers
			// need a destination), so an internal one would be unreachable.
			if a.Internal {
				return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: internal belongs on a pinned or group alias; only clients can name a force alias, so an internal one could never be used", name), nil)
			}
			for axis := range a.Force {
				if from, renamed := RenamedAxisSpelling(axis); renamed {
					return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: force names %q, which was renamed to %q; update the config", name, axis, from), nil)
				}
				if !knownAxisSet[axis] {
					return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: force names unknown axis %q", name, axis), nil)
				}
			}

		case a.Type == "pinned":
			if a.RequestKind != "" {
				return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: request_kind is a metadata declaration and belongs on a force alias (see docs/routing.md §\"Declaring what an alias's traffic IS\"); a pinned alias only says where the request goes, so it must not also say what the request is", name), nil)
			}
			if c.Aliases[a.Provider].Type == "group" {
				return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: a pinned alias cannot name the group alias %q, because pinned means one fixed model; use type \"group\" with it as a member", name, a.Provider), nil)
			}
			if err := c.validateAliasMember(name, AliasMemberConfig{Provider: a.Provider, Model: a.Model}); err != nil {
				return err
			}

		case a.Type == "group":
			if a.RequestKind != "" {
				return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: request_kind is a metadata declaration and belongs on a force alias (see docs/routing.md §\"Declaring what an alias's traffic IS\"); a group alias only says where the request goes, so it must not also say what the request is", name), nil)
			}
			if len(a.Members) == 0 {
				return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: group has no members", name), nil)
			}
			if !validSelect(a.Select) {
				return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: unknown select %q (want one of %s)", name, a.Select, strings.Join(selectStrategies, ", ")), nil)
			}
			for _, m := range a.Members {
				if err := c.validateAliasMember(name, m); err != nil {
					return err
				}
				if err := c.validateMemberQuota(name, m); err != nil {
					return err
				}
			}
			if err := c.validateEmbeddingGroup(name, a.Members); err != nil {
				return err
			}

		default:
			return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: must set force, or type \"pinned\"/\"latest\"/\"group\"", name), nil)
		}
	}

	if err := c.detectAliasCycles(); err != nil {
		return err
	}
	return c.validateNestedGroups()
}

// validateNestedGroups refuses what the resolver could not follow (#163):
// groups nested deeper than types.MaxNestedGroups, and a member giving a nested
// group a model none of its providers can serve. It needs an alias graph without
// cycles, whose members have passed validateAliasMember.
func (c *Config) validateNestedGroups() error {
	names := sortedMapKeys(c.Aliases)
	for _, name := range names {
		// Exactly one too many: a group further out is too deep because of it.
		if path := c.deepestNesting(name); len(path) == types.MaxNestedGroups+1 {
			return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: groups are nested %d deep (%s); at most %d are followed", name, len(path), strings.Join(path, " > "), types.MaxNestedGroups), nil)
		}
	}
	for _, name := range names {
		for _, m := range c.Aliases[name].Members {
			if m.Model == "" || c.Aliases[m.Provider].Type != "group" {
				continue
			}
			providers := c.groupProviders(m.Provider)
			if len(providers) == 0 {
				continue // a member further in is wrong, and is reported itself
			}
			if !slices.ContainsFunc(providers, func(p string) bool { return c.Providers[p].mayServe(m.Model) }) {
				return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: member model %q is not declared by any provider in group %q (%s)", name, m.Model, m.Provider, strings.Join(providers, ", ")), nil)
			}
		}
	}
	return nil
}

// deepestNesting returns the longest chain of groups naming groups that starts
// at name, name included; nil when name is not a group.
func (c *Config) deepestNesting(name string) []string {
	a := c.Aliases[name]
	if a.Type != "group" {
		return nil
	}
	var inner []string
	for _, m := range a.Members {
		if path := c.deepestNesting(m.Provider); len(path) > len(inner) {
			inner = path
		}
	}
	return append([]string{name}, inner...)
}

// groupProviders lists the providers group can land on, each once, leaving out
// those that cannot serve a model set on the way, as the resolver does
// (router.memberChain). Unlike leafMembers it keeps a provider listing no models.
func (c *Config) groupProviders(group string) []string {
	var out []string
	for _, m := range c.Aliases[group].Members {
		providers := []string{m.Provider}
		switch inner := c.Aliases[m.Provider]; inner.Type {
		case "pinned":
			providers = []string{inner.Provider}
		case "group":
			providers = c.groupProviders(m.Provider)
			if m.Model != "" {
				providers = slices.DeleteFunc(providers, func(p string) bool { return !c.Providers[p].mayServe(m.Model) })
			}
		}
		for _, p := range providers {
			if !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	return out
}

// selectStrategies are the values a group alias's `select:` accepts. The
// cost/latency ones require catalog entries to be useful; without them they
// degrade to first-listed (see router.selectMember). "ordered" is the one
// strategy that needs no catalog at all: it takes the members exactly as
// written, so the declared list *is* the preference order and the remaining
// members become the degradation path.
var selectStrategies = []string{"random", "cheapest_input", "cheapest_output", "fastest", "ordered"}

// validSelect reports whether s is a known strategy. Empty means the default
// (random).
func validSelect(s string) bool {
	if s == "" {
		return true
	}
	for _, v := range selectStrategies {
		if s == v {
			return true
		}
	}
	return false
}

// validateModelCatalog checks catalog rows: the provider must be configured,
// and the model must be one of that provider's declared Models. Both are
// errors — a row that can never match is a config bug, and the lookup's
// unknown-row tolerance is for genuinely absent entries, not typos. By the
// time this runs, mergeModelCatalogFile has already dropped any
// model_catalog_file row that fails this same check (a generated catalog is
// expected to be a superset), so in practice this only ever rejects the
// hand-written inline model_catalog: block — which is exactly where a typo is
// worth catching.
func (c *Config) validateModelCatalog() error {
	seen := make(map[string]int, len(c.ModelCatalog))
	for i, e := range c.ModelCatalog {
		if e.Provider == "" || e.Model == "" {
			return arbitererrors.NewConfigError(fmt.Sprintf("model_catalog[%d]: provider and model are required", i), nil)
		}
		p, ok := c.Providers[e.Provider]
		if !ok {
			return arbitererrors.NewConfigError(fmt.Sprintf("model_catalog[%d]: provider %q is not configured", i, e.Provider), nil)
		}
		if !p.declaresAny(e.Model) {
			return arbitererrors.NewConfigError(fmt.Sprintf("model_catalog[%d]: model %q is not declared by provider %q", i, e.Model, e.Provider), nil)
		}
		if err := checkCatalogMode(i, e, p); err != nil {
			return err
		}
		key := e.Provider + "\x00" + e.Model
		if prev, dup := seen[key]; dup {
			return arbitererrors.NewConfigError(fmt.Sprintf("model_catalog[%d]: duplicate row for %s/%s (already at index %d)", i, e.Provider, e.Model, prev), nil)
		}
		seen[key] = i
	}
	return nil
}

// checkCatalogMode rejects a catalog row whose mode names a one-shot list
// ("embedding", "rerank") for a model the provider lists under models but
// not under that list (#127): the model was filed in the wrong list, and
// chat requests would be sent to it. Only that direction is checked: a model
// serving both (common on ollama) is listed in both and passes, and a "chat"
// row for a model listed only under embeddings is the operator using a chat
// model as an embedder, which is allowed.
// It applies to file rows too: a generated catalog is where the mode comes
// from, and catching a misfiled model is its whole use. An inline row
// replaces a file row wholesale, so a wrong upstream mode is fixed by
// restating the row inline.
func checkCatalogMode(i int, e ModelCatalogEntry, p ProviderConfig) error {
	var list []string
	var key string
	switch e.Mode {
	case "", ModeChat:
		return nil
	case ModeEmbedding:
		list, key = p.Embeddings, "embeddings"
	case ModeRerank:
		list, key = p.Rerank, "rerank"
	case ModeDecisions:
		list, key = p.Decisions, "decisions"
	default:
		return arbitererrors.NewConfigError(fmt.Sprintf("model_catalog[%d]: %s/%s: unknown mode %q (want %q, %q, %q or %q)", i, e.Provider, e.Model, e.Mode, ModeChat, ModeEmbedding, ModeRerank, ModeDecisions), nil)
	}
	if modelDeclaredIn(list, e.Model) {
		return nil
	}
	return arbitererrors.NewConfigError(fmt.Sprintf("model_catalog[%d]: %s/%s is a%s %s model per the catalog, but provider %q does not list it under %s (move it, or restate the row inline without mode if it really serves chat)", i, e.Provider, e.Model, article(e.Mode), e.Mode, e.Provider, key), nil)
}

func article(word string) string {
	if strings.ContainsAny(word[:1], "aeiou") {
		return "n"
	}
	return ""
}

// oneShotLists are the provider lists a one-shot endpoint routes to (#127).
func oneShotLists(pc ProviderConfig) map[string][]string {
	return map[string][]string{"embeddings": pc.Embeddings, "rerank": pc.Rerank}
}

// validateEmbeddingGroup keeps a group alias over one-shot models
// (embeddings, rerank) to one model (#127): vectors from two embedding
// models are not comparable, and two rerank models score on different
// scales, so a group that picks between them (random, cheapest) would mix
// them. Members may still be the same model on several providers (same last
// path segment, see types.EmbeddingModelKey). A group mixing one-shot and
// chat members, or embedding and rerank members, is refused too: it would
// send a request to the wrong endpoint depending on which member is picked.
// The members of a nested group count as the outer group's own (#159).
//
// Decision models may not be mixed with any other kind either (#162): their
// calls go to an endpoint of their own. Different decision models may share a
// group, and a model listed for both chat and decisions fits either kind.
func (c *Config) validateEmbeddingGroup(aliasName string, members []AliasMemberConfig) error {
	var kind, modelKey, first string
	chat := false
	var chatOnly, decision string // a member of that kind, for the message
	for _, m := range c.leafMembers(members, []string{aliasName}) {
		pc, ok := c.Providers[m.Provider]
		if ok && m.Model == "" && len(pc.Models) > 0 {
			m.Model = pc.Models[0] // what the router sends it
		}
		if !ok || m.Model == "" {
			continue // unresolvable, or a provider listing no chat models
		}
		if modelDeclaredIn(pc.Models, m.Model) {
			chat = true
			if !pc.declaresDecision(m.Model) {
				chatOnly = m.Provider + "/" + m.Model
			}
			continue
		}
		var mk string
		for list, models := range oneShotLists(pc) {
			if modelDeclaredIn(models, m.Model) {
				mk = list
			}
		}
		if mk == "" && pc.declaresDecision(m.Model) {
			decision = m.Provider + "/" + m.Model
			continue
		}
		if mk == "" {
			chat = true
			chatOnly = m.Provider + "/" + m.Model
			continue
		}
		key := types.EmbeddingModelKey(m.Model)
		switch {
		case kind == "":
			kind, modelKey, first = mk, key, m.Provider+"/"+m.Model
		case mk != kind:
			return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: group mixes %s (%s) and %s (%s/%s) members; use separate aliases", aliasName, kind, first, mk, m.Provider, m.Model), nil)
		case key != modelKey:
			return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: group mixes %s models %s and %s/%s; their results are not comparable, so a group may only hold one %s model (on several providers)", aliasName, kind, first, m.Provider, m.Model, kind), nil)
		}
	}
	if decision != "" && kind != "" {
		return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: group mixes the decision model %s with the %s model %s; use separate aliases", aliasName, decision, kind, first), nil)
	}
	if decision != "" && chatOnly != "" {
		return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: group mixes the decision model %s with the chat model %s; use separate aliases", aliasName, decision, chatOnly), nil)
	}
	if kind != "" && chat {
		return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: group mixes the %s model %s with chat members; use separate aliases", aliasName, kind, first), nil)
	}
	return nil
}

// leafMembers returns members with every one that names a pinned alias replaced
// by its target, which is how the router treats it (router.expandMembers), and
// every one that names a group replaced by that group's own members. A model on
// the naming member overrides the inner ones; an inner provider that does not
// declare that model is left out.
//
// path holds the groups being expanded. This runs before detectAliasCycles, so
// a group already on it is skipped here and the cycle is reported there.
func (c *Config) leafMembers(members []AliasMemberConfig, path []string) []AliasMemberConfig {
	var out []AliasMemberConfig
	for _, m := range members {
		inner, ok := c.Aliases[m.Provider]
		switch {
		case ok && inner.Type == "pinned":
			if m.Model == "" {
				m.Model = inner.Model
			}
			m.Provider = inner.Provider
			out = append(out, m)
		case ok && inner.Type == "group":
			if slices.Contains(path, m.Provider) {
				continue
			}
			for _, leaf := range c.leafMembers(inner.Members, append(slices.Clone(path), m.Provider)) {
				if m.Model != "" {
					if !c.Providers[leaf.Provider].declaresAny(m.Model) {
						continue
					}
					leaf.Model = m.Model
				}
				out = append(out, leaf)
			}
		default:
			out = append(out, m)
		}
	}
	return out
}

// validateAliasMember checks one pinned/group member: its Provider must be
// a configured provider, and Model must be one of that provider's declared
// Models (the Member row may set Model to override the first declared model,
// which is useful when a single provider lists several models and only one
// is the alias's representative). Empty Model is accepted when the provider
// has no declared models.
//
// If the Member names a pinned alias, a Model on it replaces that alias's own,
// so it is checked against the alias's provider (#164). One naming a group is
// checked in validateNestedGroups. A force alias is refused: it selects no model.
func (c *Config) validateAliasMember(aliasName string, m AliasMemberConfig) error {
	if m.Provider == "" {
		return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: member missing provider", aliasName), nil)
	}
	if inner, isAlias := c.Aliases[m.Provider]; isAlias {
		if inner.Force != nil {
			return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: cannot name the force alias %q, which selects no provider or model", aliasName, m.Provider), nil)
		}
		// An unconfigured inner.Provider passes here: the inner alias reports it.
		if inner.Type == "pinned" && m.Model != "" && !c.Providers[inner.Provider].mayServe(m.Model) {
			return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: member model %q is not declared for provider %q, which alias %q sends to", aliasName, m.Model, inner.Provider, m.Provider), nil)
		}
		return nil
	}
	pc, ok := c.Providers[m.Provider]
	if !ok {
		return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: member provider %q is not configured", aliasName, m.Provider), nil)
	}
	if m.Model != "" && !pc.mayServe(m.Model) {
		return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: member model %q is not declared for provider %q", aliasName, m.Model, m.Provider), nil)
	}
	return nil
}

// validateMemberQuota checks a group member's quota_used_below (#157), with the
// same bounds as the rule condition. A member naming a group is refused: which
// provider it lands on is only known per request.
func (c *Config) validateMemberQuota(aliasName string, m AliasMemberConfig) error {
	if len(m.QuotaUsedBelow) == 0 {
		return nil
	}
	if c.Aliases[m.Provider].Type == "group" {
		return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: member %q is a group alias, which has no quota of its own; put quota_used_below on the members of %q instead", aliasName, m.Provider, m.Provider), nil)
	}
	for window, f := range m.QuotaUsedBelow {
		// Written so that NaN fails too.
		if !(f > 0 && f <= 1) {
			return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: member %q: `quota_used_below.%s` = %v is not a used fraction: give a number above 0 and at most 1 (0.9 = 90%% used)", aliasName, m.Provider, window, f), nil)
		}
	}
	return nil
}

// detectAliasCycles runs a DFS over the alias graph (edges: pinned/group
// member -> alias it names) and errors on any cycle, rather than letting one
// slip through to the resolver's types.MaxNestedGroups backstop.
func (c *Config) detectAliasCycles() error {
	const (
		unvisited = 0
		visiting  = 1
		done      = 2
	)
	state := make(map[string]int, len(c.Aliases))

	var visit func(name string) error
	visit = func(name string) error {
		a, ok := c.Aliases[name]
		if !ok {
			return nil // not an alias (a real provider); nothing to follow
		}
		switch state[name] {
		case visiting:
			return arbitererrors.NewConfigError(fmt.Sprintf("alias %q: cycle detected", name), nil)
		case done:
			return nil
		}
		state[name] = visiting

		var members []AliasMemberConfig
		switch a.Type {
		case "pinned":
			members = []AliasMemberConfig{{Provider: a.Provider, Model: a.Model}}
		case "group":
			members = a.Members
		}
		for _, m := range members {
			if err := visit(m.Provider); err != nil {
				return err
			}
		}

		state[name] = done
		return nil
	}

	for name := range c.Aliases {
		if err := visit(name); err != nil {
			return err
		}
	}
	return nil
}
