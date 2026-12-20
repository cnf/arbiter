package router

import (
	"context"
	"errors"
	"testing"

	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

func testProviders() map[string]types.ProviderConfig {
	return map[string]types.ProviderConfig{
		"claude": {Name: "claude", Type: "anthropic", Models: []string{"claude-3-opus-20250219"}},
		"gpt4":   {Name: "gpt4", Type: "openai", Models: []string{"gpt-4o"}},
	}
}

func TestPolicyConditionStringShowsOnlyUsedPredicates(t *testing.T) {
	condition := PolicyCondition{
		Domain:                  "discovery",
		Capabilities:            []string{"vision", "tool_use"},
		RequestKind:             "title",
		RequiresInputModalities: []string{"image"},
	}
	if got, want := condition.String(), `domain="discovery" capabilities=[vision tool_use] request_kind="title" requires_input_modalities=[image]`; got != want {
		t.Fatalf("PolicyCondition.String() = %q, want %q", got, want)
	}

	if got, want := (PolicyCondition{}).String(), "match all"; got != want {
		t.Fatalf("empty PolicyCondition.String() = %q, want %q", got, want)
	}
}

func TestPolicyRouterFirstMatchWins(t *testing.T) {
	rules := []PolicyRule{
		{When: PolicyCondition{Domain: "code_generation"}, Provider: "claude"},
		{When: PolicyCondition{}, Provider: "gpt4"}, // wildcard catch-all
	}
	pr := NewPolicyRouter("test", rules, testProviders(), nil, nil, nil)

	route, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{Domain: "code_generation"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if route.Provider != "claude" {
		t.Errorf("provider = %q, want claude", route.Provider)
	}
	if route.Model != "claude-3-opus-20250219" {
		t.Errorf("model = %q, want claude-3-opus-20250219", route.Model)
	}
}

func TestPolicyRouterWildcardFallsThrough(t *testing.T) {
	rules := []PolicyRule{
		{When: PolicyCondition{Domain: "code_generation"}, Provider: "claude"},
		{When: PolicyCondition{}, Provider: "gpt4"},
	}
	pr := NewPolicyRouter("test", rules, testProviders(), nil, nil, nil)

	route, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{Domain: "chat"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if route.Provider != "gpt4" {
		t.Errorf("provider = %q, want gpt4", route.Provider)
	}
}

func TestPolicyRouterNoMatchErrors(t *testing.T) {
	rules := []PolicyRule{
		{When: PolicyCondition{Domain: "code_generation"}, Provider: "claude"},
	}
	pr := NewPolicyRouter("test", rules, testProviders(), nil, nil, nil)

	_, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{Domain: "chat"})
	if err == nil {
		t.Fatal("expected error for no matching rule, got nil")
	}
}

func TestPolicyRouterUnconfiguredProviderErrors(t *testing.T) {
	rules := []PolicyRule{
		{When: PolicyCondition{}, Provider: "nonexistent"},
	}
	pr := NewPolicyRouter("test", rules, testProviders(), nil, nil, nil)

	_, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{})
	if err == nil {
		t.Fatal("expected error for unconfigured provider, got nil")
	}
}

func TestPolicyRouterCapabilitiesRequireAll(t *testing.T) {
	rules := []PolicyRule{
		{When: PolicyCondition{Capabilities: []string{"vision", "tool_use"}}, Provider: "gpt4"},
	}
	pr := NewPolicyRouter("test", rules, testProviders(), nil, nil, nil)

	// only one of two required capabilities present -> no match
	_, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{RequiredCapabilities: []string{"vision"}})
	if err == nil {
		t.Fatal("expected no match with partial capabilities, got a route")
	}

	// both present -> match
	route, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{RequiredCapabilities: []string{"vision", "tool_use"}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if route.Provider != "gpt4" {
		t.Errorf("provider = %q, want gpt4", route.Provider)
	}
}

func TestPolicyRouterTagsRequireAll(t *testing.T) {
	rules := []PolicyRule{
		{When: PolicyCondition{Tags: []string{"python", "french"}}, Provider: "gpt4"},
	}
	pr := NewPolicyRouter("test", rules, testProviders(), nil, nil, nil)

	// only one of two required tags present -> no match
	_, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{Tags: []string{"python"}})
	if err == nil {
		t.Fatal("expected no match with partial tags, got a route")
	}

	// both present -> match
	route, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{Tags: []string{"python", "french", "extra"}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if route.Provider != "gpt4" {
		t.Errorf("provider = %q, want gpt4", route.Provider)
	}
}

// A `when: {tags: [...]}` rule must match Signals.Tags and Signals.Tags only:
// a capability of the same spelling must not satisfy it, or the two
// vocabularies would silently become interchangeable (see Signals.Tags).
func TestPolicyRouterTagsDoNotMatchCapabilities(t *testing.T) {
	rules := []PolicyRule{
		{When: PolicyCondition{Tags: []string{"vision"}}, Provider: "gpt4"},
		{When: PolicyCondition{}, Provider: "claude"},
	}
	pr := NewPolicyRouter("test", rules, testProviders(), nil, nil, nil)

	// capabilities hold "vision" but tags are empty -> the tag rule must not
	// match, so the catch-all serves.
	route, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{RequiredCapabilities: []string{"vision"}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if route.Provider != "claude" {
		t.Errorf("provider = %q, want claude (tag rule must not match a capability)", route.Provider)
	}
}

func TestPolicyRouterModelOverride(t *testing.T) {
	rules := []PolicyRule{
		{When: PolicyCondition{}, Provider: "claude", Model: "claude-3-haiku-20250307"},
	}
	pr := NewPolicyRouter("test", rules, testProviders(), nil, nil, nil)

	route, err := pr.Route(context.Background(), &types.NormalizedRequest{Model: "claude-3-opus-20250219"}, types.Signals{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// rule's explicit model wins over the request's requested model
	if route.Model != "claude-3-haiku-20250307" {
		t.Errorf("model = %q, want claude-3-haiku-20250307", route.Model)
	}
}

func TestPolicyRouterDifficultyMatches(t *testing.T) {
	rules := []PolicyRule{
		{When: PolicyCondition{Domain: "code_generation", Difficulty: "hard"}, Provider: "claude"},
		{When: PolicyCondition{}, Provider: "gpt4"},
	}
	pr := NewPolicyRouter("test", rules, testProviders(), nil, nil, nil)

	route, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{Domain: "code_generation", Difficulty: "hard"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if route.Provider != "claude" {
		t.Errorf("provider = %q, want claude", route.Provider)
	}
}

func TestPolicyRouterDifficultyWildcardFallsThrough(t *testing.T) {
	rules := []PolicyRule{
		{When: PolicyCondition{Domain: "code_generation", Difficulty: "hard"}, Provider: "claude"},
		{When: PolicyCondition{}, Provider: "gpt4"},
	}
	pr := NewPolicyRouter("test", rules, testProviders(), nil, nil, nil)

	// same domain, different difficulty -> falls through to the wildcard
	route, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{Domain: "code_generation", Difficulty: "easy"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if route.Provider != "gpt4" {
		t.Errorf("provider = %q, want gpt4", route.Provider)
	}
}

func TestPolicyRouterTargetResolvesPinnedAlias(t *testing.T) {
	aliases := map[string]Alias{
		"cheap-claude": {Name: "cheap-claude", Type: "pinned", Provider: "claude", Model: "claude-3-opus-20250219"},
	}
	resolver := NewAliasResolver(aliases, testProviders(), nil, nil)
	rules := []PolicyRule{
		{When: PolicyCondition{}, Target: "cheap-claude"},
	}
	pr := NewPolicyRouter("test", rules, testProviders(), resolver, nil, nil)

	route, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if route.Provider != "claude" || route.Model != "claude-3-opus-20250219" {
		t.Errorf("route = %+v, want claude/claude-3-opus-20250219", route)
	}
}

func TestPolicyRouterTargetResolvesGroupWithFallbacks(t *testing.T) {
	aliases := map[string]Alias{
		"free-search": {
			Name: "free-search",
			Type: "group",
			Members: []AliasMember{
				{Provider: "claude", Model: "claude-3-opus-20250219"},
				{Provider: "gpt4", Model: "gpt-4o"},
			},
		},
	}
	pick := func(members []AliasMember, _ string, _ CostLatencyLookup) AliasMember { return members[0] }
	resolver := NewAliasResolver(aliases, testProviders(), pick, nil)
	rules := []PolicyRule{
		{When: PolicyCondition{}, Target: "free-search"},
	}
	pr := NewPolicyRouter("test", rules, testProviders(), resolver, nil, nil)

	route, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if route.Provider != "claude" {
		t.Fatalf("provider = %q, want claude (the picked member)", route.Provider)
	}
	if len(route.Fallbacks) != 1 || route.Fallbacks[0].Provider != "gpt4" {
		t.Errorf("Fallbacks = %+v, want one entry for gpt4 (the unselected member)", route.Fallbacks)
	}
}

func TestPolicyRouterTargetWithoutResolverErrors(t *testing.T) {
	rules := []PolicyRule{
		{When: PolicyCondition{}, Target: "cheap-claude"},
	}
	pr := NewPolicyRouter("test", rules, testProviders(), nil, nil, nil)

	_, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{})
	if err == nil {
		t.Fatal("expected an error: a Target rule with no configured resolver")
	}
}

func TestPolicyRouterChainedWithSimpleFallback(t *testing.T) {
	policy := NewPolicyRouter("policy", []PolicyRule{
		{When: PolicyCondition{Domain: "code_generation"}, Provider: "claude"},
	}, testProviders(), nil, nil, nil)
	simple := NewSimpleRouter("fallback", "gpt4", "", testProviders())
	chained := NewChainedRouter("chained", []Router{policy, simple})

	route, err := chained.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{Domain: "chat"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if route.Provider != "gpt4" {
		t.Errorf("provider = %q, want gpt4 (fallen through to SimpleRouter)", route.Provider)
	}
}

// A matched rule's Stop target must short-circuit routing entirely: no
// route, and an *arbitererrors.StopError carrying the configured status and
// message — not a generic "no rule matched" miss.
func TestPolicyRouterStopReturnsStopError(t *testing.T) {
	rules := []PolicyRule{
		{When: PolicyCondition{Domain: "unmatched"}, Stop: &StopTarget{StatusCode: 406, Message: "not like that"}},
		{When: PolicyCondition{}, Provider: "gpt4"},
	}
	pr := NewPolicyRouter("test", rules, testProviders(), nil, nil, nil)

	_, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{Domain: "unmatched"})
	var stopErr *arbitererrors.StopError
	if !errors.As(err, &stopErr) {
		t.Fatalf("Route error = %v, want an *arbitererrors.StopError", err)
	}
	if stopErr.StatusCode != 406 || stopErr.Message != "not like that" {
		t.Errorf("StopError = {%d, %q}, want {406, \"not like that\"}", stopErr.StatusCode, stopErr.Message)
	}
}

// A Stop target in the catch-all position (When: {}) is the documented
// "refuse everything that reaches here" shape — it must fire exactly like a
// stop on a specific rule.
func TestPolicyRouterStopInCatchAllPosition(t *testing.T) {
	rules := []PolicyRule{
		{When: PolicyCondition{Domain: "code_generation"}, Provider: "claude"},
		{When: PolicyCondition{}, Stop: &StopTarget{StatusCode: 400, Message: "no policy for this request"}},
	}
	pr := NewPolicyRouter("test", rules, testProviders(), nil, nil, nil)

	_, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{Domain: "chat"})
	var stopErr *arbitererrors.StopError
	if !errors.As(err, &stopErr) {
		t.Fatalf("Route error = %v, want an *arbitererrors.StopError", err)
	}
	if stopErr.StatusCode != 400 {
		t.Errorf("StatusCode = %d, want 400", stopErr.StatusCode)
	}
}

// The core #43 requirement: ChainedRouter must not treat a StopError as
// "this router doesn't apply here" and fall through to the next one — an
// operator's explicit refusal must not be quietly overridden by a later
// router's fallback.
func TestChainedRouterDoesNotSwallowStop(t *testing.T) {
	policy := NewPolicyRouter("policy", []PolicyRule{
		{When: PolicyCondition{}, Stop: &StopTarget{StatusCode: 406, Message: "refused"}},
	}, testProviders(), nil, nil, nil)
	simple := NewSimpleRouter("fallback", "gpt4", "", testProviders())
	chained := NewChainedRouter("chained", []Router{policy, simple})

	_, err := chained.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{})
	var stopErr *arbitererrors.StopError
	if !errors.As(err, &stopErr) {
		t.Fatalf("Route error = %v, want an *arbitererrors.StopError (not a fallthrough to SimpleRouter)", err)
	}
	if stopErr.StatusCode != 406 {
		t.Errorf("StatusCode = %d, want 406", stopErr.StatusCode)
	}
}

// The ordinary "no rule matched" miss — no Stop involved — must still fall
// through a chain exactly as before; only a Stop is terminal.
func TestChainedRouterStillFallsThroughOnOrdinaryMiss(t *testing.T) {
	policy := NewPolicyRouter("policy", []PolicyRule{
		{When: PolicyCondition{Domain: "code_generation"}, Provider: "claude"},
	}, testProviders(), nil, nil, nil)
	simple := NewSimpleRouter("fallback", "gpt4", "", testProviders())
	chained := NewChainedRouter("chained", []Router{policy, simple})

	route, err := chained.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{Domain: "chat"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if route.Provider != "gpt4" {
		t.Errorf("provider = %q, want gpt4 (fallen through to SimpleRouter)", route.Provider)
	}
}

// #11: RequestKind matches like any other condition field — first-match-wins,
// exact string equality against signals.RequestKind. A rule with RequestKind
// set must not match a request whose kind differs, even when every other
// field (here, none) is a wildcard.
func TestPolicyConditionMatchesRequestKind(t *testing.T) {
	rules := []PolicyRule{
		{When: PolicyCondition{RequestKind: "title"}, Provider: "gpt4"},
		{When: PolicyCondition{}, Provider: "claude"}, // wildcard catch-all
	}
	pr := NewPolicyRouter("test", rules, testProviders(), nil, nil, nil)

	route, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{RequestKind: "title"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if route.Provider != "gpt4" {
		t.Fatalf("provider = %q, want gpt4 (matched on request_kind)", route.Provider)
	}
}

// A request whose kind does NOT match a RequestKind-guarded rule must skip
// it and fall through, exactly like every other condition field.
func TestPolicyConditionSkipsRuleOnRequestKindMismatch(t *testing.T) {
	rules := []PolicyRule{
		{When: PolicyCondition{RequestKind: "title"}, Provider: "gpt4"},
		{When: PolicyCondition{}, Provider: "claude"},
	}
	pr := NewPolicyRouter("test", rules, testProviders(), nil, nil, nil)

	route, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if route.Provider != "claude" {
		t.Fatalf("provider = %q, want claude (ordinary request skips the title-only rule)", route.Provider)
	}
}

// #79 phase 2: the client's requested reasoning effort (Signals.ClientEffort)
// matches a `when: {effort: ...}` rule by exact string equality, like any
// other condition field — first-match-wins over the wildcard catch-all.
func TestPolicyConditionMatchesClientEffort(t *testing.T) {
	rules := []PolicyRule{
		{When: PolicyCondition{Effort: "high"}, Provider: "gpt4"},
		{When: PolicyCondition{}, Provider: "claude"}, // wildcard catch-all
	}
	pr := NewPolicyRouter("test", rules, testProviders(), nil, nil, nil)

	route, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{ClientEffort: "high"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if route.Provider != "gpt4" {
		t.Fatalf("provider = %q, want gpt4 (matched on client effort)", route.Provider)
	}
}

// No effort requested is a wildcard, not a required-empty: a request that
// asked for nothing must skip an effort-guarded rule and fall through, exactly
// as an unset field does everywhere else.
func TestPolicyConditionSkipsRuleOnClientEffortMismatch(t *testing.T) {
	rules := []PolicyRule{
		{When: PolicyCondition{Effort: "high"}, Provider: "gpt4"},
		{When: PolicyCondition{}, Provider: "claude"},
	}
	pr := NewPolicyRouter("test", rules, testProviders(), nil, nil, nil)

	route, err := pr.Route(context.Background(), &types.NormalizedRequest{}, types.Signals{ClientEffort: "low"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if route.Provider != "claude" {
		t.Fatalf("provider = %q, want claude (low-effort request skips the high-only rule)", route.Provider)
	}
}
