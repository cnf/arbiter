package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/store"
)

// #112: the routing line on the Sessions page and the block drill-down shows
// the upstream-reported model when it names a different model (the
// inspector's sameModel rule) and stays one segment when it is the same model
// with the provider prefix dropped. Before this the second segment was built
// with a bare != and then never rendered at all.
func TestRoutingChainUsesSameModel(t *testing.T) {
	for _, c := range []struct {
		row  store.RequestRow
		want string
	}{
		{store.RequestRow{Provider: "claude", Model: "claude-opus-5-5", ActualModel: "claude-opus-5-5"}, "literal: claude claude-opus-5-5"},
		{store.RequestRow{Provider: "claude", Model: "claude/claude-sonnet-5", ActualModel: "claude-sonnet-5", AliasUsed: "arbiter"}, "arbiter: claude claude/claude-sonnet-5"},
		{store.RequestRow{Provider: "openrouter", Model: "openrouter/free", ActualModel: "meta/muse-ember-1.1:free", AliasUsed: "free-fast"},
			"free-fast: openrouter openrouter/free → meta/muse-ember-1.1:free"},
		{store.RequestRow{Provider: "deepseek", Model: "~deepseek/deepseek-flash-latest", ActualModel: "deepseek-4-flash"},
			"literal: deepseek ~deepseek/deepseek-flash-latest → deepseek-4-flash"},
	} {
		if got := (requestRowView{RequestRow: c.row}).RouteLabel(); got != c.want {
			t.Errorf("RouteLabel(%s/%s, actual %s) = %q, want %q", c.row.Provider, c.row.Model, c.row.ActualModel, got, c.want)
		}
	}
}

// The lane node carries the full label, so its tooltip and detail panel say
// which model actually answered.
func TestLaneNodeShowsUpstreamModel(t *testing.T) {
	now := time.Now().UTC()
	h, _ := newSeededHandler(t, store.Event{
		TraceID: "lane-actual", SessionKey: "lane-actual", Kind: "client", Provider: "openrouter", Model: "openrouter/free",
		ActualModel: "meta/muse-ember-1.1:free", AliasUsed: "free-fast", StatusCode: 200, Ts: now,
	})
	body := serve(t, h, "GET", "/admin/ui/sessions?live_only=0", false).Body.String()
	const want = "free-fast: openrouter openrouter/free → meta/muse-ember-1.1:free"
	if !strings.Contains(body, `data-route="`+want+`"`) {
		t.Errorf("lane node data-route lacks the upstream model %q", want)
	}
	if !strings.Contains(body, `<span class="tip">`+want+` · `) {
		t.Errorf("lane node tooltip lacks the upstream model %q", want)
	}
}
