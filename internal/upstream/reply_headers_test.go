package upstream

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cnf/arbiter/internal/translator"
	"github.com/cnf/arbiter/pkg/types"
)

// #117: every reply the client gets back — streamed, non-streamed, and an
// error status — lands in the ctx slot with its full header set, credentials
// redacted.
func TestReplyHeadersCapturedOnEveryResponse(t *testing.T) {
	sse := sseServer(t, 1, 0)
	defer sse.Close()
	withHeaders := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Request-Id", "req_123")
		w.Header().Set("Set-Cookie", "session=secret")
		sse.Config.Handler.ServeHTTP(w, r)
	}))
	defer withHeaders.Close()
	limited := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer limited.Close()

	c := NewHTTPClient(translator.NewDefaultTranslator())

	t.Run("stream", func(t *testing.T) {
		ctx, rh := WithReplyHeaders(context.Background())
		ch, errCh, err := c.SendStream(ctx, streamRoute(withHeaders.URL, 0), &types.NormalizedRequest{Stream: true})
		if err != nil {
			t.Fatalf("SendStream: %v", err)
		}
		for range ch {
		}
		if err := <-errCh; err != nil {
			t.Fatalf("stream: %v", err)
		}
		got := rh.Get()
		if got["Request-Id"] != "req_123" || got["Content-Type"] != "text/event-stream" {
			t.Errorf("reply headers = %v, want Request-Id and Content-Type", got)
		}
		if got["Set-Cookie"] != "[REDACTED]" {
			t.Errorf("Set-Cookie = %q, want [REDACTED]", got["Set-Cookie"])
		}
	})

	t.Run("non-stream", func(t *testing.T) {
		ctx, rh := WithReplyHeaders(context.Background())
		// The SSE body does not decode as a completion; the headers were
		// captured before that, which is what is under test.
		_, _ = c.Send(ctx, streamRoute(withHeaders.URL, 0), &types.NormalizedRequest{})
		if rh.Get()["Request-Id"] != "req_123" {
			t.Errorf("reply headers = %v, want Request-Id", rh.Get())
		}
	})

	t.Run("error status", func(t *testing.T) {
		ctx, rh := WithReplyHeaders(context.Background())
		if _, _, err := c.SendStream(ctx, streamRoute(limited.URL, 0), &types.NormalizedRequest{Stream: true}); err == nil {
			t.Fatal("SendStream to a 429 succeeded")
		}
		if rh.Get()["Retry-After"] != "120" {
			t.Errorf("reply headers = %v, want Retry-After", rh.Get())
		}
	})

	t.Run("no slot", func(t *testing.T) {
		// A ctx without a slot (a classifier call made outside Execute) must
		// not panic.
		_, _ = c.Send(context.Background(), streamRoute(withHeaders.URL, 0), &types.NormalizedRequest{})
	})
}
