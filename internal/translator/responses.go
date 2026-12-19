package translator

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/cnf/arbiter/pkg/types"
)

// wireResponses is the OpenAI Responses API (/v1/responses, #20). It is an
// ingress format only: no upstream speaks it, so a request is normalized and
// routed like any other, and the reply is rendered back into Responses items
// and events by the HTTP layer (which knows the request's tool kinds). The
// request encoder (NormalizedToResponsesRequest, #127) rebuilds a client's
// request; nothing sends it upstream.
const wireResponses = "responses"

// ResponsesTools remembers how each tool of a Responses request was declared,
// because the upstream only knows plain functions: a `custom` (freeform) tool
// is sent as a function taking one string, and a tool declared inside a
// `namespace` loses its namespace. Both must be restored on the way back, or
// the client cannot resolve the call.
type ResponsesTools map[string]ResponsesToolKind

// ResponsesToolKind is one tool's declaration as the client made it.
type ResponsesToolKind struct {
	Custom    bool
	Namespace string
}

// customToolInput is the single argument a freeform tool is exposed with.
const customToolInput = "input"

// ParseResponsesRequest decodes a /v1/responses body.
func ParseResponsesRequest(payload []byte) (*types.ResponsesRequest, error) {
	var req types.ResponsesRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("translator: parse responses request: %w", err)
	}
	return &req, nil
}

// ToolKinds returns how each declared tool must be rendered back.
func ToolKinds(req *types.ResponsesRequest) ResponsesTools {
	kinds := ResponsesTools{}
	var walk func(tools []types.ResponsesTool, namespace string)
	walk = func(tools []types.ResponsesTool, namespace string) {
		for _, t := range tools {
			switch t.Type {
			case "namespace":
				walk(t.Tools, t.Name)
			case "function":
				kinds[t.Name] = ResponsesToolKind{Namespace: namespace}
			case "custom":
				kinds[t.Name] = ResponsesToolKind{Custom: true, Namespace: namespace}
			}
		}
	}
	walk(req.Tools, "")
	return kinds
}

// responsesRequestToNormalized converts a stateless Responses request. A
// previous_response_id needs history Arbiter does not keep (#20 phase 2), so
// it is refused instead of silently answering without the earlier turns.
func responsesRequestToNormalized(req *types.ResponsesRequest) (*types.NormalizedRequest, error) {
	if req.PreviousResponseID != "" {
		return nil, fmt.Errorf("translator: previous_response_id is not supported; resend the conversation as input (store: false)")
	}
	items, err := responsesInputItems(req.Input)
	if err != nil {
		return nil, err
	}

	system := []string{}
	if req.Instructions != "" {
		system = append(system, req.Instructions)
	}
	var messages []types.Message
	// appendBlock adds a block to the conversation, merging into the previous
	// message when the role matches: a turn's text, its tool calls and the
	// tool results that answer them arrive as separate items, but upstreams
	// expect one assistant message carrying all of a turn's calls.
	appendBlock := func(role string, b types.ContentBlock) {
		if n := len(messages); n > 0 && messages[n-1].Role == role {
			messages[n-1].Content = append(messages[n-1].Content, b)
			return
		}
		messages = append(messages, types.Message{Role: role, Content: []types.ContentBlock{b}})
	}

	for i, it := range items {
		kind := it.Type
		if kind == "" && it.Role != "" {
			kind = "message"
		}
		switch kind {
		case "message":
			blocks, err := responsesContent(it.Content)
			if err != nil {
				return nil, fmt.Errorf("translator: input[%d]: %w", i, err)
			}
			switch it.Role {
			case "system", "developer":
				// Instructions in any position. Upstreams take one system
				// prompt, so they are gathered there in order.
				var texts []string
				for _, b := range blocks {
					if b.Type == "text" {
						texts = append(texts, b.Text)
					}
				}
				if t := strings.Join(texts, "\n"); t != "" {
					system = append(system, t)
				}
			case "user", "assistant":
				for _, b := range blocks {
					appendBlock(it.Role, b)
				}
			}
		case "function_call":
			var input map[string]interface{}
			_ = json.Unmarshal([]byte(it.Arguments), &input) // best-effort, as on the chat path
			appendBlock("assistant", types.ContentBlock{Type: "tool_use", ToolUseID: it.CallID, ToolName: it.Name, ToolInput: input})
		case "custom_tool_call":
			appendBlock("assistant", types.ContentBlock{
				Type: "tool_use", ToolUseID: it.CallID, ToolName: it.Name,
				ToolInput: map[string]interface{}{customToolInput: it.Input},
			})
		case "function_call_output", "custom_tool_call_output":
			appendBlock("user", types.ContentBlock{Type: "tool_result", ToolResultForID: it.CallID, ToolResult: responsesOutputText(it.Output)})
		default:
			// reasoning (opaque or encrypted, replayable only to OpenAI
			// itself), web_search_call, compaction and other hosted-tool
			// items: nothing an arbitrary upstream can take. Dropped, like a
			// thinking block on the OpenAI wire.
		}
	}

	norm := &types.NormalizedRequest{
		Messages:     messages,
		Model:        req.Model,
		MaxTokens:    req.MaxOutputTokens,
		Temperature:  req.Temperature,
		SystemPrompt: strings.Join(system, "\n\n"),
		Tools:        responsesTools(req.Tools),
		Stream:       req.Stream,
	}
	if req.Reasoning != nil {
		norm.OutputEffort = req.Reasoning.Effort
	}
	return norm, nil
}

// responsesInputItems reads `input`: a bare string is one user message.
func responsesInputItems(raw json.RawMessage) ([]types.ResponsesInputItem, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		content, _ := json.Marshal(s)
		return []types.ResponsesInputItem{{Type: "message", Role: "user", Content: content}}, nil
	}
	var items []types.ResponsesInputItem
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("translator: parse responses input: %w", err)
	}
	return items, nil
}

// responsesContent reads a message's content: a string or a part array.
func responsesContent(raw json.RawMessage) ([]types.ContentBlock, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if s == "" {
			return nil, nil
		}
		return []types.ContentBlock{types.TextBlock(s)}, nil
	}
	var parts []types.ResponsesContentPart
	if err := json.Unmarshal(raw, &parts); err != nil {
		return nil, fmt.Errorf("content: %w", err)
	}
	var blocks []types.ContentBlock
	for _, p := range parts {
		if b, ok := p.ToBlock(); ok {
			blocks = append(blocks, b)
		}
	}
	return blocks, nil
}

// responsesOutputText flattens a tool output (a string or content parts) to
// the text a tool_result carries. Images in a tool output have no home in a
// tool_result on either upstream wire and are dropped.
func responsesOutputText(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var parts []types.ResponsesContentPart
	if err := json.Unmarshal(raw, &parts); err != nil {
		return string(raw)
	}
	var texts []string
	for _, p := range parts {
		if p.Text != "" {
			texts = append(texts, p.Text)
		}
	}
	return strings.Join(texts, "\n")
}

// responsesTools converts declarations an upstream can call. Hosted tools
// (web_search, tool_search, file_search…) run inside OpenAI's service and
// cannot be offered to another model, so they are dropped.
func responsesTools(decls []types.ResponsesTool) []types.Tool {
	var out []types.Tool
	for _, t := range decls {
		switch t.Type {
		case "namespace":
			out = append(out, responsesTools(t.Tools)...)
		case "function":
			out = append(out, types.Tool{Name: t.Name, Description: t.Description, InputSchema: t.Parameters})
		case "custom":
			desc := t.Description
			if t.Format != nil && t.Format.Definition != "" {
				desc += fmt.Sprintf("\n\nThe %s argument must follow this %s grammar:\n%s", customToolInput, t.Format.Syntax, t.Format.Definition)
			}
			out = append(out, types.Tool{
				Name:        t.Name,
				Description: desc,
				InputSchema: map[string]interface{}{
					"type":       "object",
					"properties": map[string]interface{}{customToolInput: map[string]interface{}{"type": "string"}},
					"required":   []string{customToolInput},
				},
			})
		}
	}
	return out
}

// ResponsesUsage converts usage. Responses `input_tokens` is the whole prompt,
// cached part included (OpenAI semantics); an Anthropic-wire upstream reports
// cache reads separately, which shows as more cache reads than input. A
// client sizing its context from input_tokens (Codex does, to decide when to
// compact) would otherwise see a nearly empty context on every cached turn.
func ResponsesUsage(u types.Usage) *types.ResponsesUsage {
	input := u.InputTokens
	if u.CacheRead > u.InputTokens {
		input = u.InputTokens + u.CacheRead + u.CacheWrite
	}
	return &types.ResponsesUsage{
		InputTokens:        input,
		InputTokensDetails: types.ResponsesInputTokensDetails{CachedTokens: u.CacheRead},
		OutputTokens:       u.OutputTokens,
		TotalTokens:        input + u.OutputTokens,
	}
}

// ResponsesID is the response id for a trace, like chatcmpl-<trace>.
func ResponsesID(traceID string) string { return "resp_" + traceID }

// toolCallItem renders a tool call as the item kind it was declared as.
func (k ResponsesTools) toolCallItem(id, callID, name string, args string) types.ResponsesOutputItem {
	kind := k[name]
	it := types.ResponsesOutputItem{ID: id, Status: "completed", CallID: callID, Name: name, Namespace: kind.Namespace}
	if kind.Custom {
		it.Type = "custom_tool_call"
		var in map[string]interface{}
		if json.Unmarshal([]byte(args), &in) == nil {
			if s, ok := in[customToolInput].(string); ok {
				it.Input = s
				return it
			}
		}
		it.Input = args
		return it
	}
	it.Type = "function_call"
	it.Arguments = args
	return it
}

// NormalizedToResponses renders a non-streaming reply.
func NormalizedToResponses(resp *types.NormalizedResponse, traceID string, created int64, kinds ResponsesTools) *types.ResponsesResponse {
	out := &types.ResponsesResponse{
		ID: ResponsesID(traceID), Object: "response", CreatedAt: created,
		Status: "completed", Model: resp.Model, Output: []types.ResponsesOutputItem{},
		Usage: ResponsesUsage(resp.Usage),
	}
	var text strings.Builder
	flushText := func() {
		if text.Len() == 0 {
			return
		}
		out.Output = append(out.Output, types.ResponsesOutputItem{
			Type: "message", ID: fmt.Sprintf("msg_%s_%d", traceID, len(out.Output)), Status: "completed", Text: text.String(),
		})
		text.Reset()
	}
	for _, b := range resp.Content {
		switch b.Type {
		case "text":
			text.WriteString(b.Text)
		case "thinking":
			flushText()
			out.Output = append(out.Output, types.ResponsesOutputItem{
				Type: "reasoning", ID: fmt.Sprintf("rs_%s_%d", traceID, len(out.Output)), Text: b.Text,
			})
		case "tool_use":
			flushText()
			args, _ := json.Marshal(b.ToolInput)
			if b.ToolInput == nil {
				args = []byte("{}")
			}
			out.Output = append(out.Output, kinds.toolCallItem(fmt.Sprintf("fc_%s_%d", traceID, len(out.Output)), b.ToolUseID, b.ToolName, string(args)))
		}
	}
	flushText()
	if resp.StopReason == "max_tokens" {
		out.Status = "incomplete"
		out.IncompleteDetails = &types.ResponsesIncompleteDetails{Reason: "max_output_tokens"}
	}
	return out
}
