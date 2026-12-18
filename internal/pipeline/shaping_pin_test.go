package pipeline

import (
	"context"
	"testing"
	"time"

	"github.com/cnf/arbiter/pkg/types"
)

// #88 phase 3: the shaping decided on a family's first turn is frozen on the
// pin. A pin hit skips the router, so without this turn 2+ would go out with
// the client's own effort — the value changing mid-conversation, which is
// what invalidates a prompt cache.
func TestPinnedTurnKeepsFirstTurnShaping(t *testing.T) {
	low := &types.ReasoningShaping{Effort: types.ShapeKnob{Set: true, Value: "low", Rule: `router "p" rule 0`}}
	route := primaryRoute()
	route.Shaping = low
	rr := &recordingRouter{route: route}
	fu := &fakeUpstream{resp: &types.NormalizedResponse{}}
	p := newAffinityPipeline(rr, fu, fakeNormalizer{model: "auto"}, nil, time.Minute)

	for i, trace := range []string{"t1", "t2"} {
		if _, err := p.Execute(context.Background(), []byte("x"), "openai", trace, "chat-1"); err != nil {
			t.Fatalf("turn %d: %v", i+1, err)
		}
	}
	if rr.calls != 1 {
		t.Fatalf("routing calls = %d, want 1 (turn 2 must be a pin hit)", rr.calls)
	}
	for i, s := range fu.shapings {
		if s == nil || s.Effort.Value != "low" {
			t.Errorf("turn %d shaping = %+v, want effort low", i+1, s)
		}
	}
}

// The frozen shaping must survive a reload/restart, i.e. a fresh affinity
// cache reading the pin back from the store.
func TestPinShapingSurvivesRebuild(t *testing.T) {
	ctx := context.Background()
	pinner := newFakePinner()
	want := &types.ReasoningShaping{
		Effort:   types.ShapeKnob{Set: true, Value: "low", Rule: "r0"},
		Thinking: types.ShapeKnob{Set: true, Rule: "r1"}, // clear
	}
	newAffinityStore(pinner).pinShaped(ctx, "s", "ph", "auto", "", want, nil, "primary", "m", time.Hour)

	pin, ok := newAffinityStore(pinner).getPin(ctx, "s", "ph", "auto")
	if !ok {
		t.Fatal("pin lost across rebuild")
	}
	got := pin.Shaping
	if got == nil || *got != *want {
		t.Fatalf("shaping = %+v, want %+v", got, want)
	}
}
