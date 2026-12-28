package router

import (
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"strings"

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
// recursively per request (see chain).
type AliasMember struct {
	Provider string
	Model    string
	// Via is the pinned alias this member was written as, "" when it named
	// its provider directly. For display only.
	Via string
	// Guard leaves the member out while its provider's quota is nearly used
	// up; nil for none. A pointer, because members are compared with ==.
	Guard *QuotaGuard
}

// QuotaGuard is a group member's `quota_used_below` (#157): window name to the
// used fraction at which the member is left out of the group, both as the pick
// and as a fallback. As with the rule condition, only a reading at or over the
// threshold counts; an unknown window never leaves a member out.
type QuotaGuard struct {
	UsedBelow map[string]float64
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
	// quota answers the members' quota guards; nil means nothing is known, so
	// no guard applies.
	quota QuotaLookup
}

// quotaCheck is the quota side of resolving one alias: what the member guards
// are checked against, and which members they left out.
type quotaCheck struct {
	quota QuotaLookup
	// skipped names each member left out at any depth, with the window that
	// did it. ignored says every member of the outermost group was over, so
	// they were let back in.
	skipped []string
	ignored bool
	// left is why members of the outermost group are left out, by index.
	left map[int]string
}

// note is what a route's rationale says about the check; see Route.QuotaNote.
func (q *quotaCheck) note() string {
	switch {
	case len(q.skipped) == 0:
		return ""
	case q.ignored:
		return " (every member over its quota limit, limits ignored: " + strings.Join(q.skipped, ", ") + ")"
	}
	return " (skipped, over quota limit: " + strings.Join(q.skipped, ", ") + ")"
}

// overQuotaError is why a member over its quota guard is left out.
type overQuotaError struct{ detail string }

func (e *overQuotaError) Error() string { return "over quota limit: " + e.detail }

// SetQuota gives the resolver the readings its members' quota guards are
// checked against. Call it before the resolver is used.
func (r *AliasResolver) SetQuota(quota QuotaLookup) { r.quota = quota }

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
			members[i] = AliasMember{Provider: inner.Provider, Model: model, Via: m.Provider, Guard: m.Guard}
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

// Resolve expands an alias name into the routes to try, in order: the picked
// provider/model first, then its fallbacks. A pinned alias has no fallbacks; a
// group's are its other members, with a nested group's members in its place
// (see chain). ok is false when name isn't a configured alias — the caller
// then treats it as a literal provider/model reference or errors. With ok true
// and no error there is always at least one route.
//
// The whole chain comes from one call because each nested group is picked from
// once per request: asking again could give another answer (#159).
//
// stream says whether the call is streamed: a `fastest` group ranks streamed
// calls on time to first token, and the others, which have none, on the time
// to their whole reply (#146). A classifier's own call is never streamed.
func (r *AliasResolver) Resolve(name string, stream bool) (routes []types.Route, ok bool, err error) {
	check := &quotaCheck{quota: r.quota}
	chain, ok, err := r.chain(name, 0, forCall(r.catalog, kindOf(stream)), check)
	if err != nil || !ok {
		return nil, ok, err
	}
	note := check.note()
	for i, m := range chain {
		route := types.Route{Provider: m.Provider, Model: m.Model, Config: r.providers[m.Provider], QuotaNote: note}
		if i > 0 {
			// Tried only after the selected member failed, so it is a fallback.
			// Without a rationale, a row served here recorded an empty reason.
			route.Rationale = fmt.Sprintf("group alias %q member, after the selected member failed", name) + note
			route.Source = "fallback"
		}
		routes = append(routes, route)
	}
	return routes, true, nil
}

// chain lists the concrete provider/models alias name stands for, the pick
// first and each only once. Alias→alias references are followed up to
// maxAliasDepth; exceeding it is an error, since it means a cycle that config
// validation should have caught.
//
// For a group that is the picked member, then the others in declared order. A
// member naming another group stands for that group's own chain, so its pick
// comes first and the rest of it follows before the next member.
//
// check holds the quota readings for member guards and collects what they skip.
func (r *AliasResolver) chain(name string, depth int, lookup CostLatencyLookup, check *quotaCheck) ([]AliasMember, bool, error) {
	a, ok := r.aliases[name]
	if !ok {
		return nil, false, nil
	}
	if depth > maxAliasDepth {
		return nil, true, fmt.Errorf("alias %q: resolution exceeded %d levels (cycle?)", name, maxAliasDepth)
	}

	switch {
	case a.Force != nil:
		// A force alias names no model — it only shapes the axes that rule
		// matching then runs on. Reaching here means something targeted it as
		// a concrete model, which is a config error rather than something to
		// guess at (a client naming it simply proceeds to classify+rules).
		return nil, true, fmt.Errorf("alias %q is a force-alias and selects no provider/model; rules must target a pinned or group alias", name)

	case a.Type == "pinned":
		if _, ok := r.providers[a.Provider]; !ok {
			return nil, true, fmt.Errorf("alias %q: provider %q is not configured", name, a.Provider)
		}
		return []AliasMember{{Provider: a.Provider, Model: a.Model}}, true, nil

	case a.Type == "group":
		members, err := r.resolveMembers(name, a, depth, lookup, check)
		if err != nil {
			return nil, true, err
		}
		picked := r.pickFrom(members, a.Select, lookup)
		out := slices.Clone(members[picked].chain)
		for i, m := range members {
			if i == picked {
				continue
			}
			for _, c := range m.chain {
				if !slices.Contains(out, c) {
					out = append(out, c)
				}
			}
		}
		return out, true, nil

	default:
		return nil, true, fmt.Errorf("alias %q: unknown type %q (want \"pinned\", \"group\", or a force block)", name, a.Type)
	}
}

// resolvedMember is one group member and what it stands for.
type resolvedMember struct {
	index   int           // in the group's Members
	written AliasMember   // as the group lists it
	chain   []AliasMember // concrete provider/models, never empty; [0] is its pick
}

// resolveMembers resolves each member of group a once. A member that cannot be
// resolved is left out, so it does not fail a request its siblings can serve;
// the first such error is returned when no member is left.
//
// A member over its quota guard is left out the same way. When that leaves the
// outermost group empty, it is resolved again with every guard ignored: a full
// window is no reason to refuse the request. A nested group does not do so, so
// that the outer group moves on to its other members first (#157).
func (r *AliasResolver) resolveMembers(name string, a Alias, depth int, lookup CostLatencyLookup, check *quotaCheck) ([]resolvedMember, error) {
	if len(a.Members) == 0 {
		return nil, fmt.Errorf("alias %q: group has no members", name)
	}
	var out []resolvedMember
	var firstErr error
	for i, m := range a.Members {
		chain, err := r.memberChain(name, m, depth, lookup, check)
		if err != nil {
			var over *overQuotaError
			if depth == 0 && errors.As(err, &over) {
				if check.left == nil {
					check.left = map[int]string{}
				}
				check.left[i] = over.detail
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		out = append(out, resolvedMember{index: i, written: m, chain: chain})
	}
	if len(out) == 0 {
		if depth == 0 && len(check.skipped) > 0 && !check.ignored {
			check.quota, check.left, check.ignored = nil, nil, true
			return r.resolveMembers(name, a, depth, lookup, check)
		}
		return nil, firstErr
	}
	return out, nil
}

// memberChain is what one member of group stands for. A model on a member
// naming another alias replaces the inner models, and providers that do not
// list that model are left out: their refusal would end the whole request.
// A member over its quota guard is an overQuotaError.
func (r *AliasResolver) memberChain(group string, m AliasMember, depth int, lookup CostLatencyLookup, check *quotaCheck) ([]AliasMember, error) {
	// Load refuses a guard on a nested group, so m.Provider is a provider.
	if m.Guard != nil {
		if window, over := overQuota(check.quota, m.Provider, m.Guard.UsedBelow); over {
			detail := fmt.Sprintf("%s/%s %s", m.Provider, m.Model, window)
			if !slices.Contains(check.skipped, detail) {
				check.skipped = append(check.skipped, detail)
			}
			return nil, &overQuotaError{detail}
		}
	}
	inner, isAlias, err := r.chain(m.Provider, depth+1, lookup, check)
	if err != nil {
		return nil, err
	}
	if !isAlias {
		if _, ok := r.providers[m.Provider]; !ok {
			return nil, fmt.Errorf("alias %q: member provider %q is not configured", group, m.Provider)
		}
		return []AliasMember{{Provider: m.Provider, Model: m.Model}}, nil
	}
	if m.Model == "" {
		return inner, nil
	}
	var out []AliasMember
	for _, c := range inner {
		c.Model = m.Model
		if mayServe(r.providers[c.Provider], m.Model) && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("alias %q: no provider of member %q lists model %q", group, m.Provider, m.Model)
	}
	return out, nil
}

// mayServe reports whether pc lists model, or lists no models at all, which
// config load accepts as "any".
func mayServe(pc types.ProviderConfig, model string) bool {
	all := slices.Concat(pc.Models, pc.Embeddings, pc.Rerank, pc.Decisions)
	return len(all) == 0 || types.ModelDeclaredIn(all, model)
}

// pickFrom applies the group's strategy and returns the picked position in
// members. The strategies that rank on data see each member as its pick:
// prices and measurements are kept under concrete provider/model pairs, so an
// alias name would never have a price (always ranked last by `cheapest_*`) or
// count as measured (always tried first by `fastest`).
func (r *AliasResolver) pickFrom(members []resolvedMember, selectName string, lookup CostLatencyLookup) int {
	candidates := make([]AliasMember, len(members))
	for i, m := range members {
		candidates[i] = m.written
		switch selectName {
		case "cheapest_input", "cheapest_output", "fastest":
			candidates[i] = m.chain[0]
		}
	}
	return indexOf(candidates, r.pick(candidates, selectName, lookup))
}

func randomPick(members []AliasMember) AliasMember {
	return members[rand.Intn(len(members))]
}
