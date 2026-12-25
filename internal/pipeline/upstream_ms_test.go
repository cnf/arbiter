package pipeline

import (
	"context"
	"testing"
	"time"

	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// slowUpstream takes delay[provider] per call, failing for the providers in
// fail.
type slowUpstream struct {
	delay map[string]time.Duration
	fail  map[string]bool
}

func (u *slowUpstream) Send(_ context.Context, r types.Route, _ *types.NormalizedRequest) (*types.NormalizedResponse, error) {
	time.Sleep(u.delay[r.Provider])
	if u.fail[r.Provider] {
		return nil, arbitererrors.NewUpstreamError(r.Provider, 503, "down", nil)
	}
	return &types.NormalizedResponse{}, nil
}

func (u *slowUpstream) SendStream(context.Context, types.Route, *types.NormalizedRequest) (<-chan *types.NormalizedStreamEvent, <-chan error, error) {
	panic("not streamed")
}

// A non-streamed call records its time at the provider that answered (#146):
// a slow failed attempt before the fallback is in latency_ms, not in it.
func TestNonStreamedRecordsUpstreamTime(t *testing.T) {
	w := &capturingWriter{}
	u := &slowUpstream{
		delay: map[string]time.Duration{"primary": 200 * time.Millisecond, "fallback1": 30 * time.Millisecond},
		fail:  map[string]bool{"primary": true},
	}
	p := NewPipeline(
		nil, fakeNormalizer{}, fakeDenormalizer{},
		nil, &fakeRouter{route: types.Route{Provider: "primary", Model: "m-primary", Config: testProviders()["primary"]}}, u, testProviders(), []string{"fallback1"}, nil, nil,
		fakeLogger{}, time.Minute, nil, w, nil, nil, nil)
	if _, err := p.Execute(context.Background(), []byte("hi"), "openai", "t1", ""); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	ev, ok := waitForEvent(w)
	if !ok {
		t.Fatal("not recorded")
	}
	if ev.Provider != "fallback1" || ev.UpstreamMs < 30 || ev.UpstreamMs >= 200 {
		t.Errorf("%s upstream_ms = %d, want the fallback's own time (>= 30, < 200)", ev.Provider, ev.UpstreamMs)
	}
	if ev.LatencyMs < 230 {
		t.Errorf("latency_ms = %d, want the whole request (>= 230)", ev.LatencyMs)
	}
}
