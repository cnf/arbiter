package pipeline

import (
	"context"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/router"
	"github.com/cnf/arbiter/internal/upstream"
	"github.com/cnf/arbiter/pkg/types"
)

// #132: a routing rule or an alias can opt a request out of session pinning.
// The opt-out rides on types.Route.NoPin from routing to the pin write, and
// also suppresses the upstream session id.

// sessionIDUpstream is fakeUpstream that also records the upstream session id
// each call carried.
type sessionIDUpstream struct {
	*fakeUpstream
	sessionIDs []string
}

func (s *sessionIDUpstream) Send(ctx context.Context, route types.Route, req *types.NormalizedRequest) (*types.NormalizedResponse, error) {
	s.sessionIDs = append(s.sessionIDs, req.UpstreamSessionID)
	return s.fakeUpstream.Send(ctx, route, req)
}

func (s *sessionIDUpstream) SendStream(ctx context.Context, route types.Route, req *types.NormalizedRequest) (<-chan *types.NormalizedStreamEvent, <-chan error, error) {
	s.sessionIDs = append(s.sessionIDs, req.UpstreamSessionID)
	return s.fakeUpstream.SendStream(ctx, route, req)
}

func noPinResolver() *router.AliasResolver {
	return router.NewAliasResolver(map[string]router.Alias{
		"auto":      {Name: "auto", Force: map[string][]string{}},
		"auto-free": {Name: "auto-free", Force: map[string][]string{}, NoPin: true},
		"free":      {Name: "free", Type: "pinned", Provider: "primary", Model: "m-primary", NoPin: true},
	}, testProviders(), nil, nil)
}

func twoTurns(t *testing.T, p *Pipeline) {
	t.Helper()
	msg := []byte("explain how the custom parser handles nesting")
	for _, id := range []string{"t1", "t2"} {
		out, err := p.Execute(context.Background(), msg, "openai", id, "chat-1")
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		drainStream(out)
	}
}

// drainStream consumes a streaming result so its recording goroutine ends.
func drainStream(out interface{}) {
	if sr, ok := out.(*upstream.StreamResponse); ok {
		for range sr.EventChan {
		}
	}
}

func TestRuleNoPinNeverPins(t *testing.T) {
	for name, n := range map[string]interface {
		Detect([]byte) (string, error)
		ToNormalized([]byte, string) (*types.NormalizedRequest, error)
	}{
		"non-streaming": fakeNormalizer{model: "auto"},
		"streaming":     streamingNormalizer{model: "auto"},
	} {
		t.Run(name, func(t *testing.T) {
			route := primaryRoute()
			route.NoPin = true
			rr := &recordingRouter{route: route}
			fu := &sessionIDUpstream{fakeUpstream: &fakeUpstream{resp: &types.NormalizedResponse{}}}
			p := NewPipeline(nil, n, fakeDenormalizer{}, nil, rr, fu,
				testProviders(), nil, nil, nil, fakeLogger{}, time.Minute, noPinResolver(), nil, nil, nil, nil)
			twoTurns(t, p)
			if rr.calls != 2 {
				t.Fatalf("routing calls = %d, want 2 (a no_pin rule's route must never be pinned)", rr.calls)
			}
			for i, id := range fu.sessionIDs {
				if id != "" {
					t.Errorf("call %d sent upstream session id %q, want none for a no_pin route", i, id)
				}
			}
		})
	}
}

// The same pipeline without the flag pins and sends a session id: the
// opt-out is the only thing that changed.
func TestRouteWithoutNoPinStillPins(t *testing.T) {
	rr := &recordingRouter{route: primaryRoute()}
	fu := &sessionIDUpstream{fakeUpstream: &fakeUpstream{resp: &types.NormalizedResponse{}}}
	p := NewPipeline(nil, fakeNormalizer{model: "auto"}, fakeDenormalizer{}, nil, rr, fu,
		testProviders(), nil, nil, nil, fakeLogger{}, time.Minute, noPinResolver(), nil, nil, nil, nil)
	twoTurns(t, p)
	if rr.calls != 1 {
		t.Fatalf("routing calls = %d, want 1 (turn 2 served by the pin)", rr.calls)
	}
	if len(fu.sessionIDs) == 0 || fu.sessionIDs[0] != "chat-1" {
		t.Errorf("session ids = %q, want chat-1 sent", fu.sessionIDs)
	}
}

func TestForceAliasNoPinNeverPins(t *testing.T) {
	rr := &recordingRouter{route: primaryRoute()}
	fu := &sessionIDUpstream{fakeUpstream: &fakeUpstream{resp: &types.NormalizedResponse{}}}
	p := NewPipeline(nil, fakeNormalizer{model: "auto-free"}, fakeDenormalizer{}, nil, rr, fu,
		testProviders(), nil, nil, nil, fakeLogger{}, time.Minute, noPinResolver(), nil, nil, nil, nil)
	twoTurns(t, p)
	if rr.calls != 2 {
		t.Fatalf("routing calls = %d, want 2 (a no_pin force alias covers the rule its traffic matches)", rr.calls)
	}
	for i, id := range fu.sessionIDs {
		if id != "" {
			t.Errorf("call %d sent upstream session id %q, want none", i, id)
		}
	}
}

// A client naming a no_pin alias skips a pin the session already has (one
// written before the config said no_pin), because the opt-out is known before
// the pin lookup. It writes no new one either.
func TestPinnedAliasNoPinSkipsExistingPin(t *testing.T) {
	rr := &recordingRouter{route: primaryRoute()}
	fu := &sessionIDUpstream{fakeUpstream: &fakeUpstream{resp: &types.NormalizedResponse{}}}
	p := NewPipeline(nil, fakeNormalizer{model: "free"}, fakeDenormalizer{}, nil, rr, fu,
		testProviders(), nil, nil, nil, fakeLogger{}, time.Minute, noPinResolver(), nil, nil, nil, nil)
	ctx := context.Background()
	p.affinity.pin(ctx, "chat-1", PromptHash(""), "free", "", "fallback1", "m-fallback1", time.Hour)

	twoTurns(t, p)
	for i, prov := range fu.calls {
		if prov != "primary" {
			t.Errorf("call %d went to %q, want primary (the alias's target, not the stale pin)", i, prov)
		}
	}
	if pin, ok := p.affinity.pinned(ctx, "chat-1", PromptHash("")); !ok || pin.Provider != "fallback1" {
		t.Errorf("pin = %+v (ok %v), want the old pin untouched: a no_pin alias writes none", pin, ok)
	}
	for i, id := range fu.sessionIDs {
		if id != "" {
			t.Errorf("call %d sent upstream session id %q, want none", i, id)
		}
	}
}

// #132 phase 2, end to end: the request's label (here a force alias's
// request_kind; a classifier's label reaches the rules the same way) matches
// a no_pin-only rule, a later rule routes, and the session is never pinned.
// Another kind through the same rules still pins.
func TestNoPinOnlyRuleKeepsLabelledTrafficUnpinned(t *testing.T) {
	resolver := router.NewAliasResolver(map[string]router.Alias{
		"auto":     {Name: "auto", Force: map[string][]string{}},
		"subagent": {Name: "subagent", Force: map[string][]string{}, RequestKind: "subagent"},
	}, testProviders(), nil, nil)
	rules := []router.PolicyRule{
		{When: router.PolicyCondition{RequestKind: "subagent"}, NoPin: true},
		{Provider: "primary", Model: "m-primary"},
	}
	for model, wantPinned := range map[string]bool{"subagent": false, "auto": true} {
		t.Run(model, func(t *testing.T) {
			pr := router.NewPolicyRouter("p", rules, testProviders(), resolver, nil, nil)
			fu := &sessionIDUpstream{fakeUpstream: &fakeUpstream{resp: &types.NormalizedResponse{}}}
			p := NewPipeline(nil, fakeNormalizer{model: model}, fakeDenormalizer{}, nil, pr, fu,
				testProviders(), nil, nil, nil, fakeLogger{}, time.Minute, resolver, nil, nil, nil, nil)
			twoTurns(t, p)
			_, pinned := p.affinity.pinned(context.Background(), "chat-1", PromptHash(""))
			if pinned != wantPinned {
				t.Fatalf("pinned = %v, want %v", pinned, wantPinned)
			}
			if !wantPinned {
				for i, id := range fu.sessionIDs {
					if id != "" {
						t.Errorf("call %d sent upstream session id %q, want none", i, id)
					}
				}
			}
		})
	}
}
