package pipeline

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// upstreamInFlight402 is OpenRouter's 402 in_flight_budget_exhausted as the
// upstream client reports it (#96): status kept, marked Transient, wait set.
func upstreamInFlight402(provider string, retryAfter time.Duration) error {
	e := arbitererrors.NewUpstreamError(provider, http.StatusPaymentRequired, "in_flight_budget_exhausted", nil)
	e.Transient = true
	e.RetryAfter = retryAfter
	return e
}

// A transient 402 on a routed request cools the provider down and falls back,
// exactly like a 429.
func TestTransient402FallsBackAndRecordsCooldown(t *testing.T) {
	fu := &fakeUpstream{
		sendErr: map[string]error{"primary": upstreamInFlight402("primary", 2*time.Minute)},
		resp:    &types.NormalizedResponse{},
	}
	providers := testProviders()
	p := NewPipeline(nil, nil, nil, nil, &fakeRouter{}, fu, providers, []string{"fallback1"}, nil, nil, fakeLogger{}, 0, nil, nil, nil, nil, nil)

	route := types.Route{Provider: "primary", Model: "m-primary", Config: providers["primary"]}
	_, _, _, served, err := p.tryUpstream(context.Background(), route, &types.NormalizedRequest{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if served.Provider != "fallback1" {
		t.Errorf("served by %q, want fallback1", served.Provider)
	}
	until, cooling := p.onCooldown("primary")
	if !cooling {
		t.Fatal("no cooldown recorded for a transient 402")
	}
	if d := time.Until(until); d < 110*time.Second || d > 2*time.Minute {
		t.Errorf("cooldown %v, want ~2m from the upstream's Retry-After", d)
	}
}

// A plain 402 (no transient reason) still fails fast: no fallback, no cooldown.
func TestPlain402StillFailsFast(t *testing.T) {
	fu := &fakeUpstream{
		sendErr: map[string]error{"primary": arbitererrors.NewUpstreamError("primary", http.StatusPaymentRequired, "no credits", nil)},
		resp:    &types.NormalizedResponse{},
	}
	providers := testProviders()
	p := NewPipeline(nil, nil, nil, nil, &fakeRouter{}, fu, providers, []string{"fallback1"}, nil, nil, fakeLogger{}, 0, nil, nil, nil, nil, nil)

	route := types.Route{Provider: "primary", Model: "m-primary", Config: providers["primary"]}
	if _, _, _, _, err := p.tryUpstream(context.Background(), route, &types.NormalizedRequest{}); err == nil {
		t.Fatal("expected the 402 to surface")
	}
	if len(fu.calls) != 1 {
		t.Errorf("calls = %v, want only primary", fu.calls)
	}
	if _, cooling := p.onCooldown("primary"); cooling {
		t.Error("a plain 402 recorded a cooldown")
	}
}

// An explicit model is retried, not substituted; once attempts run out the
// error goes back, and it is reported (and recorded) as a 429.
func TestTransient402OnExplicitModelIsNotSubstituted(t *testing.T) {
	fu := &fakeUpstream{
		sendErr: map[string]error{"primary": upstreamInFlight402("primary", time.Minute)},
		resp:    &types.NormalizedResponse{},
	}
	providers := testProviders()
	p := NewPipeline(nil, nil, nil, nil, &fakeRouter{}, fu, providers, []string{"fallback1"}, nil, nil, fakeLogger{}, 0, nil, nil, nil, nil, nil)

	route := types.Route{Provider: "primary", Model: "m-primary", Config: providers["primary"], ExplicitModel: true}
	_, _, _, _, err := p.tryUpstream(context.Background(), route, &types.NormalizedRequest{})
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, c := range fu.calls {
		if c != "primary" {
			t.Fatalf("calls = %v, an explicit model must not fall back", fu.calls)
		}
	}
	var ue *arbitererrors.UpstreamError
	if !errors.As(err, &ue) || ue.RetryAfter != time.Minute {
		t.Errorf("error = %v, want the transient error carrying its 1m wait", err)
	}
	if got := arbitererrors.StatusFor(err); got != http.StatusTooManyRequests {
		t.Errorf("StatusFor = %d, want 429 for the client", got)
	}
	if got := upstreamFailureStatus(err); got != http.StatusTooManyRequests {
		t.Errorf("recorded status = %d, want 429 to match what the client got", got)
	}
}
