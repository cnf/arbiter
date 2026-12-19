package types

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// RequestKindEmbedding is the request kind every /v1/embeddings request is
// recorded and routed with (#127). No classifier runs on an embeddings
// request, so this is the one signal a router rule can match it on:
// `when: {request_kind: embedding}`.
const RequestKindEmbedding = "embedding"

// FormatEmbeddings is the ingress format recorded on an embeddings row.
const FormatEmbeddings = "embeddings"

// EmbeddingsRequest is an OpenAI-style /v1/embeddings body.
//
// It is relayed rather than rebuilt: only model is replaced (with the routed
// model), and every other field the client sent goes upstream unchanged.
// Providers extend this body (input_type, truncate, provider preferences),
// and a typed struct would silently drop whatever it does not name.
type EmbeddingsRequest struct {
	// Model is the client's requested model or alias.
	Model string
	// Input is the raw input value: a string, a list of strings, or token
	// arrays. Only inspected to refuse an empty one.
	Input json.RawMessage

	fields map[string]json.RawMessage
}

// ParseEmbeddingsRequest decodes an embeddings body and checks it has input.
func ParseEmbeddingsRequest(payload []byte) (*EmbeddingsRequest, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return nil, fmt.Errorf("embeddings: decode request: %w", err)
	}
	if fields == nil {
		return nil, errors.New("embeddings: request body must be a JSON object")
	}
	req := &EmbeddingsRequest{fields: fields}
	if raw, ok := fields["model"]; ok {
		if err := json.Unmarshal(raw, &req.Model); err != nil {
			return nil, fmt.Errorf("embeddings: model must be a string: %w", err)
		}
	}
	req.Input = fields["input"]
	if emptyInput(req.Input) {
		return nil, errors.New("embeddings: input is required and must not be empty")
	}
	return req, nil
}

// emptyInput reports an absent, null, "" or [] input.
func emptyInput(raw json.RawMessage) bool {
	switch string(bytes.TrimSpace(raw)) {
	case "", "null", `""`, "[]":
		return true
	}
	return false
}

// WithModel returns the request body to send upstream, model replaced.
func (r *EmbeddingsRequest) WithModel(model string) ([]byte, error) {
	out := make(map[string]json.RawMessage, len(r.fields)+1)
	for k, v := range r.fields {
		out[k] = v
	}
	m, err := json.Marshal(model)
	if err != nil {
		return nil, err
	}
	out["model"] = m
	return json.Marshal(out)
}

// EmbeddingsResponse is an OpenAI-style embeddings reply. Data is kept raw so
// the vectors (floats or base64) reach the client byte for byte.
type EmbeddingsResponse struct {
	Object string          `json:"object"`
	Data   json.RawMessage `json:"data"`
	Model  string          `json:"model"`
	Usage  EmbeddingsUsage `json:"usage"`
}

// EmbeddingsUsage is the reply's token count. Embeddings have no output
// tokens; Cost is OpenRouter's own figure, 0 elsewhere.
type EmbeddingsUsage struct {
	PromptTokens int     `json:"prompt_tokens"`
	TotalTokens  int     `json:"total_tokens"`
	Cost         float64 `json:"cost,omitempty"`
}

// EmbeddingModelKey is the name two embedding model declarations are compared
// by, to decide whether they are the same model on different providers: the
// last path segment, so "openai/text-embedding-3-small" on OpenRouter and
// "text-embedding-3-small" on OpenAI match. Vectors from different models are
// not comparable, so this is what an embeddings fallback must preserve.
func EmbeddingModelKey(model string) string {
	return model[strings.LastIndex(model, "/")+1:]
}

// ServesEmbedding reports whether the provider lists model (or model with
// variant suffixes) under its embeddings.
func (p ProviderConfig) ServesEmbedding(model string) bool {
	return model != "" && ModelDeclaredIn(p.Embeddings, model)
}

// EmbeddingOnly reports whether model is one of the provider's embedding
// models and not also one of its chat models: a chat request must never be
// sent to it.
func (p ProviderConfig) EmbeddingOnly(model string) bool {
	return p.ServesEmbedding(model) && !ModelDeclaredIn(p.Models, model)
}

// ModelsFor is the provider's model list for a request of the given kind: its
// embeddings for an embeddings request, its chat models otherwise. Used where
// a route names a provider but no model and the first listed model is taken.
func (p ProviderConfig) ModelsFor(requestKind string) []string {
	if requestKind == RequestKindEmbedding {
		return p.Embeddings
	}
	return p.Models
}

// WrongModeTarget says why a route target cannot serve a request of the given
// kind, or "" when it can: an embeddings request needs an embedding model,
// and a chat request must not reach a model that only embeds.
func WrongModeTarget(cfg ProviderConfig, model, requestKind string) string {
	if requestKind == RequestKindEmbedding {
		if !cfg.ServesEmbedding(model) {
			return fmt.Sprintf("%s/%s is not one of the provider's embeddings", cfg.Name, model)
		}
		return ""
	}
	if cfg.EmbeddingOnly(model) {
		return fmt.Sprintf("%s/%s is an embedding model", cfg.Name, model)
	}
	return ""
}

// decisionsPath is TypeSafe's System One path, the default for a provider's
// decision calls (also used by DigitalOcean and GoModel).
const decisionsPath = "/systemone"

// DecisionsEndpoint is the complete URL a provider's decision calls go to:
// DecisionsURL when set, else Endpoint + /systemone.
func (p ProviderConfig) DecisionsEndpoint() string {
	if p.DecisionsURL != "" {
		return p.DecisionsURL
	}
	return p.Endpoint + decisionsPath
}
