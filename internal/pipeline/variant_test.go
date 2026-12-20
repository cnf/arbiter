package pipeline

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/router"
	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

func variantTestPipeline(fu *fakeUpstream, model string) *Pipeline {
	provs := map[string]types.ProviderConfig{
		"openrouter": {Name: "openrouter", Type: "openai", Models: []string{"vendor/model"}},
		"other":      {Name: "other", Type: "openai", Models: []string{"other-model"}},
	}
	resolver := router.NewAliasResolver(map[string]router.Alias{
		"auto":     {Name: "auto", Force: map[string][]string{}},
		"cheap":    {Name: "cheap", Type: "pinned", Provider: "openrouter", Model: "vendor/model"},
		"odd:name": {Name: "odd:name", Type: "pinned", Provider: "other", Model: "other-model"},
	}, provs, nil, nil)
	policy := router.NewPolicyRouter("test", []router.PolicyRule{
		{When: router.PolicyCondition{}, Provider: "other"},
	}, provs, resolver, nil, nil)
	return NewPipeline(nil, fakeNormalizer{model: model}, fakeDenormalizer{}, nil, policy, fu, provs, nil, nil, nil, fakeLogger{}, time.Minute, resolver, nil, nil, nil, nil)
}

// A declared model with stacked variant suffixes routes to the provider that
// declares its base, and the suffixed name is what goes upstream.
func TestVariantModelRoutesVerbatim(t *testing.T) {
	fu := &fakeUpstream{resp: &types.NormalizedResponse{}}
	p := variantTestPipeline(fu, "vendor/model:exacto:free")
	if _, err := p.Execute(context.Background(), []byte("hi"), "openai", "t1", ""); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(fu.calls) != 1 || fu.calls[0] != "openrouter" || fu.models[0] != "vendor/model:exacto:free" {
		t.Fatalf("upstream calls = %v models = %v; want openrouter with the suffixed model", fu.calls, fu.models)
	}
}

// A variant on an alias name is rejected, never routed: dropping ":free"
// silently could put the request on a paid model.
func TestVariantOnAliasRejected(t *testing.T) {
	for _, model := range []string{"auto:free", "cheap:exacto", "cheap:nitro:free"} {
		fu := &fakeUpstream{resp: &types.NormalizedResponse{}}
		p := variantTestPipeline(fu, model)
		_, err := p.Execute(context.Background(), []byte("hi"), "openai", "t1", "")
		var unknown *arbitererrors.UnknownModelError
		if !errors.As(err, &unknown) {
			t.Fatalf("%s: error = %v, want *UnknownModelError", model, err)
		}
		if len(fu.calls) != 0 {
			t.Fatalf("%s: upstream calls = %v, want none", model, fu.calls)
		}
	}
}

// An alias whose own name contains a colon still resolves as that alias.
func TestColonAliasNameStillResolves(t *testing.T) {
	fu := &fakeUpstream{resp: &types.NormalizedResponse{}}
	p := variantTestPipeline(fu, "odd:name")
	if _, err := p.Execute(context.Background(), []byte("hi"), "openai", "t1", ""); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(fu.calls) != 1 || fu.calls[0] != "other" {
		t.Fatalf("upstream calls = %v, want other", fu.calls)
	}
}
