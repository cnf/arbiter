package router

import (
	"fmt"
	"math/rand"
	"slices"

	"github.com/cnf/arbiter/pkg/types"
)

// maxAliasDepth bounds alias→alias resolution. Aliases may name other
// aliases (REQUIREMENTS §1: "resolvable recursively/by reference from
// anywhere a provider/model target is expected today"), but a cycle must
// never hang a request — config-load validation rejects cycles outright, and
// this is the runtime backstop if one somehow slips through.
const maxAliasDepth = 4

// Alias is a client-facing virtual model. Three shapes, distinguished by
// which fields are set:
//
//   - Force alias: Force is non-empty. It overrides the named axes before
//     rule matching and picks no model of its own — the rules then decide
//     where the request lands.
//   - Pinned alias: Type == "pinned". Names one concrete provider/model.
//   - Group alias: Type == "group". Names an ordered set of candidate
//     members to route within; the first is the primary and the rest are its
//     ordered fallback chain.
//
// RequestKind is the metadata a FORCE alias attaches to traffic: set on a
// force alias, it stamps what a request naming the alias IS onto its stored
// row (see the config field's comment and pipeline.stampAliasKind). It is
// deliberately NOT available on the destination shapes (pinned/group) — those
// aliases say where a request goes, and mixing identity onto them is a
// config-level error (see config.validateAliases) — though the router itself
// will still report it if handed one.
type Alias struct {
	Name string
	// Force overrides axes before rule matching. Values are lists because
	// some axes are list-valued (capabilities) — a scalar-valued axis just
	// gets a one-element list. Keys are canonical axis names (see
	// types.KnownAxes); the config layer maps deprecated spellings onto them.
	Force map[string][]string

	// RequestKind is what a request naming this alias IS ("subagent").
	// Deliberately NOT a force-map key: RequestKind is not a routing axis
	// (no confidence, not in types.KnownAxes) and the force map's contract
	// is axis names only. It is stamped for the record, never for routing —
	// a rule can of course still route ON it via `when: {request_kind: ...}`
	// on the classify+rules path.
	RequestKind string

	Type     string // "pinned" | "group"; empty when Force is set
	Provider string // type == "pinned"
	Model    string // type == "pinned"

	Members []AliasMember // type == "group"
	Select  string        // "random" (P1); "cheapest_input"/"fastest" in P2

	// ContextWindow is the input window a force alias promises (#91); 0 none.
	ContextWindow int
	// ContextWindowFit: the window is advertised but not required of every
	// model (#98) — routing only checks that the request fits.
	ContextWindowFit bool

	// Internal: only the config (rules, classifiers, other aliases) may name
	// this alias. To a client it does not exist; see HasPublic.
	Internal bool

	// NoPin: traffic through this alias is never pinned (#132); see
	// AliasResolver.NoPin.
	NoPin bool
}

// AliasMember is one candidate within a group alias. Provider may itself be
// another alias name: one naming a pinned alias is replaced by its target when
// the resolver is built (see expandMembers), a nested group is resolved
// recursively per request.
type AliasMember struct {
	Provider string
	Model    string
	// Via is the pinned alias this member was written as, "" when it named
	// its provider directly. For display only.
	Via string
}

// AliasResolver resolves alias names against the configured alias set and
// provider table. It is the single place that turns a virtual model name
// into a concrete provider/model.
type AliasResolver struct {
	aliases   map[string]Alias
	providers map[string]types.ProviderConfig
	// pick chooses a member from a group, applying the group's `select:`
	// strategy against the catalog. Injected so tests can substitute a fake
	// and so the strategy set can grow without touching resolution.
	pick picker
	// catalog answers cost/latency lookups for the cost- and latency-aware
	// strategies. nil means none configured; those strategies then degrade
	// to first-listed.
	catalog CostLatencyLookup
}

// NewAliasResolver builds a resolver. A nil pick defaults to the built-in
// strategy dispatch (random, cheapest_input, cheapest_output, fastest).
// catalog may be nil when no cost/latency strategies are configured.
func NewAliasResolver(aliases map[string]Alias, providers map[string]types.ProviderConfig, pick picker, catalog CostLatencyLookup) *AliasResolver {
	if pick == nil {
		pick = selectMember
	}
	return &AliasResolver{aliases: expandMembers(aliases, providers), providers: providers, pick: pick, catalog: catalog}
}

// expandMembers returns aliases with every group member that names a pinned
// alias replaced by that alias's provider and model, so prices and fallbacks
// treat it like a member written out. A model on the member itself still wins.
// Left as written: a nested group, whose target is only known per request, and
// a target with no model or an unconfigured provider. The input is not changed.
func expandMembers(aliases map[string]Alias, providers map[string]types.ProviderConfig) map[string]Alias {
	out := make(map[string]Alias, len(aliases))
	for name, a := range aliases {
		members := slices.Clone(a.Members)
		for i, m := range members {
			inner, ok := aliases[m.Provider]
			if !ok || inner.Type != "pinned" {
				continue
			}
			model := m.Model
			if model == "" {
				model = inner.Model
			}
			if _, ok := providers[inner.Provider]; !ok || model == "" {
				continue
			}
			members[i] = AliasMember{Provider: inner.Provider, Model: model, Via: m.Provider}
		}
		a.Members = members
		out[name] = a
	}
	return out
}

// Has reports whether name is a configured alias.
func (r *AliasResolver) Has(name string) bool {
	_, ok := r.aliases[name]
	return ok
}

// HasPublic reports whether name is an alias a client may name. An internal
// alias reports false, the same as an unknown name, so callers handling a
// client's model cannot answer the two differently.
func (r *AliasResolver) HasPublic(name string) bool {
	a, ok := r.aliases[name]
	return ok && !a.Internal
}

// Force returns the axis overrides for a force-style alias, and whether name
// is one. A force alias always reports ok=true (its Force map may be empty,
// meaning "force nothing" — the full-auto alias); a pinned/group alias or an
// unknown name reports ok=false.
func (r *AliasResolver) Force(name string) (map[string][]string, bool) {
	a, ok := r.aliases[name]
	if !ok || a.Force == nil {
		return nil, false
	}
	return a.Force, true
}

// RequiredContextWindow returns the input window (tokens) every model
// serving the alias must have, 0 when name is not an alias, promises none
// (#91), or only advertises its window (context_window_mode: fit, #98).
func (r *AliasResolver) RequiredContextWindow(name string) int {
	if r == nil {
		return 0
	}
	a := r.aliases[name]
	if a.ContextWindowFit {
		return 0
	}
	return a.ContextWindow
}

// RequestKind returns what an alias declares a request naming it to be, for
// the record — "subagent", say — and whether name is a configured alias at
// all. Empty kind means the alias says nothing about the request's kind. Any
// alias shape may declare it; see pipeline.stampAliasKind for where it is
// applied.
func (r *AliasResolver) RequestKind(name string) (string, bool) {
	a, ok := r.aliases[name]
	if !ok {
		return "", false
	}
	return a.RequestKind, true
}

// NoPin reports whether name is an alias declaring no_pin (#132): a request
// it routes is never pinned and sends no upstream session id. Only the named
// alias counts; an alias its members name is not followed. Safe on a nil
// resolver.
func (r *AliasResolver) NoPin(name string) bool {
	if r == nil {
		return false
	}
	return r.aliases[name].NoPin
}

// Resolve expands an alias name into a concrete provider/model. ok is false
// when name isn't a configured alias — the caller then treats it as a
// literal provider/model reference or errors. Alias→alias references are
// followed up to maxAliasDepth; exceeding it is an error, since it means a
// cycle that config validation should have caught.
//
// stream says whether the call is streamed: a `fastest` group ranks streamed
// calls on time to first token, and the others, which have none, on the time
// to their whole reply (#146). A classifier's own call is never streamed.
func (r *AliasResolver) Resolve(name string, stream bool) (provider, model string, ok bool, err error) {
	return r.resolve(name, 0, forCall(r.catalog, kindOf(stream)))
}

func (r *AliasResolver) resolve(name string, depth int, lookup CostLatencyLookup) (string, string, bool, error) {
	a, ok := r.aliases[name]
	if !ok {
		return "", "", false, nil
	}
	if depth > maxAliasDepth {
		return "", "", true, fmt.Errorf("alias %q: resolution exceeded %d levels (cycle?)", name, maxAliasDepth)
	}

	switch {
	case a.Force != nil:
		// A force alias names no model — it only shapes the axes that rule
		// matching then runs on. Reaching here means something targeted it as
		// a concrete model, which is a config error rather than something to
		// guess at (a client naming it simply proceeds to classify+rules).
		return "", "", true, fmt.Errorf("alias %q is a force-alias and selects no provider/model; rules must target a pinned or group alias", name)

	case a.Type == "pinned":
		if _, ok := r.providers[a.Provider]; !ok {
			return "", "", true, fmt.Errorf("alias %q: provider %q is not configured", name, a.Provider)
		}
		return a.Provider, a.Model, true, nil

	case a.Type == "group":
		if len(a.Members) == 0 {
			return "", "", true, fmt.Errorf("alias %q: group has no members", name)
		}
		pickLookup := lookup
		if a.Select == "fastest" {
			pickLookup = memberLatency{r: r, lookup: lookup, depth: depth}
		}
		member := r.pick(a.Members, a.Select, pickLookup)
		// A member's Provider may itself be an alias name.
		innerProvider, innerModel, isAlias, err := r.resolve(member.Provider, depth+1, lookup)
		if err != nil {
			return "", "", true, err
		}
		if !isAlias {
			if _, ok := r.providers[member.Provider]; !ok {
				return "", "", true, fmt.Errorf("alias %q: member provider %q is not configured", name, member.Provider)
			}
			return member.Provider, member.Model, true, nil
		}
		// Member pointed at another alias: prefer the alias's model, but a
		// member that names its own model overrides it.
		model := innerModel
		if member.Model != "" {
			model = member.Model
		}
		return innerProvider, model, true, nil

	default:
		return "", "", true, fmt.Errorf("alias %q: unknown type %q (want \"pinned\", \"group\", or a force block)", name, a.Type)
	}
}

// GroupFallbacks returns the non-selected members of a group alias as
// candidate routes, in declared order, so the selected member's siblings
// form its fallback chain. A non-group or unknown name yields nothing — the
// caller falls back to the global provider list.
func (r *AliasResolver) GroupFallbacks(name string, selected AliasMember) []types.Route {
	a, ok := r.aliases[name]
	if !ok || a.Type != "group" {
		return nil
	}
	routes := make([]types.Route, 0, len(a.Members))
	for _, m := range a.Members {
		if m.Provider == selected.Provider && m.Model == selected.Model {
			continue
		}
		cfg, ok := r.providers[m.Provider]
		if !ok {
			continue // nested group or unconfigured; resolved elsewhere
		}
		// Tried only after the selected member failed, so it is a fallback.
		// Without a rationale, a row served here recorded an empty reason.
		routes = append(routes, types.Route{Provider: m.Provider, Model: m.Model, Config: cfg,
			Rationale: fmt.Sprintf("group alias %q member, after the selected member failed", name),
			Source:    "fallback"})
	}
	return routes
}

func randomPick(members []AliasMember) AliasMember {
	return members[rand.Intn(len(members))]
}
