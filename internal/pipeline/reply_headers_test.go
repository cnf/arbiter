package pipeline

import (
	"context"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/translator"
	"github.com/cnf/arbiter/internal/upstream"
	"github.com/cnf/arbiter/pkg/types"
)

// replyHeaderUpstream wraps fakeUpstream and, like HTTPClient, writes each
// attempt's reply headers into the ctx slot before returning — tagged with
// the provider, so a test can tell which attempt's headers were recorded.
type replyHeaderUpstream struct{ fakeUpstream }

func (u *replyHeaderUpstream) Send(ctx context.Context, route types.Route, req *types.NormalizedRequest) (*types.NormalizedResponse, error) {
	upstream.ReplyHeadersFrom(ctx).Set(map[string]string{"X-From": route.Provider})
	return u.fakeUpstream.Send(ctx, route, req)
}

func (u *replyHeaderUpstream) SendStream(ctx context.Context, route types.Route, req *types.NormalizedRequest) (<-chan *types.NormalizedStreamEvent, <-chan error, error) {
	upstream.ReplyHeadersFrom(ctx).Set(map[string]string{"X-From": route.Provider})
	return u.fakeUpstream.SendStream(ctx, route, req)
}

// #117: the recorded reply headers are the deciding attempt's — the one that
// served the request after a fallback, never the failed attempt before it —
// on both the streaming and non-streaming paths; and a request whose every
// attempt failed records the last failure's reply.
func TestReplyHeadersRecordedForDecidingAttempt(t *testing.T) {
	route := types.Route{Provider: "primary", Model: "m-primary", Fallbacks: []types.Route{
		{Provider: "fallback1", Model: "m-fallback1", Config: testProviders()["fallback1"]},
	}, Config: testProviders()["primary"]}

	cases := []struct {
		name     string
		stream   bool
		failBoth bool
		want     string
	}{
		{"non-stream fallback", false, false, "fallback1"},
		{"stream fallback", true, false, "fallback1"},
		{"non-stream all failed", false, true, "fallback1"},
		{"stream all failed", true, true, "fallback1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up := &replyHeaderUpstream{fakeUpstream{
				resp:      &types.NormalizedResponse{},
				sendErr:   map[string]error{"primary": upstream429("primary", time.Minute)},
				streamErr: map[string]error{"primary": upstream429("primary", time.Minute)},
			}}
			if tc.failBoth {
				up.sendErr["fallback1"] = upstream429("fallback1", time.Minute)
				up.streamErr["fallback1"] = upstream429("fallback1", time.Minute)
			}
			n := fakeNormalizerFor(tc.stream)
			w := &capturingWriter{}
			p := NewPipeline(
				nil, n, fakeDenormalizer{},
				nil, &fakeRouter{route: route}, up, testProviders(), nil, nil, nil,
				fakeLogger{}, time.Minute, affinityTestResolver(), w, nil, nil, nil)

			out, _ := p.Execute(context.Background(), []byte("hello"), "openai", "t1", "")
			if sr, ok := out.(*upstream.StreamResponse); ok {
				for range sr.EventChan {
				}
			}
			ev, ok := waitForEvent(w)
			if !ok {
				t.Fatal("no event recorded")
			}
			if got := ev.ReplyHeaders["X-From"]; got != tc.want {
				t.Errorf("ReplyHeaders = %v, want X-From=%s (calls %v, status %d, err %q)", ev.ReplyHeaders, tc.want, up.calls, ev.StatusCode, ev.Error)
			}
		})
	}
}

func fakeNormalizerFor(stream bool) translator.Normalizer {
	if stream {
		return streamingNormalizer{model: "auto"}
	}
	return fakeNormalizer{model: "auto"}
}
