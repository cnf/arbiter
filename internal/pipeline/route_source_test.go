package pipeline

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/cnf/arbiter/pkg/types"
)

// #112 phase 2: every recorded client row says what decided its route as a
// field, and a pin hit points back at the turn that recorded the pin and the
// reason that turn went where it did — the pin's own rationale only says
// "session affinity pin".
func TestRouteSourceAndPinOriginRecorded(t *testing.T) {
	route := primaryRoute()
	route.Rationale = `policy router "p": domain="code" -> provider "primary"`
	route.Source = "rule"
	rr := &recordingRouter{route: route}
	fu := &fakeUpstream{resp: &types.NormalizedResponse{}}
	w := &capturingWriter{}
	p := NewPipeline(
		nil, fakeNormalizer{model: "auto"}, fakeDenormalizer{},
		nil, rr, fu, testProviders(), nil, nil, nil,
		fakeLogger{}, time.Minute, affinityTestResolver(), w, nil, nil, nil)

	msg := []byte("explain how the custom parser handles nesting")
	for _, trace := range []string{"t1", "t2", "t3"} {
		if _, err := p.Execute(context.Background(), msg, "openai", trace, ""); err != nil {
			t.Fatalf("%s: %v", trace, err)
		}
	}
	evs := w.snapshot()
	if len(evs) != 3 {
		t.Fatalf("recorded %d events, want 3", len(evs))
	}

	if evs[0].RouteSource != "rule" || evs[0].PinOriginJSON != "" {
		t.Errorf("turn 1: source %q origin %q, want rule and no origin", evs[0].RouteSource, evs[0].PinOriginJSON)
	}
	// Turns 2 and 3 are pin hits; both point at turn 1, not at each other —
	// the origin is the turn that set the pin, frozen for its life.
	for i, ev := range evs[1:] {
		if ev.RouteSource != "pin" {
			t.Errorf("turn %d: source %q, want pin", i+2, ev.RouteSource)
		}
		var o types.PinOrigin
		if err := json.Unmarshal([]byte(ev.PinOriginJSON), &o); err != nil {
			t.Fatalf("turn %d: origin %q: %v", i+2, ev.PinOriginJSON, err)
		}
		if o.TraceID != "t1" || o.Source != "rule" || o.Rationale != route.Rationale {
			t.Errorf("turn %d: origin = %+v, want turn t1's rule and rationale", i+2, o)
		}
	}
}

// A pin recorded before origins were kept restores none, and the pin still
// routes.
func TestPinWithoutOriginStillRoutes(t *testing.T) {
	ctx := context.Background()
	pinner := newFakePinner()
	newAffinityStore(pinner).pin(ctx, "s", "ph", "auto", "", "primary", "m", time.Hour)
	pin, ok := newAffinityStore(pinner).getPin(ctx, "s", "ph", "auto")
	if !ok || pin.Origin != nil {
		t.Fatalf("pin = %+v ok=%v, want a hit with no origin", pin, ok)
	}
	if decodeOrigin(`{"source":"rule"}`) != nil || decodeOrigin("not json") != nil {
		t.Error("an origin without a trace id, or unreadable, must restore as none")
	}
}
