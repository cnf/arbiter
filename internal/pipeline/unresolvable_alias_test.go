package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/router"
	"github.com/cnf/arbiter/internal/translator"
	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// wantAliasRefusal checks err is a 500 whose message names the alias and says
// why it could not be resolved.
func wantAliasRefusal(t *testing.T, err error, alias, why string) {
	t.Helper()
	var re *arbitererrors.RoutingError
	if !errors.As(err, &re) || arbitererrors.StatusFor(err) != 500 {
		t.Fatalf("err = %v, want a RoutingError with status 500", err)
	}
	for _, want := range []string{alias, why} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %q, want it to contain %q", err, want)
		}
	}
}

// A client naming an alias that cannot be resolved is refused, even when a
// catch-all rule could serve the request (#163). A force alias still goes to
// the rules.
func TestChatRefusesUnresolvableAlias(t *testing.T) {
	providers := testProviders()
	resolver := router.NewAliasResolver(map[string]router.Alias{
		"good":   {Name: "good", Type: "pinned", Provider: "primary", Model: "m-primary"},
		"broken": {Name: "broken", Type: "pinned", Provider: "gone", Model: "m"},
		"auto":   {Name: "auto", Force: map[string][]string{}},
	}, providers, nil, nil)
	w := &capturingWriter{}
	p := NewPipeline(
		translator.NewDefaultTranslator(), translator.NewDefaultTranslator(), translator.NewDefaultTranslator(),
		nil, router.NewPolicyRouter("p", []router.PolicyRule{{Target: "good"}}, providers, resolver, nil, nil),
		&fakeUpstream{resp: &types.NormalizedResponse{}},
		providers, nil, nil, nil, fakeLogger{}, time.Minute,
		resolver, w, nil, nil, nil)

	payload, _ := aliasPayload("broken")
	_, err := p.Execute(context.Background(), payload, "openai", "t1", "")
	wantAliasRefusal(t, err, `"broken"`, `provider "gone" is not configured`)
	if ev, ok := w.last(); !ok || ev.StatusCode != 500 {
		t.Errorf("refusal not recorded as a 500: %+v", ev)
	}

	payload, _ = aliasPayload("auto")
	if _, err := p.Execute(context.Background(), payload, "openai", "t2", ""); err != nil {
		t.Errorf("force alias: %v, want it routed by the rule", err)
	}
}

// The same for a one-shot request (#163).
func TestEmbeddingsRefusesUnresolvableAlias(t *testing.T) {
	aliases := map[string]router.Alias{
		"good":   {Name: "good", Type: "pinned", Provider: "a-openai", Model: "text-embedding-3-small"},
		"broken": {Name: "broken", Type: "pinned", Provider: "gone", Model: "m"},
	}
	providers := embedProviders()
	rules := router.NewPolicyRouter("p", []router.PolicyRule{{Target: "good"}}, providers,
		router.NewAliasResolver(aliases, providers, nil, nil), nil, nil)
	p, fe, w := newEmbedPipeline(t, rules, aliases, nil)

	_, err := p.ExecuteEmbeddings(context.Background(), embedBody("broken"), "t1")
	wantAliasRefusal(t, err, `"broken"`, `provider "gone" is not configured`)
	if len(fe.calls) != 0 {
		t.Errorf("nothing should be sent upstream: %v", fe.calls)
	}
	if ev, ok := w.last(); !ok || ev.StatusCode != 500 {
		t.Errorf("refusal not recorded as a 500: %+v", ev)
	}
}
