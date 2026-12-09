package pipeline

import (
	"context"
	"errors"
	"net/http"
	"testing"

	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// affordUpstream refuses with OpenRouter's "can only afford N" 402 (#96) while
// the request's max_tokens is above budget (or unset), and succeeds otherwise.
// It records the max_tokens of every attempt.
type affordUpstream struct {
	budget map[string]int // provider -> affordable tokens; absent = always ok
	sent   []int
	calls  []string
}

func (u *affordUpstream) check(route types.Route, req *types.NormalizedRequest) error {
	u.calls = append(u.calls, route.Provider)
	u.sent = append(u.sent, req.MaxTokens)
	b, ok := u.budget[route.Provider]
	if !ok || (req.MaxTokens > 0 && req.MaxTokens <= b) {
		return nil
	}
	e := arbitererrors.NewUpstreamError(route.Provider, http.StatusPaymentRequired, "can only afford", nil)
	e.AffordableTokens = b
	return e
}

func (u *affordUpstream) Send(ctx context.Context, route types.Route, req *types.NormalizedRequest) (*types.NormalizedResponse, error) {
	if err := u.check(route, req); err != nil {
		return nil, err
	}
	return &types.NormalizedResponse{Model: route.Model}, nil
}

func (u *affordUpstream) SendStream(ctx context.Context, route types.Route, req *types.NormalizedRequest) (<-chan *types.NormalizedStreamEvent, <-chan error, error) {
	if err := u.check(route, req); err != nil {
		return nil, nil, err
	}
	ch := make(chan *types.NormalizedStreamEvent)
	close(ch)
	errCh := make(chan error, 1)
	errCh <- nil
	return ch, errCh, nil
}

func newAffordPipeline(u *affordUpstream, fallbacks []string) *Pipeline {
	return NewPipeline(nil, nil, nil, nil, &fakeRouter{}, u, testProviders(), fallbacks, nil, nil, fakeLogger{}, 0, nil, nil, nil, nil, nil)
}

func TestCanOnlyAffordRetriesOnceWithLowerCap(t *testing.T) {
	for _, stream := range []bool{false, true} {
		u := &affordUpstream{budget: map[string]int{"primary": 127802}}
		p := newAffordPipeline(u, []string{"fallback1"})
		route := types.Route{Provider: "primary", Model: "m-primary", Config: testProviders()["primary"]}
		req := &types.NormalizedRequest{MaxTokens: 200000, Stream: stream}

		_, _, _, served, err := p.tryUpstream(context.Background(), route, req)
		if err != nil {
			t.Fatalf("stream=%v: unexpected error %v", stream, err)
		}
		if served.Provider != "primary" {
			t.Errorf("stream=%v: served by %q, want the same route", stream, served.Provider)
		}
		want := []int{200000, 127802 * 95 / 100}
		if len(u.sent) != 2 || u.sent[0] != want[0] || u.sent[1] != want[1] {
			t.Errorf("stream=%v: max_tokens per attempt = %v, want %v", stream, u.sent, want)
		}
		if req.MaxTokens != 200000 {
			t.Errorf("stream=%v: caller's MaxTokens = %d after return, want it restored", stream, req.MaxTokens)
		}
	}
}

// With no cap at all (the client sent none, the catalog has none), the upstream
// assumed the model's maximum; the retry sets one.
func TestCanOnlyAffordSetsCapWhenNoneWasSent(t *testing.T) {
	u := &affordUpstream{budget: map[string]int{"primary": 50000}}
	p := newAffordPipeline(u, nil)
	route := types.Route{Provider: "primary", Model: "m-primary", Config: testProviders()["primary"]}
	if _, _, _, _, err := p.tryUpstream(context.Background(), route, &types.NormalizedRequest{}); err != nil {
		t.Fatalf("unexpected error %v", err)
	}
	if len(u.sent) != 2 || u.sent[1] != 47500 {
		t.Errorf("max_tokens per attempt = %v, want [0 47500]", u.sent)
	}
}

// A budget below the floor is not worth a retry: a routed request falls back,
// an explicit one gets the 402.
func TestCanOnlyAffordBelowFloor(t *testing.T) {
	u := &affordUpstream{budget: map[string]int{"primary": 500}}
	p := newAffordPipeline(u, []string{"fallback1"})
	route := types.Route{Provider: "primary", Model: "m-primary", Config: testProviders()["primary"]}
	_, _, _, served, err := p.tryUpstream(context.Background(), route, &types.NormalizedRequest{MaxTokens: 8000})
	if err != nil || served.Provider != "fallback1" {
		t.Fatalf("served=%q err=%v, want fallback1", served.Provider, err)
	}
	if len(u.calls) != 2 || u.calls[0] != "primary" {
		t.Errorf("calls = %v, want [primary fallback1] (no shrink retry)", u.calls)
	}

	u = &affordUpstream{budget: map[string]int{"primary": 500}}
	p = newAffordPipeline(u, []string{"fallback1"})
	route.ExplicitModel = true
	_, _, _, _, err = p.tryUpstream(context.Background(), route, &types.NormalizedRequest{MaxTokens: 8000})
	var ue *arbitererrors.UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("err = %v, want the 402", err)
	}
	if len(u.calls) != 1 {
		t.Errorf("calls = %v, want only primary", u.calls)
	}
}

// The retry happens once: if the upstream refuses again, it is not chased down.
func TestCanOnlyAffordRetriesOnlyOnce(t *testing.T) {
	refuse := &alwaysAffordRefusal{n: 100000}
	p := NewPipeline(nil, nil, nil, nil, &fakeRouter{}, refuse, testProviders(), nil, nil, nil, fakeLogger{}, 0, nil, nil, nil, nil, nil)
	route := types.Route{Provider: "primary", Model: "m-primary", Config: testProviders()["primary"], ExplicitModel: true}
	if _, _, _, _, err := p.tryUpstream(context.Background(), route, &types.NormalizedRequest{MaxTokens: 200000}); err == nil {
		t.Fatal("expected the 402 after the one retry")
	}
	if refuse.calls != 2 {
		t.Errorf("upstream contacted %d times, want 2", refuse.calls)
	}
}

// A stated budget at or above the current cap cannot help; no retry.
func TestCanOnlyAffordNeverRaisesCap(t *testing.T) {
	refuse := &alwaysAffordRefusal{n: 300000}
	p := NewPipeline(nil, nil, nil, nil, &fakeRouter{}, refuse, testProviders(), nil, nil, nil, fakeLogger{}, 0, nil, nil, nil, nil, nil)
	route := types.Route{Provider: "primary", Model: "m-primary", Config: testProviders()["primary"], ExplicitModel: true}
	_, _, _, _, _ = p.tryUpstream(context.Background(), route, &types.NormalizedRequest{MaxTokens: 4096})
	if refuse.calls != 1 {
		t.Errorf("upstream contacted %d times, want 1", refuse.calls)
	}
}

type alwaysAffordRefusal struct {
	n     int
	calls int
}

func (u *alwaysAffordRefusal) err(route types.Route) error {
	u.calls++
	e := arbitererrors.NewUpstreamError(route.Provider, http.StatusPaymentRequired, "can only afford", nil)
	e.AffordableTokens = u.n
	return e
}

func (u *alwaysAffordRefusal) Send(ctx context.Context, route types.Route, req *types.NormalizedRequest) (*types.NormalizedResponse, error) {
	return nil, u.err(route)
}

func (u *alwaysAffordRefusal) SendStream(ctx context.Context, route types.Route, req *types.NormalizedRequest) (<-chan *types.NormalizedStreamEvent, <-chan error, error) {
	return nil, nil, u.err(route)
}
