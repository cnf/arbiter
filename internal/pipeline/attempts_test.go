package pipeline

import (
	"context"
	"testing"
	"time"

	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// attemptsPipeline routes to a "primary" with one group sibling, "fallback1",
// and one global fallback, "fallback2".
func attemptsPipeline(u *fakeUpstream, stream bool) (*Pipeline, *capturingWriter) {
	w := &capturingWriter{}
	prov := testProviders()
	route := types.Route{Provider: "primary", Model: "m-primary", Config: prov["primary"], Rationale: "chosen", Source: "rule",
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
