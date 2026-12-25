package upstream

import (
	"bytes"
	"context"
	"fmt"
	"net/http"

	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// RelayClient sends a one-shot request (#127: /v1/embeddings). Separate from
// Client for the same reason DecisionClient is: the body and reply are not a
// chat completion, and squeezing them through NormalizedRequest/Response
// would mean inventing messages that do not exist.
type RelayClient interface {
	Relay(ctx context.Context, e *types.Endpoint, route types.Route, req *types.RelayRequest) (*types.RelayResponse, []byte, error)
}

// EmbeddingsClient is the RelayClient /v1/embeddings goes through.
type EmbeddingsClient = RelayClient

// Relay POSTs the client's body, with route.Model as the model, to the
// provider's endpoint + the endpoint's path, and reads the reply. The raw
// reply body is returned alongside: it is what goes back to the client, so
// fields Arbiter does not name (and the payload, byte for byte) are not lost.
//
// Auth is the provider's own (bearer for openai/ollama), its headers: are
// applied last like every other call, and the session id is not sent: a
// one-shot call has no conversation to keep sticky.
func (c *HTTPClient) Relay(ctx context.Context, e *types.Endpoint, route types.Route, req *types.RelayRequest) (*types.RelayResponse, []byte, error) {
	if route.Config.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, route.Config.Timeout)
		defer cancel()
	}

	wf, ok := wireFor(route.Config.Type)
	if !ok || (wf.path != openaiWire.path && wf.path != responsesWire.path) {
		return nil, nil, arbitererrors.NewUpstreamError(route.Provider, 0, fmt.Sprintf("provider type %q has no %s endpoint", route.Config.Type, e.Format), nil)
	}

	body, err := req.WithModel(route.Model)
	if err != nil {
		return nil, nil, arbitererrors.NewTranslationError("post_routing", "marshal "+e.Format+" request", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, route.Config.Endpoint+e.Path, bytes.NewReader(body))
	if err != nil {
		return nil, nil, arbitererrors.NewUpstreamError(route.Provider, 0, "build "+e.Format+" request", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	wf.setAuth(httpReq, route.Config)
	for k, v := range route.Config.Headers {
		httpReq.Header.Set(k, v)
	}

	c.sending(route)
	respBody, _, err := c.doAndRead(route.Provider, httpReq, "read "+e.Format+" response body")
	if err != nil {
		return nil, nil, err
	}
	resp, err := types.ParseRelayResponse(e, respBody)
	if err != nil {
		// A 200 that is not a usable answer: failing here lets the pipeline
		// try the same model elsewhere instead of handing the client nothing.
		return nil, nil, arbitererrors.NewUpstreamError(route.Provider, http.StatusBadGateway,
			fmt.Sprintf("%v: %s", err, truncateForError(respBody)), nil)
	}
	return resp, respBody, nil
}

// Embed is Relay for /v1/embeddings.
func (c *HTTPClient) Embed(ctx context.Context, route types.Route, req *types.EmbeddingsRequest) (*types.EmbeddingsResponse, []byte, error) {
	return c.Relay(ctx, types.EndpointEmbeddings, route, req)
}
