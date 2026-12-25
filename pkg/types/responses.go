package types

import "encoding/json"

// OpenAI Responses API (/v1/responses) wire types (#20). Only the subset a
// stateless client sends and reads is modelled: Codex resends the whole
// conversation as `input` on every turn and never sets previous_response_id
// over HTTP, so the request carries everything Arbiter needs.

// ResponsesRequest is a /v1/responses request body.
type ResponsesRequest struct {
	Model string `json:"model"`
	// Input is either a plain string (one user message) or an array of
	// items; see ResponsesInputItem.
	Input        json.RawMessage `json:"input"`
	Instructions string          `json:"instructions,omitempty"`
	Tools        []ResponsesTool `json:"tools,omitempty"`
	Stream       bool            `json:"stream,omitempty"`

	MaxOutputTokens int                 `json:"max_output_tokens,omitempty"`
	Temperature     float64             `json:"temperature,omitempty"`
	Reasoning       *ResponsesReasoning `json:"reasoning,omitempty"`

	// PreviousResponseID asks the server to continue a conversation it
	// stored. Arbiter keeps no response state yet (#20 phase 2), so a
	// request carrying one is refused rather than answered without its
	// history.
	PreviousResponseID string `json:"previous_response_id,omitempty"`

	// Store is set to false on upstream requests (#141): the API keeps every
	// response unless told not to.
	Store *bool `json:"store,omitempty"`
}

// ResponsesReasoning is the request's reasoning dial.
type ResponsesReasoning struct {
	Effort string `json:"effort,omitempty"`
}

// ResponsesInputItem is one element of an array `input`. The item kinds share
// one struct because they share most field names; Type says which apply.
// A message may omit Type (the "easy input" form), so Role is the fallback.
type ResponsesInputItem struct {
	Type string `json:"type"`

	// message
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"` // string or []ResponsesContentPart

	// function_call / custom_tool_call
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"` // function_call: JSON as a string
	Input     string `json:"input"`     // custom_tool_call: raw text

	// function_call_output / custom_tool_call_output: string or
	// []ResponsesContentPart
	Output json.RawMessage `json:"output"`
}

// MarshalJSON writes only the fields the item's Type has: an upstream refuses
// a function_call carrying an empty role or a null content.
func (it ResponsesInputItem) MarshalJSON() ([]byte, error) {
	m := map[string]interface{}{"type": it.Type}
	switch it.Type {
	case "function_call":
		m["call_id"], m["name"], m["arguments"] = it.CallID, it.Name, it.Arguments
	case "custom_tool_call":
		m["call_id"], m["name"], m["input"] = it.CallID, it.Name, it.Input
	case "function_call_output", "custom_tool_call_output":
		m["call_id"], m["output"] = it.CallID, it.Output
	default:
		m["role"], m["content"] = it.Role, it.Content
	}
	return json.Marshal(m)
}

// ResponsesContentPart is one content part of a message or a tool output.
type ResponsesContentPart struct {
	Type     string `json:"type"` // input_text, output_text, refusal, input_image, input_file
	Text     string `json:"text,omitempty"`
	Refusal  string `json:"refusal,omitempty"`
	ImageURL string `json:"image_url,omitempty"` // a string here, unlike Chat Completions
	FileData string `json:"file_data,omitempty"`
	FileURL  string `json:"file_url,omitempty"` // written only, for a file the upstream fetches
	Filename string `json:"filename,omitempty"`
}

// ResponsesTool is a tool declaration. `function` tools carry a JSON schema;
// `custom` (freeform) tools take raw text, optionally constrained by Format.
type ResponsesTool struct {
	Type        string                 `json:"type"`
	Tools       []ResponsesTool        `json:"tools,omitempty"` // a namespace's members
	Name        string                 `json:"name,omitempty"`
	Description string                 `json:"description,omitempty"`
	Parameters  map[string]interface{} `json:"parameters,omitempty"`
	Format      *ResponsesToolFormat   `json:"format,omitempty"`
	// Strict is set to false on upstream requests (#141): left out, the API
	// tries to rewrite the schema to its strict subset.
	Strict *bool `json:"strict,omitempty"`
}

// ResponsesToolFormat is a custom tool's input grammar.
type ResponsesToolFormat struct {
	Type       string `json:"type"`
	Syntax     string `json:"syntax,omitempty"`
	Definition string `json:"definition,omitempty"`
}

// ResponsesResponse is a response object: the non-streaming body, and the
// `response` carried on response.created / completed / incomplete events.
type ResponsesResponse struct {
	ID                string                      `json:"id"`
	Object            string                      `json:"object"` // "response"
	CreatedAt         int64                       `json:"created_at"`
	Status            string                      `json:"status"` // in_progress, completed, incomplete
	Model             string                      `json:"model"`
	Output            []ResponsesOutputItem       `json:"output"`
	Usage             *ResponsesUsage             `json:"usage,omitempty"`
	IncompleteDetails *ResponsesIncompleteDetails `json:"incomplete_details,omitempty"`
}

// ResponsesReply is a response object read from an upstream (#141). It is
// apart from ResponsesResponse, which is what Arbiter writes: an upstream's
// items nest their text in content parts and may be of kinds Arbiter skips.
type ResponsesReply struct {
	ID                string                      `json:"id"`
	Status            string                      `json:"status"` // completed, incomplete, failed
	Model             string                      `json:"model"`
	Output            []ResponsesReplyItem        `json:"output"`
	Usage             *ResponsesUsage             `json:"usage"`
	IncompleteDetails *ResponsesIncompleteDetails `json:"incomplete_details"`
	Error             *ResponsesError             `json:"error"`
}

// ResponsesReplyEvent is one SSE event read from an upstream's stream (#141).
type ResponsesReplyEvent struct {
	Type        string              `json:"type"`
	Response    *ResponsesReply     `json:"response"`
	OutputIndex int                 `json:"output_index"`
	Item        *ResponsesReplyItem `json:"item"`
	Delta       string              `json:"delta"`

	// The `error` event carries its error at the top level.
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ResponsesReplyItem is one output item of an upstream's reply.
type ResponsesReplyItem struct {
	Type      string                 `json:"type"` // message, function_call, reasoning, ...
	ID        string                 `json:"id"`
	Content   []ResponsesContentPart `json:"content"`
	CallID    string                 `json:"call_id"`
	Name      string                 `json:"name"`
	Arguments string                 `json:"arguments"`

	// reasoning: opaque, only good for sending back to the same upstream.
	Summary          json.RawMessage `json:"summary"`
	EncryptedContent string          `json:"encrypted_content"`
}

// ResponsesError is the error of a failed response.
type ResponsesError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ResponsesIncompleteDetails says why a response stopped early.
type ResponsesIncompleteDetails struct {
	Reason string `json:"reason"` // "max_output_tokens"
}

// ResponsesUsage is token accounting in the Responses shape.
type ResponsesUsage struct {
	InputTokens         int                          `json:"input_tokens"`
	InputTokensDetails  ResponsesInputTokensDetails  `json:"input_tokens_details"`
	OutputTokens        int                          `json:"output_tokens"`
	OutputTokensDetails ResponsesOutputTokensDetails `json:"output_tokens_details"`
	TotalTokens         int                          `json:"total_tokens"`
}

// ResponsesInputTokensDetails carries the cached share of the input.
type ResponsesInputTokensDetails struct {
	CachedTokens     int `json:"cached_tokens"`
	CacheWriteTokens int `json:"cache_write_tokens,omitempty"`
}

// ResponsesOutputTokensDetails carries the reasoning share of the output.
type ResponsesOutputTokensDetails struct {
	ReasoningTokens int `json:"reasoning_tokens"`
}

// ResponsesOutputItem is one output item. The kinds have different required
// fields (a message must carry `content`, a reasoning item `summary`, even
// when empty), so it marshals per Type instead of through omitempty tags.
type ResponsesOutputItem struct {
	Type   string // message, reasoning, function_call, custom_tool_call
	ID     string
	Status string // in_progress, completed

	// Text is a message's output text or a reasoning item's reasoning text.
	Text string

	// function_call / custom_tool_call. Namespace is set when the tool was
	// declared inside a `namespace` tool, so the client can resolve it.
	CallID    string
	Name      string
	Namespace string
	Arguments string // function_call
	Input     string // custom_tool_call
}

// MarshalJSON writes the item in the shape its Type requires.
func (it ResponsesOutputItem) MarshalJSON() ([]byte, error) {
	m := map[string]interface{}{"type": it.Type, "id": it.ID}
	if it.Status != "" {
		m["status"] = it.Status
	}
	switch it.Type {
	case "message":
		m["role"] = "assistant"
		content := []map[string]interface{}{}
		if it.Text != "" || it.Status == "completed" {
			content = append(content, map[string]interface{}{
				"type": "output_text", "text": it.Text, "annotations": []interface{}{},
			})
		}
		m["content"] = content
	case "reasoning":
		m["summary"] = []interface{}{}
		if it.Text != "" {
			m["content"] = []map[string]interface{}{{"type": "reasoning_text", "text": it.Text}}
		}
	case "function_call":
		m["call_id"], m["name"], m["arguments"] = it.CallID, it.Name, it.Arguments
	case "custom_tool_call":
		m["call_id"], m["name"], m["input"] = it.CallID, it.Name, it.Input
	}
	if it.Namespace != "" {
		m["namespace"] = it.Namespace
	}
	return json.Marshal(m)
}

// ResponsesOutputPart is a content part announced on content_part events.
type ResponsesOutputPart struct {
	Type        string        `json:"type"` // "output_text"
	Text        string        `json:"text"`
	Annotations []interface{} `json:"annotations"`
}

// ResponsesStreamEvent is one typed SSE event of a streamed response.
// Pointers keep index 0 on the wire while leaving it off events that have
// no index at all.
type ResponsesStreamEvent struct {
	Type           string               `json:"type"`
	SequenceNumber int                  `json:"sequence_number"`
	Response       *ResponsesResponse   `json:"response,omitempty"`
	OutputIndex    *int                 `json:"output_index,omitempty"`
	ContentIndex   *int                 `json:"content_index,omitempty"`
	ItemID         string               `json:"item_id,omitempty"`
	Item           *ResponsesOutputItem `json:"item,omitempty"`
	Part           *ResponsesOutputPart `json:"part,omitempty"`
	Delta          string               `json:"delta,omitempty"`
	Text           *string              `json:"text,omitempty"`
	Arguments      *string              `json:"arguments,omitempty"`
}

// ToBlock converts a content part to the internal block form. ok=false means
// the part carried nothing usable and is skipped, as on the Chat Completions
// path. Output text and refusals become plain text: on a resent assistant
// turn they are what the model said.
func (p ResponsesContentPart) ToBlock() (ContentBlock, bool) {
	switch p.Type {
	case "input_text", "output_text", "text":
		if p.Text == "" {
			return ContentBlock{}, false
		}
		return TextBlock(p.Text), true
	case "refusal":
		if p.Refusal == "" {
			return ContentBlock{}, false
		}
		return TextBlock(p.Refusal), true
	case "input_image":
		if p.ImageURL == "" {
			return ContentBlock{}, false
		}
		mediaType, data, isURL := splitDataURL(p.ImageURL)
		return AttachmentImageBlock(mediaType, data, "", isURL), true
	case "input_file":
		if p.FileData == "" {
			return ContentBlock{}, false
		}
		mediaType, data, isURL := splitDataURL(p.FileData)
		return AttachmentBlock(mediaType, data, p.Filename, isURL), true
	default:
		return ContentBlock{}, false
	}
}
