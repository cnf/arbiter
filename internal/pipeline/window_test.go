package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/router"
	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// #91 at the pipeline: the checks the router cannot make.

type windowCat map[string]int

func (c windowCat) Lookup(provider, model string) (types.ModelCost, bool) {
	n, ok := c[provider+"/"+model]
	if !ok {
		return types.ModelCost{}, false
	}
	return types.ModelCost{Provider: provider, Model: model, MaxInputTokens: &n}, true
}

func windowPipeline(rr *recordingRouter, fu *fakeUpstream, model string, cat windowCat, fallbacks []string) *Pipeline {
	return NewPipeline(nil, fakeNormalizer{model: model}, fakeDenormalizer{}, nil, rr, fu,
		testProviders(), fallbacks, nil, nil, fakeLogger{}, time.Minute, affinityTestResolver(), nil, cat, nil, nil)
}

func isWindowErr(err error) bool {
	var w *arbitererrors.ContextWindowError
	return errors.As(err, &w) && arbitererrors.StatusFor(err) == 400
}

// A conversation that outgrows its pinned model is refused with a 400 that
// says so — not quietly moved to another model, and not sent upstream.
func TestPinnedConversationThatOutgrowsItsModelIsRefused(t *testing.T) {
	rr := &recordingRouter{route: primaryRoute()}
	fu := &fakeUpstream{resp: &types.NormalizedResponse{}}
	p := windowPipeline(rr, fu, "auto", windowCat{"primary/m-primary": 100}, nil)

	// The session key is the hint, so the second, much longer turn still
	// lands on the first turn's pin.
	if _, err := p.Execute(context.Background(), []byte("short"), "openai", "t1", "chat-1"); err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	_, err := p.Execute(context.Background(), []byte(strings.Repeat("x", 4000)), "openai", "t2", "chat-1")
	if !isWindowErr(err) {
		t.Fatalf("turn 2 err = %v, want a 400 ContextWindowError", err)
	}
	if !strings.Contains(err.Error(), "pinned to primary/m-primary") {
		t.Errorf("error does not name the pinned model: %v", err)
	}
	if len(fu.calls) != 1 || rr.calls != 1 {
		t.Errorf("upstream calls %v, routing calls %d: the refused turn must reach neither", fu.calls, rr.calls)
	}
}

// Fallback candidates that cannot take the request are skipped; when none
// can, the error says which and why instead of a generic upstream failure.
func TestFallbacksThatCannotTakeTheRequestAreSkipped(t *testing.T) {
	fu := &fakeUpstream{
		sendErr: map[string]error{"primary": upstream429("primary", time.Minute)},
		resp:    &types.NormalizedResponse{},
	}
	cat := windowCat{"primary/m-primary": 1_000_000, "fallback1/m-fallback1": 100, "fallback2/m-fallback2": 1_000_000}
	p := windowPipeline(&recordingRouter{}, fu, "auto", cat, []string{"fallback1", "fallback2"})
	req := &types.NormalizedRequest{Model: "auto", SystemPrompt: strings.Repeat("x", 4000)}

	if _, _, _, _, err := p.tryUpstream(context.Background(), primaryRoute(), req); err != nil {
		t.Fatalf("tryUpstream: %v", err)
	}
	if strings.Join(fu.calls, ",") != "primary,fallback2" {
		t.Fatalf("calls = %v, want [primary fallback2] (fallback1 is too small)", fu.calls)
	}

	fu2 := &fakeUpstream{resp: &types.NormalizedResponse{}}
	p2 := windowPipeline(&recordingRouter{}, fu2, "auto", windowCat{"primary/m-primary": 100, "fallback1/m-fallback1": 100}, []string{"fallback1"})
	_, _, _, _, err := p2.tryUpstream(context.Background(), primaryRoute(), req)
	if !isWindowErr(err) || !strings.Contains(err.Error(), "fallback1/m-fallback1") {
		t.Fatalf("err = %v, want a ContextWindowError naming each skipped model", err)
	}
	if len(fu2.calls) != 0 {
		t.Errorf("calls = %v, want none", fu2.calls)
	}
}

// A model the client named itself goes as asked; the upstream answers for
// its own window.
func TestExplicitModelIsNotWindowChecked(t *testing.T) {
	fu := &fakeUpstream{resp: &types.NormalizedResponse{}}
	p := windowPipeline(&recordingRouter{}, fu, "auto", windowCat{"primary/m-primary": 100}, nil)
	route := primaryRoute()
	route.ExplicitModel = true
	req := &types.NormalizedRequest{Model: "m-primary", SystemPrompt: strings.Repeat("x", 4000)}
	if _, _, _, _, err := p.tryUpstream(context.Background(), route, req); err != nil {
		t.Fatalf("explicit model refused: %v", err)
	}
}

// In fit mode (#98) a fallback only has to fit the request, not the
// advertised window.
func TestFitAliasFallbackOnlyHasToFitTheRequest(t *testing.T) {
	fu := &fakeUpstream{sendErr: map[string]error{"primary": upstream429("primary", time.Minute)}, resp: &types.NormalizedResponse{}}
	res := router.NewAliasResolver(map[string]router.Alias{
		"big": {Name: "big", Force: map[string][]string{}, ContextWindow: 1_000_000, ContextWindowFit: true},
	}, testProviders(), nil, nil)
	p := NewPipeline(nil, fakeNormalizer{model: "big"}, fakeDenormalizer{}, nil, &recordingRouter{}, fu,
		testProviders(), []string{"fallback1", "fallback2"}, nil, nil, fakeLogger{}, time.Minute, res, nil,
		windowCat{"primary/m-primary": 1_000_000, "fallback1/m-fallback1": 200, "fallback2/m-fallback2": 200_000}, nil, nil)

	// ~1000 estimated tokens: too big for fallback1 (200), fits fallback2.
	req := &types.NormalizedRequest{Model: "big", SystemPrompt: strings.Repeat("x", 4000)}
	if _, _, _, _, err := p.tryUpstream(context.Background(), primaryRoute(), req); err != nil {
		t.Fatalf("tryUpstream: %v", err)
	}
	if got := strings.Join(fu.calls, ","); got != "primary,fallback2" {
		t.Errorf("calls = %s, want primary,fallback2 (fallback1 cannot fit the request; fallback2 need not be 1M)", got)
	}
}

// A force alias's context_window applies to fallbacks too: a model that
// cannot back the promise is never served under it.
func TestAliasWindowAppliesToFallbacks(t *testing.T) {
	fu := &fakeUpstream{sendErr: map[string]error{"primary": upstream429("primary", time.Minute)}, resp: &types.NormalizedResponse{}}
	res := router.NewAliasResolver(map[string]router.Alias{
		"big": {Name: "big", Force: map[string][]string{}, ContextWindow: 1_000_000},
	}, testProviders(), nil, nil)
	p := NewPipeline(nil, fakeNormalizer{model: "big"}, fakeDenormalizer{}, nil, &recordingRouter{}, fu,
		testProviders(), []string{"fallback1"}, nil, nil, fakeLogger{}, time.Minute, res, nil,
		windowCat{"primary/m-primary": 1_000_000, "fallback1/m-fallback1": 200_000}, nil, nil)

	_, _, _, _, err := p.tryUpstream(context.Background(), primaryRoute(), &types.NormalizedRequest{Model: "big"})
	if err == nil || strings.Join(fu.calls, ",") != "primary" {
		t.Fatalf("calls = %v err = %v: the 200k fallback must not serve a 1M alias", fu.calls, err)
	}
}

// overflowErr is an upstream refusing a prompt as longer than its window,
// quoting its limit the way OpenAI-compatible upstreams do (#98).
func overflowErr(provider string) error {
	e := arbitererrors.NewUpstreamError(provider, 400, `{"error":{"message":"This model's maximum context length is 262144 tokens.","code":"context_length_exceeded"}}`, nil)
	e.ContextOverflow = true
	return e
}

// An upstream that refuses a routed request as too long is treated like a
// window miss the estimate did not catch (#98): the next candidate is tried.
func TestUpstreamOverflowMovesToNextCandidate(t *testing.T) {
	fu := &fakeUpstream{sendErr: map[string]error{"primary": overflowErr("primary")}, resp: &types.NormalizedResponse{}}
	p := windowPipeline(&recordingRouter{}, fu, "auto", nil, []string{"fallback1"})
	if _, _, _, _, err := p.tryUpstream(context.Background(), primaryRoute(), &types.NormalizedRequest{Model: "auto"}); err != nil {
		t.Fatalf("tryUpstream: %v", err)
	}
	if got := strings.Join(fu.calls, ","); got != "primary,fallback1" {
		t.Errorf("calls = %s, want primary,fallback1", got)
	}
}

// When nothing else can take it, the client gets Arbiter's own 400, which
// quotes no limit: Hermes saves a quoted limit as the alias's window, so the
// upstream's "maximum context length is 262144" must not reach it. The
// upstream's text survives as the cause, for the record.
func TestUpstreamOverflowNeverReachesTheClient(t *testing.T) {
	fu := &fakeUpstream{sendErr: map[string]error{"primary": overflowErr("primary"), "fallback1": overflowErr("fallback1")}}
	p := windowPipeline(&recordingRouter{}, fu, "auto", nil, []string{"fallback1"})
	_, _, _, _, err := p.tryUpstream(context.Background(), primaryRoute(), &types.NormalizedRequest{Model: "auto"})
	var w *arbitererrors.ContextWindowError
	if !errors.As(err, &w) || arbitererrors.StatusFor(err) != 400 {
		t.Fatalf("err = %v, want a 400 ContextWindowError", err)
	}
	if strings.Contains(w.Message, "262144") {
		t.Errorf("client-facing message quotes the upstream's limit: %q", w.Message)
	}
	if !strings.Contains(w.Message, "primary/m-primary") || !strings.Contains(w.Message, "fallback1/m-fallback1") {
		t.Errorf("message should name both refusing models: %q", w.Message)
	}
	if !strings.Contains(err.Error(), "262144") {
		t.Errorf("the upstream's own text should survive in the recorded error: %v", err)
	}
	if got := upstreamFailureStatus(err); got != 400 {
		t.Errorf("recorded status = %d, want 400", got)
	}
}

// An explicit model is the client's own choice: its upstream's answer,
// limit included, is the right one to pass on, and nothing is substituted.
func TestUpstreamOverflowOnExplicitModelIsPassedThrough(t *testing.T) {
	fu := &fakeUpstream{sendErr: map[string]error{"primary": overflowErr("primary")}, resp: &types.NormalizedResponse{}}
	p := windowPipeline(&recordingRouter{}, fu, "m-primary", nil, []string{"fallback1"})
	route := primaryRoute()
	route.ExplicitModel = true
	_, _, _, _, err := p.tryUpstream(context.Background(), route, &types.NormalizedRequest{Model: "m-primary"})
	var w *arbitererrors.ContextWindowError
	if errors.As(err, &w) || !isContextOverflow(err) {
		t.Fatalf("err = %v, want the upstream's own overflow error", err)
	}
	if got := strings.Join(fu.calls, ","); got != "primary" {
		t.Errorf("calls = %s, want primary only", got)
	}
}
