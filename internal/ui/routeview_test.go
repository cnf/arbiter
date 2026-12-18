package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/store"
)

// The user's own examples of "same" and "different" (#112): dropping leading
// provider segments is the same model; an upstream alias or group picking a
// concrete model is not.
func TestSameModel(t *testing.T) {
	for _, c := range []struct {
		requested, reported string
		same                bool
	}{
		{"claude/claude-opus-5-5", "claude-opus-5-5", true},
		{"claude/claude/claude-sonnet-5", "claude-sonnet-5", true},
		{"openrouter/anthropic/claude-sonnet-5", "anthropic/claude-sonnet-5", true},
		{"claude/claude-sonnet-5", "claude/claude-sonnet-5", true},
		{"claude/claude-sonnet-5", "", true},
		{"deepseek/~deepseek/deepseek-flash-latest", "deepseek-4-flash", false},
		{"openrouter/openrouter/free", "meta/muse-ember-1.1:free", false},
		{"openai/gpt-5.2", "gpt-5.2-2026-11-04", false},
		// A suffix of a segment is not a segment: "sonnet-5" is not the
		// model claude-sonnet-5 with a prefix dropped.
		{"claude/claude-sonnet-5", "sonnet-5", false},
	} {
		if got := sameModel(c.requested, c.reported); got != c.same {
			t.Errorf("sameModel(%q, %q) = %v, want %v", c.requested, c.reported, got, c.same)
		}
	}
}

// Every rationale format the router and pipeline write gets its own badge,
// and an unknown one is shown verbatim rather than dropped.
func TestParseRationale(t *testing.T) {
	for _, c := range []struct {
		in    string
		kinds []string
		text  string // substring of the last hop's text
	}{
		{"session affinity pin", []string{"pin"}, "session affinity pin"},
		{`policy router "policy": domain="code" effort="" capabilities=[] cost_class="" -> alias "coder" -> claude/claude/claude-sonnet-5`,
			[]string{"rule"}, `policy policy: domain="code" → alias coder → claude/claude/claude-sonnet-5`},
		{`policy router "p": domain="code" -> provider "claude"`, []string{"rule"}, `domain="code" → provider claude`},
		{`policy router "p":  -> provider "claude"`, []string{"rule"}, "match all → provider claude"},
		{`client requested alias "free-fast" -> openrouter/openrouter/free`, []string{"alias"}, "alias free-fast → openrouter/openrouter/free"},
		{`explicit model "claude-haiku-5" -> provider "claude"`, []string{"explicit"}, "explicit model claude-haiku-5 → provider claude"},
		{`simple router "default": default provider`, []string{"router"}, "router default: default provider"},
		{`fallback after provider "openrouter" failed (client requested alias "coder" -> openrouter/x)`,
			[]string{"alias", "fallback"}, "openrouter failed → next provider"},
		{"something new", []string{"route"}, "something new"},
	} {
		hops := parseRationale(c.in)
		var kinds []string
		for _, h := range hops {
			kinds = append(kinds, h.Kind)
		}
		if strings.Join(kinds, ",") != strings.Join(c.kinds, ",") {
			t.Errorf("parseRationale(%q) kinds = %v, want %v", c.in, kinds, c.kinds)
			continue
		}
		if last := hops[len(hops)-1].Text; !strings.Contains(last, c.text) {
			t.Errorf("parseRationale(%q) last text = %q, want it to contain %q", c.in, last, c.text)
		}
	}
	// The step before a fallback is the one that failed.
	hops := parseRationale(`fallback after provider "openrouter" failed (session affinity pin)`)
	if !hops[0].Failed || hops[1].Failed {
		t.Errorf("fallback hops Failed = %v/%v, want the failed step marked and the fallback not", hops[0].Failed, hops[1].Failed)
	}
	if parseRationale("") != nil {
		t.Error("an empty rationale produced hops")
	}

	// A classifier call: nobody requested it, and its rationale is a verdict,
	// not a routing reason, so it must not be parsed as one.
	cv := buildRouteView(store.RequestRow{Kind: "classifier", Provider: "local", Model: "tiny",
		RoutingRationale: `LLM classifier replied "code"`})
	if !cv.Internal || len(cv.Hops) != 1 || cv.Hops[0].Kind != "internal" {
		t.Errorf("classifier route view = %+v, want one internal hop", cv)
	}
}

// The rendered card and header chip (#112): the reason is on screen with no
// hover, the header shows only the model that answered when it differs, and
// the served line repeats it.
func TestTranscriptRouteCard(t *testing.T) {
	now := time.Now().UTC()
	h, _ := newSeededHandler(t,
		store.Event{TraceID: "grp", SessionKey: "route-card", Kind: "client", Provider: "openrouter", Model: "openrouter/free",
			StatusCode: 200, Ts: now, AliasUsed: "free-fast", ActualModel: "meta/muse-ember-1.1:free",
			RoutingRationale: "session affinity pin"},
		store.Event{TraceID: "same", SessionKey: "route-same", Kind: "client", Provider: "claude", Model: "claude-opus-5-5",
			StatusCode: 200, Ts: now, ActualModel: "claude-opus-5-5",
			RoutingRationale: `explicit model "claude-opus-5-5" -> provider "claude"`},
	)
	body := serve(t, h, "GET", "/admin/ui/session?key=route-card", false).Body.String()
	for _, want := range []string{
		`<span class="badge pin">pin</span><span class="why">session affinity pin</span>`,
		`free-fast<span class="sub">alias</span>`,
		`openrouter/openrouter/free<span class="sub">upstream reported <span class="changed">meta/muse-ember-1.1:free</span></span>`,
		`<span class="chip actual" title="model the upstream reported answering with; Arbiter asked for openrouter/openrouter/free">meta/muse-ember-1.1:free</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("route card missing %q", want)
		}
	}
	// The header shows the answering model instead of the requested one.
	if strings.Contains(body, `<span class="chip">openrouter/openrouter/free</span>`) {
		t.Error("the header still shows the requested model chip beside the upstream-reported one")
	}
	// The reason is no longer behind a hover card.
	if strings.Contains(body, `class="route-more"`) || strings.Contains(body, "routing rationale</div>") {
		t.Error("the routing reason is still in the old hover card")
	}

	same := serve(t, h, "GET", "/admin/ui/session?key=route-same", false).Body.String()
	if strings.Contains(same, "chip actual") || strings.Contains(same, "upstream reported") {
		t.Error("an upstream report naming the same model (prefix dropped) was shown as different")
	}
	if !strings.Contains(same, `<span class="chip">claude/claude-opus-5-5</span>`) {
		t.Error("a same-model turn lost its served model chip")
	}
	if !strings.Contains(same, `<span class="lit">claude-opus-5-5</span><span class="sub">literal model</span>`) {
		t.Error("a literal-model request did not say so")
	}
}
