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

func internalAliasPipeline(internal bool, rt router.Router) *Pipeline {
	resolver := router.NewAliasResolver(map[string]router.Alias{
		"hidden": {Name: "hidden", Type: "pinned", Provider: "primary", Model: "m-primary", Internal: internal},
	}, testProviders(), nil, nil)
	if rt == nil {
		rt = router.NewPolicyRouter("p", []router.PolicyRule{{Target: "hidden"}}, testProviders(), resolver, nil, nil)
	}
	return NewPipeline(
		translator.NewDefaultTranslator(), translator.NewDefaultTranslator(), translator.NewDefaultTranslator(),
		nil, rt, &fakeUpstream{resp: &types.NormalizedResponse{}},
		testProviders(), nil, nil, nil, fakeLogger{}, time.Minute,
		resolver, &capturingWriter{}, nil, nil, nil)
}

// wantUnknown checks err is what a name that was never configured gets, so a
// client cannot tell an internal alias from a typo.
func wantUnknown(t *testing.T, name string, err, unknown error) {
	t.Helper()
	var ue *arbitererrors.UnknownModelError
	if !errors.As(err, &ue) {
		t.Fatalf("%s: err = %v, want UnknownModelError", name, err)
	}
	if got, want := err.Error(), strings.ReplaceAll(unknown.Error(), "nosuch", "hidden"); got != want {
		t.Errorf("%s: err = %q, want %q", name, got, want)
	}
}

func TestInternalAliasLooksUnknownToClients(t *testing.T) {
	p := internalAliasPipeline(true, nil)
	run := func(model string) error {
		payload, _ := aliasPayload(model)
		_, err := p.Execute(context.Background(), payload, "openai", "t", "")
		return err
	}
	wantUnknown(t, "chat", run("hidden"), run("nosuch"))
	wantUnknown(t, "variant", run("hidden:free"), run("nosuch:free"))
}

func TestInternalAliasStillServesRules(t *testing.T) {
	p := internalAliasPipeline(true, nil)
	route, _, err := p.resolveRoute(context.Background(), &types.NormalizedRequest{}, false, "", time.Now(), "")
	if err != nil {
		t.Fatalf("rule targeting an internal alias: %v", err)
	}
	if route.Provider != "primary" || route.Model != "m-primary" {
		t.Errorf("route = %s/%s, want primary/m-primary", route.Provider, route.Model)
	}
}

// A pin made while the alias was public must not keep serving it.
func TestInternalAliasIgnoresOldPin(t *testing.T) {
	public := internalAliasPipeline(false, nil)
	payload, _ := aliasPayload("hidden")
	if _, err := public.Execute(context.Background(), payload, "openai", "t1", ""); err != nil {
		t.Fatalf("public alias: %v", err)
	}
	p := internalAliasPipeline(true, nil)
	p.affinity = public.affinity
	_, err := p.Execute(context.Background(), payload, "openai", "t2", "")
	var ue *arbitererrors.UnknownModelError
	if !errors.As(err, &ue) {
		t.Fatalf("err = %v, want UnknownModelError", err)
	}
}

func TestInternalAliasLooksUnknownToEmbeddings(t *testing.T) {
	p, fe, _ := newEmbedPipeline(t, nil, map[string]router.Alias{
		"hidden": {Name: "hidden", Type: "pinned", Provider: "c-local", Model: "nomic-embed", Internal: true},
	}, nil)
	_, err := p.ExecuteEmbeddings(context.Background(), embedBody("hidden"), "t")
	_, unknown := p.ExecuteEmbeddings(context.Background(), embedBody("nosuch"), "t")
	wantUnknown(t, "embeddings", err, unknown)
	if len(fe.calls) != 0 {
		t.Errorf("calls = %v, want none", fe.calls)
	}
}
