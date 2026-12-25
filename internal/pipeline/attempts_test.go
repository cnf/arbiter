package pipeline

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/internal/upstream"
	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// attemptsPipeline routes to a "primary" with one group sibling, "fallback1",
// and one global fallback, "fallback2".
func attemptsPipeline(u *fakeUpstream, stream bool) (*Pipeline, *capturingWriter) {
	w := &capturingWriter{}
	prov := testProviders()
	primary := prov["primary"]
	primary.RetryMax = 1
	route := types.Route{Provider: "primary", Model: "m-primary", Config: primary, Rationale: "chosen", Source: "rule",
		Fallbacks: []types.Route{{Provider: "fallback1", Model: "m-sibling", Config: prov["fallback1"], Rationale: "sibling", Source: "fallback"}}}
	if stream {
		return NewPipeline(nil, streamingNormalizer{}, fakeDenormalizer{}, nil, &fakeRouter{route: route}, u, prov,
			[]string{"fallback2"}, nil, nil, fakeLogger{}, time.Minute, nil, w, nil, nil, nil), w
	}
	return NewPipeline(nil, fakeNormalizer{}, fakeDenormalizer{}, nil, &fakeRouter{route: route}, u, prov,
		[]string{"fallback2"}, nil, nil, fakeLogger{}, time.Minute, nil, w, nil, nil, nil), w
}

func down(provider string, status int) error {
	return arbitererrors.NewUpstreamError(provider, status, "down", nil)
}

// When every candidate fails, the row names the pair called last, not the
// last provider with the first model (#145): that pair may never have been
// called, and the fastest ranking would count a failure against it.
func TestFailedRequestNamesThePairCalledLast(t *testing.T) {
	for _, stream := range []bool{false, true} {
		errs := map[string]error{"primary": down("primary", 503), "fallback1": down("fallback1", 429), "fallback2": down("fallback2", 500)}
		p, w := attemptsPipeline(&fakeUpstream{sendErr: errs, streamErr: errs}, stream)
		if _, err := p.Execute(context.Background(), []byte("hi"), "openai", "t", ""); err == nil {
			t.Fatal("want an error")
		}
		ev, ok := waitForEvent(w)
		if !ok {
			t.Fatal("not recorded")
		}
		if ev.Provider != "fallback2" || ev.Model != "m-fallback2" || ev.StatusCode != 500 || ev.RouteSource != "fallback" || ev.ErrorOrigin != "" {
			t.Errorf("stream=%v: recorded %s/%s %d source %q origin %q, want fallback2/m-fallback2 500 fallback, no origin",
				stream, ev.Provider, ev.Model, ev.StatusCode, ev.RouteSource, ev.ErrorOrigin)
		}
		if got := trailOf(ev); got != "primary/m-primary 503, fallback1/m-sibling 429" {
			t.Errorf("stream=%v: failed attempts = %q; the one called last is on the row itself", stream, got)
		}
	}
}

// With every candidate in cooldown nothing was called: the row names the
// chosen route and says the refusal is Arbiter's own.
func TestFailedRequestWithNothingCalledIsArbiters(t *testing.T) {
	u := &fakeUpstream{}
	p, w := attemptsPipeline(u, false)
	for _, n := range []string{"primary", "fallback1", "fallback2"} {
		p.markCooldown(n, time.Now().Add(time.Minute))
	}
	if _, err := p.Execute(context.Background(), []byte("hi"), "openai", "t", ""); err == nil {
		t.Fatal("want an error")
	}
	ev, ok := waitForEvent(w)
	if !ok || len(u.calls) != 0 {
		t.Fatalf("recorded %v, calls %v; want a row and no calls", ok, u.calls)
	}
	if ev.Provider != "primary" || ev.Model != "m-primary" || ev.StatusCode != 429 || ev.ErrorOrigin != "arbiter" {
		t.Errorf("recorded %s/%s %d origin %q, want primary/m-primary 429 arbiter", ev.Provider, ev.Model, ev.StatusCode, ev.ErrorOrigin)
	}
}

// The same for the endpoints with their own candidate loop.
func TestFailedEmbeddingsNamesThePairCalledLast(t *testing.T) {
	p, fe, w := newEmbedPipeline(t, nil, nil, nil)
	fe.errs = map[string]error{"a-openai": down("a-openai", 503), "b-router": down("b-router", 503)}
	if _, err := p.ExecuteEmbeddings(context.Background(), embedBody("text-embedding-3-small"), "t"); err == nil {
		t.Fatal("want an error")
	}
	ev, _ := w.last()
	if ev.Provider != "b-router" || ev.Model != "openai/text-embedding-3-small" {
		t.Errorf("recorded %s/%s, want b-router/openai/text-embedding-3-small", ev.Provider, ev.Model)
	}
}

func trailOf(ev store.Event) string {
	var out []string
	for _, a := range ev.FailedAttempts {
		t := fmt.Sprintf("%s/%s %d", a.Provider, a.Model, a.StatusCode)
		if a.TooLong {
			t += " too long"
		}
		out = append(out, t)
	}
	return strings.Join(out, ", ")
}

// A request another provider answered keeps the ones that failed before it
// (#145): once each, although primary was retried.
func TestServedRequestKeepsFailedAttempts(t *testing.T) {
	for _, stream := range []bool{false, true} {
		overflow := arbitererrors.NewUpstreamError("fallback1", 400, "prompt too long", nil)
		overflow.ContextOverflow = true
		errs := map[string]error{"primary": down("primary", 503), "fallback1": overflow}
		u := &fakeUpstream{sendErr: errs, streamErr: errs, resp: &types.NormalizedResponse{}}
		p, w := attemptsPipeline(u, stream)
		out, err := p.Execute(context.Background(), []byte("hi"), "openai", "t", "")
		if err != nil {
			t.Fatal(err)
		}
		if s, ok := out.(*upstream.StreamResponse); ok {
			for range s.EventChan {
			}
		}
		ev, ok := waitForEvent(w)
		if !ok {
			t.Fatal("not recorded")
		}
		if len(u.calls) != 4 || ev.Provider != "fallback2" || ev.StatusCode != 200 {
			t.Fatalf("stream=%v: calls %v, served by %s %d; want primary twice, then both fallbacks", stream, u.calls, ev.Provider, ev.StatusCode)
		}
		if got := trailOf(ev); got != "primary/m-primary 503, fallback1/m-sibling 400 too long" {
			t.Errorf("stream=%v: failed attempts = %q", stream, got)
		}
	}
}

// flakyUpstream fails its first call and answers after that.
type flakyUpstream struct {
	fakeUpstream
	n int
}

func (u *flakyUpstream) Send(ctx context.Context, r types.Route, req *types.NormalizedRequest) (*types.NormalizedResponse, error) {
	if u.n++; u.n == 1 {
		return nil, down(r.Provider, 503)
	}
	return &types.NormalizedResponse{}, nil
}

// A model that answered on a retry has not failed the request.
func TestAnsweredRetryIsNoFailedAttempt(t *testing.T) {
	u := &flakyUpstream{}
	p, w := attemptsPipeline(&u.fakeUpstream, false)
	p.upstream = u
	if _, err := p.Execute(context.Background(), []byte("hi"), "openai", "t", ""); err != nil {
		t.Fatal(err)
	}
	ev, ok := waitForEvent(w)
	if !ok || u.n != 2 || ev.Provider != "primary" || len(ev.FailedAttempts) != 0 {
		t.Errorf("recorded %v after %d calls: %s, failed attempts %q; want primary with none", ok, u.n, ev.Provider, trailOf(ev))
	}
}

func TestServedEmbeddingsKeepsFailedAttempts(t *testing.T) {
	p, fe, w := newEmbedPipeline(t, nil, nil, nil)
	fe.errs = map[string]error{"a-openai": down("a-openai", 503)}
	if _, err := p.ExecuteEmbeddings(context.Background(), embedBody("text-embedding-3-small"), "t"); err != nil {
		t.Fatal(err)
	}
	ev, _ := w.last()
	if got := trailOf(ev); ev.Provider != "b-router" || got != "a-openai/text-embedding-3-small 503" {
		t.Errorf("served by %s, failed attempts %q", ev.Provider, got)
	}
}
