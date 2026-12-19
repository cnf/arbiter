package types

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// One-shot endpoints (#127) are the non-chat endpoints Arbiter relays:
// /v1/embeddings today. Each is one JSON request in and one JSON reply out,
// with no conversation, so none of the chat pipeline's session machinery
// applies; what they share is routing to a model from the provider's own list
// for that endpoint, a fallback that never changes the model, and recording.

// RequestKindEmbedding is the request kind every /v1/embeddings request is
// recorded and routed with (#127). No classifier runs on an embeddings
// request, so this is the one signal a router rule can match it on:
// `when: {request_kind: embedding}`.
const RequestKindEmbedding = "embedding"

// FormatEmbeddings is the ingress format recorded on an embeddings row.
const FormatEmbeddings = "embeddings"

// RequestKindRerank and FormatRerank are /v1/rerank's request kind and
// recorded format: `when: {request_kind: rerank}` picks it out.
const (
	RequestKindRerank = "rerank"
	FormatRerank      = "rerank"
)

// Endpoint describes one one-shot endpoint.
type Endpoint struct {
	// Kind is the request kind its requests carry (and rules match on).
	Kind string
	// Format is the ingress format recorded on its rows.
	Format string
	// Path is appended to the provider's endpoint root.
	Path string
	// Route is the client-facing path, for messages.
	Route string
	// List is the provider config key its models are listed under.
	List string
	// Noun names one of its models in messages, article included ("an
	// embedding model").
	Noun string

	// validate checks the request body has what the endpoint needs.
	validate func(fields map[string]json.RawMessage) error
	// result is the reply field that must be present and non-empty.
	result string
	// models returns the provider's list for this endpoint.
	models func(ProviderConfig) []string
	// items counts what one request asks the upstream to process (inputs to
	// embed, documents to rank); 0 when the body does not say.
	items func(fields map[string]json.RawMessage) int
}

// EndpointEmbeddings is /v1/embeddings.
var EndpointEmbeddings = &Endpoint{
	Kind: RequestKindEmbedding, Format: FormatEmbeddings, Path: "/embeddings",
	Route: "/v1/embeddings", List: "embeddings", Noun: "an embedding model",
	validate: func(f map[string]json.RawMessage) error {
		if emptyJSON(f["input"]) {
			return errors.New("embeddings: input is required and must not be empty")
		}
		return nil
	},
	result: "data",
	models: func(p ProviderConfig) []string { return p.Embeddings },
	items:  func(f map[string]json.RawMessage) int { return embeddingInputCount(f["input"]) },
}

// EndpointRerank is /v1/rerank in the Cohere/Jina shape (query, documents,
// top_n -> results[index, relevance_score]), which Jina, Cohere v2, vLLM,
// llama.cpp and the LiteLLM proxy all speak. Voyage's top_k/data shape is not
// translated.
var EndpointRerank = &Endpoint{
	Kind: RequestKindRerank, Format: FormatRerank, Path: "/rerank",
	Route: "/v1/rerank", List: "rerank", Noun: "a rerank model",
	validate: func(f map[string]json.RawMessage) error {
		if emptyJSON(f["query"]) {
			return errors.New("rerank: query is required and must not be empty")
		}
		if emptyJSON(f["documents"]) {
			return errors.New("rerank: documents is required and must not be empty")
		}
		return nil
	},
	result: "results",
	models: func(p ProviderConfig) []string { return p.Rerank },
	items:  func(f map[string]json.RawMessage) int { return jsonArrayLen(f["documents"]) },
}

// oneShotEndpoints lists every one-shot endpoint.
var oneShotEndpoints = []*Endpoint{EndpointEmbeddings, EndpointRerank}

// OneShotEndpoints returns every one-shot endpoint, in a fresh slice, for
// readers that report on them (the store's endpoint stats, the Endpoints
// page).
func OneShotEndpoints() []*Endpoint {
	return append([]*Endpoint(nil), oneShotEndpoints...)
}

// EndpointForKind returns the one-shot endpoint a request kind belongs to, or
// nil for chat traffic.
func EndpointForKind(kind string) *Endpoint {
	for _, e := range oneShotEndpoints {
		if e.Kind == kind {
			return e
		}
	}
	return nil
}

// Models is the provider's model list for this endpoint.
func (e *Endpoint) Models(p ProviderConfig) []string { return e.models(p) }

// Serves reports whether the provider lists model (or model with variant
// suffixes) for this endpoint.
func (e *Endpoint) Serves(p ProviderConfig, model string) bool {
	return model != "" && ModelDeclaredIn(e.models(p), model)
}

// RelayRequest is a one-shot request body.
//
// It is relayed rather than rebuilt: only model is replaced (with the routed
// model), and every other field the client sent goes upstream unchanged.
// Providers extend these bodies (input_type, truncate, return_documents,
// provider preferences), and a typed struct would silently drop whatever it
// does not name.
type RelayRequest struct {
	// Model is the client's requested model or alias.
	Model string

	fields map[string]json.RawMessage

	// ItemCount is how many items the request asks the upstream to process:
	// inputs for embeddings, documents for rerank (#127). 0 when the body's
	// shape does not say; recorded as NULL then.
	ItemCount int
}

// EmbeddingsRequest is the relayed /v1/embeddings body.
type EmbeddingsRequest = RelayRequest

// ParseRelayRequest decodes a one-shot body and checks it has what the
// endpoint needs.
func ParseRelayRequest(e *Endpoint, payload []byte) (*RelayRequest, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return nil, fmt.Errorf("%s: decode request: %w", e.Format, err)
	}
	if fields == nil {
		return nil, fmt.Errorf("%s: request body must be a JSON object", e.Format)
	}
	req := &RelayRequest{fields: fields}
	if raw, ok := fields["model"]; ok {
		if err := json.Unmarshal(raw, &req.Model); err != nil {
			return nil, fmt.Errorf("%s: model must be a string: %w", e.Format, err)
		}
	}
	if err := e.validate(fields); err != nil {
		return nil, err
	}
	if e.items != nil {
		req.ItemCount = e.items(fields)
	}
	return req, nil
}

// embeddingInputCount counts the inputs of an embeddings `input`: a string is
// one, a list of strings one per string, a list of token-id lists one per
// inner list. A flat list of numbers is ONE pre-tokenised input, not one
// input per token. 0 for anything else.
func embeddingInputCount(raw json.RawMessage) int {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return 0
	}
	switch raw[0] {
	case '"':
		return 1
	case '[':
	default:
		return 0
	}
	var elems []json.RawMessage
	if err := json.Unmarshal(raw, &elems); err != nil || len(elems) == 0 {
		return 0
	}
	if first := bytes.TrimSpace(elems[0]); len(first) > 0 && (first[0] == '-' || (first[0] >= '0' && first[0] <= '9')) {
		return 1
	}
	return len(elems)
}

// jsonArrayLen is the length of a JSON array, 0 for anything else.
func jsonArrayLen(raw json.RawMessage) int {
	var elems []json.RawMessage
	if err := json.Unmarshal(raw, &elems); err != nil {
		return 0
	}
	return len(elems)
}

// ParseEmbeddingsRequest decodes an embeddings body and checks it has input.
func ParseEmbeddingsRequest(payload []byte) (*EmbeddingsRequest, error) {
	return ParseRelayRequest(EndpointEmbeddings, payload)
}

// emptyJSON reports an absent, null, "" or [] value.
func emptyJSON(raw json.RawMessage) bool {
	switch string(bytes.TrimSpace(raw)) {
	case "", "null", `""`, "[]":
		return true
	}
	return false
}

// WithModel returns the request body to send upstream, model replaced.
func (r *RelayRequest) WithModel(model string) ([]byte, error) {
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

// RelayResponse is what Arbiter reads from a one-shot reply: the model, the
// usage, and the result field (checked non-empty). The client gets the raw
// reply, so the payload itself (vectors, scores) is never re-encoded.
type RelayResponse struct {
	Model string
	Usage EmbeddingsUsage
	// SearchUnits is what a Cohere-shaped rerank reply bills
	// (meta.billed_units.search_units); 0 when absent.
	SearchUnits int
}

// EmbeddingsResponse is the parsed /v1/embeddings reply.
type EmbeddingsResponse = RelayResponse

// EmbeddingsUsage is a one-shot reply's token count. Embeddings have no
// output tokens; Cost is OpenRouter's own figure, 0 elsewhere.
type EmbeddingsUsage struct {
	PromptTokens int     `json:"prompt_tokens"`
	TotalTokens  int     `json:"total_tokens"`
	Cost         float64 `json:"cost,omitempty"`
}

// ParseRelayResponse reads a one-shot reply. A reply whose result field is
// missing or empty is an error: a 200 with no answer is not an answer.
func ParseRelayResponse(e *Endpoint, body []byte) (*RelayResponse, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("%s: decode response: %w", e.Format, err)
	}
	var resp RelayResponse
	if m, ok := raw["model"]; ok {
		_ = json.Unmarshal(m, &resp.Model)
	}
	if u, ok := raw["usage"]; ok {
		if err := json.Unmarshal(u, &resp.Usage); err != nil {
			return nil, fmt.Errorf("%s: decode usage: %w", e.Format, err)
		}
	}
	if emptyJSON(raw[e.result]) {
		return nil, fmt.Errorf("%s response carried no %s", e.Format, e.result)
	}
	// Rerank usage is spelled per vendor: Cohere reports billed search units
	// and (v2) tokens under meta.billed_units, Jina and vLLM report usage
	// like embeddings. Read whichever is there.
	if m, ok := raw["meta"]; ok {
		var meta struct {
			BilledUnits struct {
				SearchUnits  int `json:"search_units"`
				InputTokens  int `json:"input_tokens"`
				OutputTokens int `json:"output_tokens"`
			} `json:"billed_units"`
		}
		if json.Unmarshal(m, &meta) == nil {
			resp.SearchUnits = meta.BilledUnits.SearchUnits
			if resp.Usage.PromptTokens == 0 && resp.Usage.TotalTokens == 0 {
				resp.Usage.PromptTokens = meta.BilledUnits.InputTokens
			}
		}
	}
	return &resp, nil
}

// InputTokens is the reply's input token count: prompt_tokens, else
// total_tokens (one-shot calls have no output).
func (r *RelayResponse) InputTokens() int {
	if r.Usage.PromptTokens > 0 {
		return r.Usage.PromptTokens
	}
	return r.Usage.TotalTokens
}

// EmbeddingModelKey is the name two model declarations are compared by, to
// decide whether they are the same model on different providers: the last
// path segment, so "openai/text-embedding-3-small" on OpenRouter and
// "text-embedding-3-small" on OpenAI match. A one-shot fallback must keep the
// model: vectors from different models are not comparable.
func EmbeddingModelKey(model string) string {
	return model[strings.LastIndex(model, "/")+1:]
}

// ServesEmbedding reports whether the provider lists model (or model with
// variant suffixes) under its embeddings.
func (p ProviderConfig) ServesEmbedding(model string) bool {
	return EndpointEmbeddings.Serves(p, model)
}

// EmbeddingOnly reports whether model is one of the provider's one-shot
// models (embeddings, rerank) and not also one of its chat models: a chat
// request must never be sent to it.
func (p ProviderConfig) EmbeddingOnly(model string) bool {
	if model == "" || ModelDeclaredIn(p.Models, model) {
		return false
	}
	for _, e := range oneShotEndpoints {
		if e.Serves(p, model) {
			return true
		}
	}
	return false
}

// ModelsFor is the provider's model list for a request of the given kind: its
// list for a one-shot endpoint's kind, its chat models otherwise. Used where
// a route names a provider but no model and the first listed model is taken.
func (p ProviderConfig) ModelsFor(requestKind string) []string {
	if e := EndpointForKind(requestKind); e != nil {
		return e.Models(p)
	}
	return p.Models
}

// WrongModeTarget says why a route target cannot serve a request of the given
// kind, or "" when it can: a one-shot request needs a model listed for its
// endpoint, and a chat request must not reach a model that only serves one.
func WrongModeTarget(cfg ProviderConfig, model, requestKind string) string {
	if e := EndpointForKind(requestKind); e != nil {
		if !e.Serves(cfg, model) {
			return fmt.Sprintf("%s/%s is not one of the provider's %s", cfg.Name, model, e.List)
		}
		return ""
	}
	if cfg.EmbeddingOnly(model) {
		for _, e := range oneShotEndpoints {
			if e.Serves(cfg, model) {
				return fmt.Sprintf("%s/%s is %s", cfg.Name, model, e.Noun)
			}
		}
	}
	return ""
}

// DecisionsOpenAI is the decisions_type for OpenAI's Decisions API (#127).
const DecisionsOpenAI = "openai"

// DecisionsEndpoint is the complete URL a provider's decision calls go to:
// DecisionsURL when set, else Endpoint + /systemone (TypeSafe's System One,
// also DigitalOcean and GoModel) or Endpoint + /decisions (OpenAI).
func (p ProviderConfig) DecisionsEndpoint() string {
	if p.DecisionsURL != "" {
		return p.DecisionsURL
	}
	if p.DecisionsType == DecisionsOpenAI {
		return p.Endpoint + "/decisions"
	}
	return p.Endpoint + "/systemone"
}
