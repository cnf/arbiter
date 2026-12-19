package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// embeddingsPath is appended to an openai/ollama provider's endpoint root, the
// same way /chat/completions is for chat.
const embeddingsPath = "/embeddings"

// EmbeddingsClient sends an embeddings request (#127). Separate from Client
// for the same reason DecisionClient is: the body and reply are not a chat
// completion, and squeezing them through NormalizedRequest/Response would
// mean inventing messages that do not exist.
type EmbeddingsClient interface {
	Embed(ctx context.Context, route types.Route, req *types.EmbeddingsRequest) (*types.EmbeddingsResponse, []byte, error)
}

// Embed POSTs the client's embeddings body, with route.Model as the model, to
// the provider's endpoint + /embeddings, and decodes the reply. The raw reply
// body is returned alongside: it is what goes back to the client, so fields
// this type does not name (and the vectors, byte for byte) are not lost.
//
// Auth is the provider's own (bearer for openai/ollama), its headers: are
// applied last like every other call, and the session id is not sent: an
// embeddings call has no conversation to keep sticky.
func (c *HTTPClient) Embed(ctx context.Context, route types.Route, req *types.EmbeddingsRequest) (*types.EmbeddingsResponse, []byte, error) {
	if route.Config.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, route.Config.Timeout)
		defer cancel()
	}

	wf, ok := wireFor(route.Config.Type)
	if !ok || wf.path != openaiWire.path {
		return nil, nil, arbitererrors.NewUpstreamError(route.Provider, 0, fmt.Sprintf("provider type %q has no embeddings endpoint", route.Config.Type), nil)
	}

	body, err := req.WithModel(route.Model)
	if err != nil {
		return nil, nil, arbitererrors.NewTranslationError("post_routing", "marshal embeddings request", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, route.Config.Endpoint+embeddingsPath, bytes.NewReader(body))
	if err != nil {
		return nil, nil, arbitererrors.NewUpstreamError(route.Provider, 0, "build embeddings request", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	wf.setAuth(httpReq, route.Config)
	for k, v := range route.Config.Headers {
		httpReq.Header.Set(k, v)
	}

	respBody, _, err := c.doAndRead(route.Provider, httpReq, "read embeddings response body")
	if err != nil {
		return nil, nil, err
	}
	var resp types.EmbeddingsResponse
	if err := json.Unmarshal(respBody, &resp); err != nil {
		return nil, nil, arbitererrors.NewTranslationError("post_routing", "unmarshal embeddings response", err)
	}
	if len(bytes.TrimSpace(resp.Data)) == 0 || string(bytes.TrimSpace(resp.Data)) == "null" {
		// A 200 with no data is not an answer; failing here lets the
		// pipeline try the same model elsewhere instead of handing the
		// client an empty result.
		return nil, nil, arbitererrors.NewUpstreamError(route.Provider, http.StatusBadGateway,
			fmt.Sprintf("embeddings response carried no data: %s", truncateForError(respBody)), nil)
	}
	return &resp, respBody, nil
}
