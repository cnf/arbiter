package ui

import (
	"regexp"
	"strings"

	"github.com/cnf/arbiter/internal/store"
)

// routeView is the inspector's "routing & model" card (#112): what the client
// asked for, why Arbiter sent it where it did, and what served it — laid out
// as one top-to-bottom story instead of a grid of same-weight tiles, so
// "alias requested ≠ model served" always has its reason next to it.
type routeView struct {
	// Requested is the alias the client named; empty when req.Model was
	// used as-is (the template says "literal model" then).
	Requested string
	// Internal marks a call Arbiter made on its own behalf (a classifier):
	// nobody "requested" it, so the card drops that line.
	Internal bool
	// Hops are the routing steps, in order. Usually one; a fallback adds the
	// step that failed before the one that served.
	Hops []routeHop
	// Served is the provider/model Arbiter sent the request to.
	Served string
	// Actual is the upstream-reported model, set only when it names a
	// different model than Served (see sameModel) — the header shows it in
	// place of the served chip, and the card repeats it on the served line.
	Actual string
}

// routeHop is one routing step: a short source badge plus its reason.
type routeHop struct {
	// Kind is the badge and its colour: pin, rule, alias, explicit, router,
	// fallback, internal, or route for a rationale this parser does not know.
	Kind string
	Text string
	// Failed marks the step whose provider failed and was fallen back from.
	Failed bool
}

// sameModel reports whether the upstream-reported model is the model Arbiter
// asked for. It is the same model when it is the requested name, or that name
// with leading provider/route segments dropped: requesting claude/claude-opus-5-5
// and hearing back claude-opus-5-5 is one model. Anything else names something
// the request did not — an upstream alias resolved (~deepseek/deepseek-flash-latest
// answered by deepseek-4-flash), a group or filter picking a member
// (openrouter/free answered by meta/muse-ember-1.1:free), a dated snapshot.
// An empty report says nothing, so it counts as the same.
func sameModel(requested, reported string) bool {
	if reported == "" {
		return true
	}
	parts := strings.Split(requested, "/")
	for i := range parts {
		if strings.Join(parts[i:], "/") == reported {
			return true
		}
	}
	return false
}

// The rationale formats the router and pipeline write. They are free text
// today; matching them here is phase 1 of #112 — phase 2 stores the source as
// a field so the card stops depending on these strings.
var (
	reRuleAlias = regexp.MustCompile(`^policy router "([^"]*)": (.*) -> alias "([^"]*)" -> (.+)$`)
	reRuleProv  = regexp.MustCompile(`^policy router "([^"]*)": (.*) -> provider "([^"]*)"$`)
	reAlias     = regexp.MustCompile(`^client requested alias "([^"]*)" -> (.+)$`)
	reExplicit  = regexp.MustCompile(`^explicit model "([^"]*)" -> provider "([^"]*)"$`)
	reSimple    = regexp.MustCompile(`^simple router "([^"]*)": (.+)$`)
	reFallback  = regexp.MustCompile(`^fallback after provider "([^"]*)" failed \((.*)\)$`)
	// Rows recorded before the policy router skipped unset predicates carry
	// `effort=""` / `capabilities=[]`; they say nothing, so they are dropped.
	reEmptyPred = regexp.MustCompile(`\s*\b\w+=(""|\[\])`)
)

// parseRationale turns one recorded routing rationale into its hops.
func parseRationale(rationale string) []routeHop {
	r := strings.TrimSpace(rationale)
	if r == "" {
		return nil
	}
	if m := reFallback.FindStringSubmatch(r); m != nil {
		hops := parseRationale(m[2])
		if len(hops) > 0 {
			hops[len(hops)-1].Failed = true
		}
		return append(hops, routeHop{Kind: "fallback", Text: m[1] + " failed → next provider"})
	}
	if r == "session affinity pin" {
		return []routeHop{{Kind: "pin", Text: "session affinity pin"}}
	}
	if m := reRuleAlias.FindStringSubmatch(r); m != nil {
		return []routeHop{{Kind: "rule", Text: "policy " + m[1] + ": " + when(m[2]) + " → alias " + m[3] + " → " + m[4]}}
	}
	if m := reRuleProv.FindStringSubmatch(r); m != nil {
		return []routeHop{{Kind: "rule", Text: "policy " + m[1] + ": " + when(m[2]) + " → provider " + m[3]}}
	}
	if m := reAlias.FindStringSubmatch(r); m != nil {
		return []routeHop{{Kind: "alias", Text: "alias " + m[1] + " → " + m[2]}}
	}
	if m := reExplicit.FindStringSubmatch(r); m != nil {
		return []routeHop{{Kind: "explicit", Text: "explicit model " + m[1] + " → provider " + m[2]}}
	}
	if m := reSimple.FindStringSubmatch(r); m != nil {
		return []routeHop{{Kind: "router", Text: "router " + m[1] + ": " + m[2]}}
	}
	return []routeHop{{Kind: "route", Text: r}}
}

// when is a rule's predicate with the empty ones removed.
func when(pred string) string {
	if p := strings.TrimSpace(reEmptyPred.ReplaceAllString(pred, "")); p != "" {
		return p
	}
	return "match all"
}

// buildRouteView derives the card from the row's stored routing facts.
func buildRouteView(row store.RequestRow) routeView {
	v := routeView{
		Requested: row.AliasUsed,
		Internal:  row.Kind != "client",
		Served:    row.Provider + "/" + row.Model,
	}
	if v.Internal {
		// A classifier row's rationale is its verdict, shown in the verdict
		// section; it says nothing about routing.
		v.Hops = []routeHop{{Kind: "internal", Text: "Arbiter's own " + row.Kind + " call"}}
	} else {
		v.Hops = parseRationale(row.RoutingRationale)
	}
	if !sameModel(v.Served, row.ActualModel) {
		v.Actual = row.ActualModel
	}
	return v
}
