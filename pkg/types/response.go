package types

import (
	"strings"
	"time"
)

// NormalizedResponse is the canonical internal representation of a response.
type NormalizedResponse struct {
	Content    []ContentBlock
	StopReason string
	Model      string // model that actually served the request, for echoing back to the client
	Usage      Usage
	TraceID    string
}

// NormalizedStreamEvent is an event emitted during streaming response. Used
// internally to represent a unified stream format before translation to the
// client's requested wire format (Anthropic SSE or OpenAI SSE).
type NormalizedStreamEvent struct {
	TraceID           string // Arbiter's request trace id, for correlating events with logs
	Type              string // "message_start", "content_block_start", "content_block_delta", "message_delta", "message_stop"
	MessageID         string // for message_start, message_delta, message_stop
	MessageModel      string // for message_start
	MessageStopReason string // for message_stop
	BlockIndex        int    // for content_block_* (which block in content)
	BlockType         string // for content_block_start (e.g. "text", "tool_use")
	DeltaType         string // for content_block_delta (e.g. "text_delta", "tool_use_delta")
	TextDelta         string // for text_delta
	InputTokens       int    // for message_start (accumulated through message)
	OutputTokens      int    // for message_delta (cumulative at this point)

	// Tool-call fragments, for DeltaType == "tool_use_delta". Upstreams stream
	// a tool call as one fragment per chunk: the first carries the id and
	// function name, every later one carries a slice of the JSON arguments
	// string. They are relayed fragment-for-fragment rather than reassembled —
	// the client concatenates arguments by ToolCallIndex, which is the contract
	// OpenAI clients already implement. Reassembling here would mean buffering
	// the whole call before emitting anything, changing latency for no gain.
	ToolCallIndex int    // position of this call within the message's tool_calls
	ToolCallID    string // set on the first fragment only
	ToolCallName  string // set on the first fragment only
	ToolCallArgs  string // a slice of the arguments JSON, per fragment

	// Reasoning is vendor reasoning text (OpenRouter et al stream it as
	// `reasoning` / `reasoning_content`). It is not part of the OpenAI spec, so
	// it is relayed verbatim under the field the upstream used; a client that
	// does not know the field ignores it, and one that does (agent CLIs showing
	// a thinking trace) keeps working.
	Reasoning string
	// Signature carries Anthropic's opaque per-thinking-block token through
	// the relay. It is not content and has no OpenAI equivalent; it exists so
	// an Anthropic client can replay the block on its next request, and the
	// Anthropic translator re-emits it. The OpenAI translator drops it.
	Signature string
	// CacheReadTokens/CacheWriteTokens are carried on whichever event the
	// upstream reported them on, so the streaming path can account for prompt
	// cache usage the same way the non-streaming path does.
	CacheReadTokens  int
	CacheWriteTokens int
	// CacheSeparate is Usage.CacheSeparate for InputTokens above.
	CacheSeparate bool
	// CostUSD is a provider-reported cost when the upstream sends one
	// (OpenRouter does, on the usage chunk).
	CostUSD float64
}

// Usage tracks token consumption and (if the upstream reports it) cost.
type Usage struct {
	InputTokens  int
	OutputTokens int
	CacheRead    int     // cached input tokens
	CacheWrite   int     // cache creation tokens
	CostUSD      float64 // 0 if upstream doesn't report cost (e.g. plain Anthropic API)
	// CacheSeparate says InputTokens leaves out CacheRead and CacheWrite
	// (Anthropic wire). Unset, they are part of it (OpenAI wire).
	CacheSeparate bool
}

// separate also catches an OpenAI-wire proxy that reports cached tokens apart:
// they cannot be part of an input smaller than they are.
func (u Usage) separate() bool {
	return u.CacheSeparate || u.CacheRead+u.CacheWrite > u.InputTokens
}

// PromptTokens is the whole prompt, cached part included (OpenAI semantics).
func (u Usage) PromptTokens() int {
	if u.separate() {
		return u.InputTokens + u.CacheRead + u.CacheWrite
	}
	return u.InputTokens
}

// UncachedInputTokens leaves the cached part out (Anthropic semantics).
func (u Usage) UncachedInputTokens() int {
	if u.separate() {
		return u.InputTokens
	}
	return u.InputTokens - u.CacheRead - u.CacheWrite
}

// Usage is the event's token counts.
func (e *NormalizedStreamEvent) Usage() Usage {
	return Usage{
		InputTokens: e.InputTokens, OutputTokens: e.OutputTokens,
		CacheRead: e.CacheReadTokens, CacheWrite: e.CacheWriteTokens,
		CacheSeparate: e.CacheSeparate, CostUSD: e.CostUSD,
	}
}

// AnthropicResponse represents a raw Anthropic /v1/messages response.
type AnthropicResponse struct {
	ID           string             `json:"id"`
	Type         string             `json:"type"`
	Role         string             `json:"role"`
	Content      []AnthropicContent `json:"content"`
	Model        string             `json:"model"`
	StopReason   string             `json:"stop_reason"`
	StopSequence string             `json:"stop_sequence,omitempty"`
	Usage        AnthropicUsage     `json:"usage"`
}

// AnthropicUsage is usage info in an Anthropic response.
type AnthropicUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens,omitempty"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`
}

// OpenAIResponse represents a raw OpenAI /chat/completions response.
type OpenAIResponse struct {
	ID      string         `json:"id"`
	Object  string         `json:"object"`
	Created int64          `json:"created"`
	Model   string         `json:"model"`
	Choices []OpenAIChoice `json:"choices"`
	Usage   OpenAIUsage    `json:"usage"`
}

// OpenAIChoice is a choice in an OpenAI response.
type OpenAIChoice struct {
	Index        int           `json:"index"`
	Message      OpenAIMessage `json:"message"`
	FinishReason string        `json:"finish_reason"`
}

// OpenAIUsage is usage info in an OpenAI response (OpenRouter extends this
// with cost fields; plain OpenAI omits them, which is fine — zero value).
type OpenAIUsage struct {
	PromptTokens     int                    `json:"prompt_tokens"`
	CompletionTokens int                    `json:"completion_tokens"`
	TotalTokens      int                    `json:"total_tokens"`
	Cost             float64                `json:"cost,omitempty"` // OpenRouter
	CostDetails      map[string]float64     `json:"cost_details,omitempty"`
	PromptDetails    map[string]interface{} `json:"prompt_tokens_details,omitempty"`
}

// ProviderConfig holds connection info for an upstream provider.
type ProviderConfig struct {
	Name     string // config key, e.g. "claude"
	Type     string // "anthropic", "openai", "ollama" or "openai-responses" (wire format the upstream speaks)
	Endpoint string
	APIKey   string
	Models   []string
	// Embeddings are the provider's embedding models (#127, see
	// config.ProviderConfig.Embeddings). Chat routing never reads it.
	Embeddings []string
	// Rerank are the provider's rerank models (#127, see
	// config.ProviderConfig.Rerank).
	Rerank []string
	// Decisions are the provider's decision models and DecisionsURL the
	// complete URL decision calls go to (#127, see
	// config.ProviderConfig.Decisions). Empty URL means Endpoint +
	// /systemone.
	Decisions     []string
	DecisionsURL  string
	DecisionsType string // "systemone" (or empty) | "openai"
	Headers       map[string]string
	Timeout       time.Duration
	RetryMax      int
	CacheTTL      time.Duration // 0 means "use the pipeline's default session affinity TTL"
	// SendSessionID sets X-Session-Id on outbound requests to the request's
	// SessionKey (see config.ProviderConfig.SendSessionID).
	SendSessionID bool
	// Billing is "metered" or "subscription" (see config.ProviderConfig.Billing).
	Billing string
	// Budget is this provider's own spend cap (#14).
	Budget Budget
	// Limits are this provider's request limits (#14).
	Limits []RequestLimit
}

// RequestLimit caps how many requests are sent to a provider (#14), counted
// together over every model Models matches. 0 means no cap for that period.
type RequestLimit struct {
	Models    []string // names, * matching any run of characters; empty = all
	PerMinute int
	PerDay    int
}

// Matches reports whether the limit covers model, the name sent upstream.
func (l RequestLimit) Matches(model string) bool {
	if len(l.Models) == 0 {
		return true
	}
	for _, pattern := range l.Models {
		if MatchStar(pattern, model) {
			return true
		}
	}
	return false
}

// MatchStar matches s against a pattern where * is any run of characters,
// slashes included (path.Match stops at them, and model names have them).
func MatchStar(pattern, s string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	last := parts[len(parts)-1]
	for _, part := range parts[1 : len(parts)-1] {
		i := strings.Index(s, part)
		if i < 0 {
			return false
		}
		s = s[i+len(part):]
	}
	return strings.HasSuffix(s, last)
}

// Budget is a spend cap in US dollars per calendar day and month (#14).
// 0 means no cap.
type Budget struct {
	Day   float64
	Month float64
}

// PinOrigin is the turn that recorded a session affinity pin, and why that
// turn went where it did. A pin hit's own rationale only says "session
// affinity pin"; this is what lets the UI say which turn and which rule.
type PinOrigin struct {
	TraceID   string `json:"trace_id"`
	Source    string `json:"source,omitempty"`
	Rationale string `json:"rationale,omitempty"`
}

// Route is the routing decision: which provider/model handles this request.
type Route struct {
	Provider  string
	Model     string
	Config    ProviderConfig
	Rationale string // one-line explanation, always populated

	// QuotaNote says which group members were left out for their quota while
	// resolving an alias (#157), worded to follow a Rationale: it starts with
	// a space. Empty when none were. Set by the alias resolver, whose caller
	// writes the picked route's Rationale.
	QuotaNote string

	// Source is what decided this route, as one stable word the UI can badge
	// without parsing Rationale (#112): "explicit" (the client named a
	// declared model), "alias" (a client-named pinned/group alias), "pin"
	// (session affinity), "rule" (a policy router rule), "router" (a simple
	// router's default), "fallback" (a candidate tried after another failed).
	// Empty on a route built before the field existed or by a caller that
	// does not route (dry run).
	Source string

	// PinOrigin is how the conversation came to be pinned, set on a pin hit
	// from the pin itself: the route of the turn that recorded the pin. Nil
	// on every other route, and on a pin recorded before origins were kept.
	PinOrigin *PinOrigin

	// Fallbacks are extra candidate routes to try, in order, if this one
	// fails retriably — populated when the route came from a group alias, so
	// the group's unselected members form its fallback chain. The pipeline
	// tries these before the global routing.fallback_providers list.
	Fallbacks []Route

	// ExplicitModel marks a route the client named directly (a concrete model
	// declared by a provider), rather than one Arbiter chose — via an alias, a
	// pin, a policy rule, or classification.
	//
	// It changes failure behaviour: an explicit model is never silently
	// substituted. The client asked for that model specifically, so serving a
	// different one is not a valid answer — a rate-limited explicit model returns
	// the 429 to the client instead of quietly falling through to a fallback
	// provider. For every other route the fallback chain is exactly right, since
	// Arbiter made the choice and any equivalent model satisfies the request.
	ExplicitModel bool

	// Shaping is the reasoning shaping the matched rule(s) decided (#88), nil
	// when no rule set any. It applies to every candidate of this route,
	// fallbacks included: it describes the request, not the provider.
	Shaping *ReasoningShaping

	// NoPin is a routing rule's or alias's "do not make this sticky" (#132):
	// the pipeline writes no affinity pin after serving it and sends no
	// upstream session id, whichever candidate (fallbacks included) serves
	// it. False on a pin hit: a session already pinned keeps its pin.
	NoPin bool

	// SentAt is when the attempt that succeeded was sent upstream, set by the
	// pipeline on the route it returns as served; zero on a route not tried.
	// Time to first token (#67), and a non-streamed call's time at the
	// provider (#146), are measured from here, so Arbiter's own
	// classification and any failed fallback attempts are not charged to the
	// model that answered.
	SentAt time.Time

	// Failed are the other candidates called for the same request that
	// failed, in order (#145), set by the pipeline on the route it returns.
	Failed []FailedAttempt
}

// FailedAttempt is one provider/model that was called for a request and did
// not answer it (#145). There is one per pair and request, however often the
// pair was retried, and none for a candidate that was skipped.
type FailedAttempt struct {
	Provider   string
	Model      string
	StatusCode int    // of its last try
	LatencyMs  int64  // spent on it, all tries together
	Error      string // of its last try
	// TooLong: it refused the request as longer than its context window. That
	// says nothing against the model, so it does not count as failing.
	TooLong bool
}

// ReplyFlag is one phrase a response_flag guardrail found in a model's reply
// (#165). It marks the request for the operator; the reply is not changed.
type ReplyFlag struct {
	Guardrail string
	Phrase    string // as configured
	Place     string // "reasoning", "text" or "tool call <name>"
	// Excerpt is the text around the hit. It is reply content, so it is empty
	// when content capture is off or the content has expired.
	Excerpt string
}
