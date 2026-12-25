package upstream

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/translator"
	arbitererrors "github.com/cnf/arbiter/pkg/errors"
)

func TestTemperatureRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		want   bool
	}{
		"claude, as recorded": {400, "{\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",\"message\":\"`temperature` is deprecated for this model.\"}}", true},
		"claude, thinking":    {400, "{\"error\":{\"message\":\"`temperature` may only be set to 1 when thinking is enabled.\"}}", true},
		"openai parameter":    {400, `{"error":{"code":"unsupported_parameter","param":"temperature","message":"x"}}`, true},
		"openai value":        {400, `{"error":{"code":"unsupported_value","param":"temperature","message":"x"}}`, true},
		"out of range":        {400, `{"error":{"code":"decimal_above_max_value","param":"temperature","message":"x"}}`, false},
		"another field":       {400, `{"error":{"code":"unsupported_parameter","param":"max_tokens","message":"x"}}`, false},
		"numeric code":        {400, `{"error":{"code":400,"message":"bad"}}`, false},
		"server error":        {500, `{"error":{"code":"unsupported_value","param":"temperature"}}`, false},
	} {
		if got := temperatureRefused(arbitererrors.NewUpstreamError("p", tc.status, tc.body, nil)); got != tc.want {
			t.Errorf("%s: refused = %v, want %v", name, got, tc.want)
		}
	}
}

// A refused temperature costs one resend, once: later requests leave it out,
// until the reasoning setting changes or the memory expires.
func TestRefusedTemperatureIsLeftOut(t *testing.T) {
	for _, stream := range []bool{false, true} {
		var seen []interface{} // temperature of each request, nil when absent
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			var body map[string]interface{}
			_ = json.Unmarshal(b, &body)
			seen = append(seen, body["temperature"])
			if body["temperature"] != nil && body["reasoning_effort"] != "none" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"code":"unsupported_value","param":"temperature","message":"no"}}`))
				return
			}
			if stream {
				_, _ = w.Write([]byte("data: [DONE]\n\n"))
				return
			}
			_, _ = w.Write([]byte(openaiOKBody))
		}))
		c := NewHTTPClient(translator.NewDefaultTranslator())
		if c.temperature != sharedTemperatureRefusals {
			t.Error("clients do not share the refusals")
		}
		c.temperature = newTemperatureRefusals()
		counted := 0
		c.SetRequestCounter(func(string, string) { counted++ })
		route := testWireRoute("openai", srv.URL)
		zero := 0.0
		send := func(effort string) {
			req := testWireRequest()
			req.Temperature, req.OutputEffort = &zero, effort
			sendEither(t, c, route, req, stream)
			if req.Temperature == nil {
				t.Error("the caller's request was changed; a fallback would lose the temperature")
			}
		}

		send("medium") // refused, sent again
		send("medium") // known
		send("none")   // allowed, and an explicit 0 is sent
		for k := range c.temperature.until {
			c.temperature.until[k] = time.Now().Add(-time.Second)
		}
		send("medium") // expired: asked again

		if want := []interface{}{0.0, nil, nil, 0.0, 0.0, nil}; !reflect.DeepEqual(seen, want) {
			t.Errorf("stream=%v: temperatures sent = %v, want %v", stream, seen, want)
		}
		if counted != len(seen) {
			t.Errorf("stream=%v: counted %d of %d requests", stream, counted, len(seen))
		}
		srv.Close()
	}
}

// An explicit 0 survives every client format and every upstream format; a
// request without a temperature gains none.
func TestTemperatureZeroIsSent(t *testing.T) {
	bodies := map[string]string{
		"anthropic": `{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}]`,
		"openai":    `{"model":"m","messages":[{"role":"user","content":"hi"}]`,
		"responses": `{"model":"m","input":"hi"`,
	}
	replies := map[string]string{"anthropic": anthropicOKBody, "openai": openaiOKBody, "openai-responses": responsesOKBody}
	for format, body := range bodies {
		for wire, reply := range replies {
			for suffix, want := range map[string]interface{}{`,"temperature":0}`: 0.0, `}`: nil} {
				var seen http.Header
				var path string
				var sent []byte
				srv := wireCaptureServer(t, &seen, &path, &sent, reply)
				tr := translator.NewDefaultTranslator()
				req, err := tr.ToNormalized([]byte(body+suffix), format)
				if err != nil {
					t.Fatal(err)
				}
				c := NewHTTPClient(tr)
				c.temperature = newTemperatureRefusals()
				if _, err := c.Send(context.Background(), testWireRoute(wire, srv.URL), req); err != nil {
					t.Fatalf("%s to %s: %v", format, wire, err)
				}
				var got map[string]interface{}
				_ = json.Unmarshal(sent, &got)
				if got["temperature"] != want {
					t.Errorf("%s to %s: temperature = %v, want %v", format, wire, got["temperature"], want)
				}
				srv.Close()
			}
		}
	}
}
