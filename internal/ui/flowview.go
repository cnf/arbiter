package ui

import (
	"fmt"
	"sort"
	"strings"

	"github.com/cnf/arbiter/internal/config"
)

// The flow view (#104): the configured pipeline drawn as the path a request
// takes, from config alone — no traffic needed. It answers "how did I
// configure this?": which model names a client can send, what each one
// does, which labels the classifiers can produce, which rule sends what
// where, and what happens on failure.
//
// It is derived from the live *config.Config on every render and follows
// the order the pipeline actually runs (internal/pipeline/execute.go and
// routing.go); docs/routing.md's "Precedence" section describes the same
// order. It reads values only — no request is built or classified here;
// that is the dry-run (#106).

// flowView is the whole flow, top to bottom.
type flowView struct {
	Pre         []flowItem // pre-guardrails, in order
	Names       []flowName // model names a client can send
	Affinity    flowAffinity
	Classifiers []flowClassifier
	Routers     []flowRouter
	Fallbacks   []string // routing.fallback_providers
	MaxRetry    string   // routing.max_retry_wait
	Post        []flowItem
	Warnings    []string // things the flow makes visible that look wrong
}

// flowItem is a guardrail. Pattern, when set, is shown after Summary as
// code (a guardrail's match text).
type flowItem struct {
	Name, Type, Summary, Pattern, Anchor string
}

// flowName is one model name a client can send, and what it does.
type flowName struct {
	Name   string
	Kind   string // model, pinned, group, force
	Effect string // one line: where it goes / what it sets
	Anchor string
	Kinds  string // request_kind stamped, if any
}

type flowAffinity struct {
	Header, TTL string
	NoPin       []string
}

// flowClassifier is one classifier and the labels it can produce.
type flowClassifier struct {
	Name, Type, Axis, Anchor string
	Produces                 []string // values it can fill its axis with
	Notes                    []string // decisive, only_if_unset, fallback, ...
}

type flowRouter struct {
	Name, Type, Anchor string
	Rules              []flowRule
	Default            string // simple router target
}

// flowRule is one policy rule.
type flowRule struct {
	Index    int
	When     string // human-readable condition ("always" for a catch-all)
	Set      string // shaping and no_pin, if any
	Target   string // where it goes
	Stop     bool   // refuses the request
	Anchor   string
	Shadowed bool // an earlier catch-all means this rule never runs
}

// buildFlow derives the flow from cfg.
func buildFlow(cfg *config.Config) flowView {
	var v flowView
	v.Pre = guardrailItems(cfg.Guardrails.Pre, "guardrails.pre")
	v.Post = guardrailItems(cfg.Guardrails.Post, "guardrails.post")
	v.Names = modelNames(cfg)
	v.Affinity = flowAffinity{
		Header: orDefault(cfg.SessionAffinity.Header, "X-Session-Id"),
		TTL:    orDefault(cfg.SessionAffinity.DefaultTTL, "25h"),
		NoPin:  cfg.SessionAffinity.NoPin,
	}
	for _, cc := range cfg.Classifiers {
		v.Classifiers = append(v.Classifiers, classifierFlow(cc))
	}
	for _, rc := range cfg.Routers {
		fr, warn := routerFlow(rc)
		v.Routers = append(v.Routers, fr)
		v.Warnings = append(v.Warnings, warn...)
	}
	v.Fallbacks = cfg.Routing.FallbackProviders
	v.MaxRetry = orDefault(cfg.Routing.MaxRetryWait, "10s")
	return v
}

func guardrailItems(gs []config.GuardrailConfig, path string) []flowItem {
	out := make([]flowItem, 0, len(gs))
	for _, g := range gs {
		item := flowItem{Name: g.Name, Type: g.Type, Anchor: path + "[]", Summary: guardrailSummary(g)}
		if g.Type == "prompt_rewrite" || g.Type == "response_rewrite" || g.Type == "unpin" {
			m, _ := g.Config["match"].(string)
			item.Pattern = clip(strings.ReplaceAll(m, "\n", "⏎"), 50)
		}
		out = append(out, item)
	}
	return out
}

func guardrailSummary(g config.GuardrailConfig) string {
	s := func(k string) string { v, _ := g.Config[k].(string); return v }
	switch g.Type {
	case "system_prompt":
		if b, _ := g.Config["override"].(bool); b {
			return "replaces the system prompt"
		}
		return "adds to the system prompt"
	case "rate_limit":
		var parts []string
		if n := intOf(g.Config["per_minute"]); n > 0 {
			parts = append(parts, fmt.Sprintf("%d/min", n))
		}
		if n := intOf(g.Config["per_day"]); n > 0 {
			parts = append(parts, fmt.Sprintf("%d/day", n))
		}
		return "limits requests to " + strings.Join(parts, ", ")
	case "prompt_rewrite":
		return orDefault(s("action"), "?") + " text matching"
	case "response_rewrite":
		return orDefault(s("action"), "strip") + " reply text matching"
	case "response_flag":
		n := 0
		if l, ok := g.Config["phrases"].([]interface{}); ok {
			n = len(l)
		}
		return fmt.Sprintf("flags replies containing any of %d phrases", n)
	case "unpin":
		return "re-route the conversation when the last message matches"
	}
	return ""
}

// modelNames lists what a client can put in `model`: aliases first (they
// are the designed entry points), then the real models. Internal aliases are
// listed too, marked as such: this is the operator's view.
func modelNames(cfg *config.Config) []flowName {
	var out []flowName
	names := make([]string, 0, len(cfg.Aliases))
	for n := range cfg.Aliases {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		a := cfg.Aliases[n]
		fn := flowName{Name: n, Anchor: "aliases." + n, Kinds: a.RequestKind}
		switch {
		case a.Force != nil:
			fn.Kind = "force"
			fn.Effect = "classify + rules"
			if ft := forceText(a.Force); ft != "" {
				fn.Effect = "sets " + ft + ", then classify + rules"
			}
			if a.ContextWindow > 0 {
				fn.Effect += fmt.Sprintf(" (needs ≥%d tokens context, %s)", a.ContextWindow, orDefault(a.ContextWindowMode, "strict"))
			}
		case a.Type == "pinned" && a.Match != "":
			// Written as type: latest; load resolved it to a pinned alias.
			fn.Kind = "latest"
			fn.Effect = "first model matching " + a.Match + ", now " + target(a.Provider, a.Model)
		case a.Type == "pinned":
			fn.Kind = "pinned"
			fn.Effect = "always " + target(a.Provider, a.Model)
		case a.Type == "group":
			fn.Kind = "group"
			var ms []string
			for _, m := range a.Members {
				ms = append(ms, target(m.Provider, m.Model))
			}
			fn.Effect = orDefault(a.Select, "random") + " of " + strings.Join(ms, ", ")
		}
		if a.Internal {
			fn.Effect += " (internal: clients cannot name it)"
		}
		out = append(out, fn)
	}
	pnames := make([]string, 0, len(cfg.Providers))
	for n := range cfg.Providers {
		pnames = append(pnames, n)
	}
	sort.Strings(pnames)
	var models []string
	for _, p := range pnames {
		models = append(models, cfg.Providers[p].Models...)
	}
	if len(models) > 0 {
		out = append(out, flowName{
			Name: fmt.Sprintf("%d real model names", len(models)), Kind: "model",
			Effect: "go straight to their provider, no classification (" + clip(strings.Join(models, ", "), 120) + ")",
			Anchor: "providers",
		})
	}
	return out
}

func classifierFlow(cc config.ClassifierConfig) flowClassifier {
	fc := flowClassifier{Name: cc.Name, Type: cc.Type, Axis: cc.Axis, Anchor: "classifiers[]"}
	str := func(k string) string { v, _ := cc.Config[k].(string); return v }
	switch cc.Type {
	case "heuristic", "capability_detector":
		if fc.Axis == "" {
			fc.Axis = "domain"
			if cc.Type == "capability_detector" {
				fc.Axis = "capabilities"
			}
		}
		for _, k := range []string{"keywords", "detectors"} {
			if m, ok := cc.Config[k].(map[string]interface{}); ok {
				fc.Produces = append(fc.Produces, sortedMapKeys(m)...)
			}
		}
		if cc.Config["match"] != nil {
			if v := str("value"); v != "" {
				fc.Produces = append(fc.Produces, v)
			}
			if str("value") == "" && len(fc.Produces) == 0 && len(listOf(cc.Config["detect"])) == 0 {
				// Only records a request kind: no axis value is filled.
				fc.Axis = "request_kind"
				fc.Produces = append(fc.Produces, str("request_kind"))
			}
			if k := str("request_kind"); k != "" && fc.Axis != "request_kind" {
				fc.Notes = append(fc.Notes, "text match → request_kind "+k)
			} else {
				fc.Notes = append(fc.Notes, "text match")
			}
			if b, _ := cc.Config["decisive"].(bool); b {
				fc.Notes = append(fc.Notes, "decisive: a hit stops the classifiers below")
			}
		}
		if d := listOf(cc.Config["detect"]); len(d) > 0 {
			fc.Produces = append(fc.Produces, d...)
			fc.Notes = append(fc.Notes, "detected from request structure")
		}
	case "llm":
		if fc.Axis == "" {
			fc.Axis = "domain"
		}
		fc.Produces = labelNames(cc.Config["labels"])
		fc.Notes = append(fc.Notes, "asks "+orDefault(str("alias"), str("model")))
		if e := str("escape"); e != "" {
			fc.Notes = append(fc.Notes, e+" → unmatched")
		}
		fc.Notes = append(fc.Notes, "on failure: "+str("fallback"))
	case "decisions":
		fc.Axis = "per question"
		if qs, ok := cc.Config["questions"].(map[string]interface{}); ok {
			for _, qn := range sortedMapKeys(qs) {
				q, _ := qs[qn].(map[string]interface{})
				axis, _ := q["axis"].(string)
				qt, _ := q["type"].(string)
				var vals []string
				switch qt {
				case "noul":
					v, _ := q["value"].(string)
					vals = []string{v}
				case "score":
					vals = levelNames(q["levels"])
				default:
					vals = labelNames(q["labels"])
				}
				fc.Produces = append(fc.Produces, axis+": "+strings.Join(vals, " / "))
			}
		}
		fc.Notes = append(fc.Notes, "asks "+orDefault(str("alias"), str("model")), "on failure: "+str("fallback"))
	}
	if cc.OnlyIfUnset {
		fc.Notes = append(fc.Notes, "only if the axis is still empty")
	}
	return fc
}

func routerFlow(rc config.RouterConfig) (flowRouter, []string) {
	fr := flowRouter{Name: rc.Name, Type: rc.Type, Anchor: "routers[]"}
	var warns []string
	switch rc.Type {
	case "simple":
		d, _ := rc.Config["default_provider"].(string)
		fr.Default = d
		if f, _ := rc.Config["fallback_provider"].(string); f != "" {
			fr.Default += " (then " + f + ")"
		}
	case "policy":
		rules, _ := rc.Config["rules"].([]interface{})
		catchAll := -1
		for i, raw := range rules {
			m, _ := raw.(map[string]interface{})
			r := flowRule{Index: i + 1, Anchor: "routers[].config.rules[]"}
			when, hasWhen := m["when"].(map[string]interface{})
			r.When = whenText(when)
			setText := ""
			if s, ok := m["set"].(map[string]interface{}); ok {
				var parts []string
				for _, k := range sortedMapKeys(s) {
					parts = append(parts, fmt.Sprintf("%s=%v", k, s[k]))
				}
				setText = strings.Join(parts, ", ")
			}
			// no_pin (#132) is shown with the rule's set: like a set-only
			// rule, a no_pin-only rule annotates and keeps matching.
			if np, _ := m["no_pin"].(bool); np {
				if setText != "" {
					setText += ", "
				}
				setText += "no_pin"
			}
			r.Set = setText
			switch t := m["target"].(type) {
			case string:
				r.Target = t
			case map[string]interface{}:
				st, _ := t["stop"].(map[string]interface{})
				r.Stop = true
				r.Target = fmt.Sprintf("refuse %v: %v", st["error"], st["message"])
			default:
				p, _ := m["provider"].(string)
				mod, _ := m["model"].(string)
				if p != "" {
					r.Target = target(p, mod)
				}
			}
			shapeOnly := r.Target == "" && setText != ""
			if shapeOnly {
				r.Target = "(shapes only, keeps matching)"
			}
			if catchAll >= 0 {
				r.Shadowed = true
			}
			// A rule with no condition that routes (or refuses) ends
			// matching for every request. A shape-only rule does not: it
			// applies and matching continues.
			routes := r.Stop || (r.Target != "" && !shapeOnly)
			if (!hasWhen || len(when) == 0) && routes && catchAll < 0 {
				catchAll = i
			}
			fr.Rules = append(fr.Rules, r)
		}
		if catchAll >= 0 && catchAll < len(rules)-1 {
			warns = append(warns, fmt.Sprintf("router %q: rule %d matches every request, so the %d rule(s) after it never run", rc.Name, catchAll+1, len(rules)-1-catchAll))
		}
	}
	return fr, warns
}

// whenText renders a when: block as "domain = code and tags ⊇ [python]".
func whenText(w map[string]interface{}) string {
	if len(w) == 0 {
		return "always"
	}
	var parts []string
	for _, k := range sortedMapKeys(w) {
		switch v := w[k].(type) {
		case []interface{}:
			parts = append(parts, k+" has "+strings.Join(listOf(v), ", "))
		default:
			parts = append(parts, fmt.Sprintf("%s = %v", k, v))
		}
	}
	return strings.Join(parts, " and ")
}

func forceText(f map[string][]string) string {
	var parts []string
	keys := make([]string, 0, len(f))
	for k := range f {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		parts = append(parts, k+"="+strings.Join(f[k], ","))
	}
	return strings.Join(parts, " ")
}

func target(provider, model string) string {
	if model == "" {
		return provider
	}
	return provider + " / " + model
}

func labelNames(raw interface{}) []string {
	switch v := raw.(type) {
	case []interface{}:
		return listOf(v)
	case map[string]interface{}:
		return sortedMapKeys(v)
	}
	return nil
}

func levelNames(raw interface{}) []string {
	items, _ := raw.([]interface{})
	var out []string
	for _, it := range items {
		switch e := it.(type) {
		case string:
			out = append(out, e)
		case map[string]interface{}:
			n, _ := e["name"].(string)
			out = append(out, n)
		}
	}
	return out
}

func listOf(raw interface{}) []string {
	items, _ := raw.([]interface{})
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, fmt.Sprint(it))
	}
	return out
}

func sortedMapKeys(m map[string]interface{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func intOf(v interface{}) int {
	switch n := v.(type) {
	case int:
		return n
	case float64:
		return int(n)
	}
	return 0
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func clip(s string, n int) string {
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}
