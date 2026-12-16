package upstream

import (
	"context"
	"net/http"
	"testing"

	"github.com/cnf/arbiter/internal/translator"
	"github.com/cnf/arbiter/pkg/types"
)

// send_session_id forwards the request's session key as X-Session-Id
// (OpenRouter sticky routing), on every send path, and wins over a static
// `headers:` value — a fixed id would put every conversation in one slot.
func TestSendSessionIDForwardsSessionKey(t *testing.T) {
	const sessionID = "test-session-0001"
	c := NewHTTPClient(translator.NewDefaultTranslator())

	t.Run("openai non-streaming", func(t *testing.T) {
		var seen http.Header
		var path string
		var body []byte
		srv := wireCaptureServer(t, &seen, &path, &body, openaiOKBody)
		defer srv.Close()

		route := testWireRoute("openai", srv.URL)
		route.Config.SendSessionID = true
		route.Config.Headers = map[string]string{"X-Session-Id": "static"}
		req := testWireRequest()
		req.UpstreamSessionID = sessionID
		if _, err := c.Send(context.Background(), route, req); err != nil {
			t.Fatalf("Send: %v", err)
		}
		if got := seen.Get("X-Session-Id"); got != sessionID {
			t.Errorf("X-Session-Id = %q, want %q", got, sessionID)
		}
	})

	t.Run("streaming", func(t *testing.T) {
		var seen http.Header
		var body []byte
		srv := anthropicCaptureServer(t, &seen, &body)
		defer srv.Close()

		route := anthropicRoute(srv.URL)
		route.Config.SendSessionID = true
		req := &types.NormalizedRequest{Model: "claude/claude-sonnet-5", MaxTokens: 16, UpstreamSessionID: sessionID}
		_, errCh, err := c.SendStream(context.Background(), route, req)
		if err != nil {
			t.Fatalf("SendStream: %v", err)
		}
		if err := <-errCh; err != nil {
			t.Logf("stream read ended with %v", err)
		}
		if got := seen.Get("X-Session-Id"); got != sessionID {
			t.Errorf("X-Session-Id = %q, want %q", got, sessionID)
		}
	})
}

// Off by default: a provider that did not opt in never receives the session
// key, and an opted-in provider with no key (too little content to derive
// one) gets no empty header.
func TestSendSessionIDOptIn(t *testing.T) {
	c := NewHTTPClient(translator.NewDefaultTranslator())
	cases := []struct {
		name  string
		optIn bool
		key   string
	}{
		{"not opted in", false, "some-session"},
		{"opted in, no key", true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var seen http.Header
			var path string
			var body []byte
			srv := wireCaptureServer(t, &seen, &path, &body, openaiOKBody)
			defer srv.Close()

			route := testWireRoute("openai", srv.URL)
			route.Config.SendSessionID = tc.optIn
			req := testWireRequest()
			req.UpstreamSessionID = tc.key
			if _, err := c.Send(context.Background(), route, req); err != nil {
				t.Fatalf("Send: %v", err)
			}
			if _, present := seen["X-Session-Id"]; present {
				t.Errorf("X-Session-Id = %q, want absent", seen.Get("X-Session-Id"))
			}
		})
	}
}
