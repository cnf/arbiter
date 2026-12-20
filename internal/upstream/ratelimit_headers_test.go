package upstream

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/cnf/arbiter/internal/translator"
	"github.com/cnf/arbiter/pkg/types"
)

type observed struct {
	provider string
	status   int
	headers  map[string]string
}

func observingClient() (*HTTPClient, func() []observed) {
	var mu sync.Mutex
	var got []observed
	c := NewHTTPClient(translator.NewDefaultTranslator())
	c.SetRateLimitHeaderObserver(func(_ context.Context, provider string, status int, h map[string]string) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, observed{provider, status, h})
	})
	return c, func() []observed { mu.Lock(); defer mu.Unlock(); return append([]observed(nil), got...) }
}

// #90 groundwork: quota headers on an ordinary 200 — streamed and not — reach
// the observer, lower-cased, and nothing but rate-limit headers does.
func TestRateLimitHeadersAreObservedOnSuccess(t *testing.T) {
	sse := sseServer(t, 1, 0)
	defer sse.Close()
	withQuota := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Anthropic-Ratelimit-Unified-5h-Utilization", "0.42")
		w.Header().Set("Anthropic-Ratelimit-Unified-5h-Reset", "1787296800")
		w.Header().Set("Set-Cookie", "session=secret")
		sse.Config.Handler.ServeHTTP(w, r)
	}))
	defer withQuota.Close()

	c, got := observingClient()
	ch, errCh, err := c.SendStream(context.Background(), streamRoute(withQuota.URL, 0), &types.NormalizedRequest{Stream: true})
	if err != nil {
		t.Fatalf("SendStream: %v", err)
	}
	for range ch {
	}
	if err := <-errCh; err != nil {
		t.Fatalf("stream: %v", err)
	}
	if _, err := c.Send(context.Background(), streamRoute(withQuota.URL, 0), &types.NormalizedRequest{}); err == nil {
		// The SSE body is not a JSON completion, so Send fails to decode —
		// the headers were still observed before that, which is the point.
		t.Log("Send unexpectedly decoded the SSE body")
	}

	obs := got()
	if len(obs) != 2 {
		t.Fatalf("observed %d responses, want 2 (stream + non-stream)", len(obs))
	}
	for _, o := range obs {
		if o.provider != "test" || o.status != 200 {
			t.Errorf("observed provider %q status %d, want test/200", o.provider, o.status)
		}
		if o.headers["anthropic-ratelimit-unified-5h-utilization"] != "0.42" {
			t.Errorf("utilization header missing: %v", o.headers)
		}
		if _, leaked := o.headers["set-cookie"]; leaked || len(o.headers) != 2 {
			t.Errorf("observed non-rate-limit headers: %v", o.headers)
		}
	}
}

// A 429 carries its quota headers and Retry-After to the observer too, and a
// response with no rate-limit headers is not reported at all.
func TestRateLimitHeadersObservedOn429AndSilentWithout(t *testing.T) {
	limited := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "120")
		w.Header().Set("anthropic-ratelimit-unified-5h-status", "rejected")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer limited.Close()
	plain := sseServer(t, 1, 0)
	defer plain.Close()

	c, got := observingClient()
	_, _, _ = c.SendStream(context.Background(), streamRoute(limited.URL, 0), &types.NormalizedRequest{Stream: true})
	ch, errCh, err := c.SendStream(context.Background(), streamRoute(plain.URL, 0), &types.NormalizedRequest{Stream: true})
	if err != nil {
		t.Fatalf("SendStream: %v", err)
	}
	for range ch {
	}
	if err := <-errCh; err != nil {
		t.Logf("stream read ended with %v", err)
	}

	obs := got()
	if len(obs) != 1 {
		t.Fatalf("observed %d responses, want 1 (the 429 only)", len(obs))
	}
	if obs[0].status != 429 || obs[0].headers["retry-after"] != "120" || obs[0].headers["anthropic-ratelimit-unified-5h-status"] != "rejected" {
		t.Errorf("429 observation = %+v", obs[0])
	}
}
