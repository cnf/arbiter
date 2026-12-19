package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/cnf/arbiter/internal/translator"
	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

const embeddingsOKBody = `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1,-0.25]}],
	"model":"text-embedding-3-small","usage":{"prompt_tokens":7,"total_tokens":7}}`

// The embeddings call goes to endpoint + /embeddings with the provider's
// bearer auth and headers, sends the routed model, and relays every other
// field the client sent (provider extensions included) unchanged.
func TestEmbedWireRequestShape(t *testing.T) {
	for _, providerType := range []string{"openai", "ollama"} {
		t.Run(providerType, func(t *testing.T) {
			var seen http.Header
			var path string
			var body []byte
			srv := wireCaptureServer(t, &seen, &path, &body, embeddingsOKBody)
			defer srv.Close()

			c := NewHTTPClient(translator.NewDefaultTranslator())
			route := testWireRoute(providerType, srv.URL)
			route.Config.Headers = map[string]string{"X-Org": "acme"}
			req, err := types.ParseEmbeddingsRequest([]byte(`{"model":"my-alias","input":["a","b"],"dimensions":256,"input_type":"query"}`))
			if err != nil {
				t.Fatal(err)
			}

			resp, raw, err := c.Embed(context.Background(), route, req)
			if err != nil {
				t.Fatalf("Embed: %v", err)
			}
			if path != "/embeddings" {
				t.Errorf("path = %q, want /embeddings", path)
			}
			if got := seen.Get("Authorization"); got != "Bearer test-key" {
				t.Errorf("Authorization = %q", got)
			}
			if seen.Get("X-Org") != "acme" {
				t.Error("configured header not sent")
			}
			var sent map[string]interface{}
			if err := json.Unmarshal(body, &sent); err != nil {
				t.Fatal(err)
			}
			if sent["model"] != route.Model {
				t.Errorf("model sent = %v, want the routed %q", sent["model"], route.Model)
			}
			if sent["dimensions"] != float64(256) || sent["input_type"] != "query" {
				t.Errorf("client fields not relayed: %v", sent)
			}
			if resp.Usage.PromptTokens != 7 {
				t.Errorf("usage = %+v", resp.Usage)
			}
			if string(raw) != embeddingsOKBody {
				t.Error("raw reply not returned byte for byte")
			}
		})
	}
}

func TestEmbedRefusesAnthropicProvider(t *testing.T) {
	c := NewHTTPClient(translator.NewDefaultTranslator())
	req, _ := types.ParseEmbeddingsRequest([]byte(`{"model":"m","input":"x"}`))
	_, _, err := c.Embed(context.Background(), testWireRoute("anthropic", "http://unused.invalid"), req)
	if err == nil || !strings.Contains(err.Error(), "no embeddings endpoint") {
		t.Fatalf("err = %v, want no-embeddings-endpoint", err)
	}
}

// A 200 without data is not an answer.
func TestEmbedEmptyDataIsAnUpstreamError(t *testing.T) {
	var seen http.Header
	var path string
	var body []byte
	srv := wireCaptureServer(t, &seen, &path, &body, `{"object":"list","data":null,"usage":{"prompt_tokens":1}}`)
	defer srv.Close()
	c := NewHTTPClient(translator.NewDefaultTranslator())
	req, _ := types.ParseEmbeddingsRequest([]byte(`{"model":"m","input":"x"}`))
	_, _, err := c.Embed(context.Background(), testWireRoute("openai", srv.URL), req)
	var ue *arbitererrors.UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != http.StatusBadGateway {
		t.Fatalf("err = %v, want a 502 UpstreamError", err)
	}
}
