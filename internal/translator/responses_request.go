package translator

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/cnf/arbiter/pkg/types"
)

// NormalizedToResponsesRequest encodes a normalized request as a Responses API
// (/v1/responses) request body (#127). It is the inverse of
// responsesRequestToNormalized: decoding its output gives back the same
// conversation, system prompt, tools and settings.
//
// It rebuilds what a Responses client sent (#119) and is the base of the body
// sent to a Responses upstream (normalizedToResponsesUpstream). kinds restores what normalizing flattened away: a tool declared
// `custom` (freeform) is a function taking one `input` string inside Arbiter,
// and a tool inside a `namespace` lost its namespace. Pass ToolKinds of the
// original request, or nil when there is none (every tool is then a plain
// function).
//
// What normalizing dropped cannot come back: reasoning items (opaque or
// encrypted), hosted tools (web_search and the like), tool_choice,
// parallel_tool_calls, include and prompt_cache_key. Several developer
// messages arrive joined into one instructions string, and a custom tool's
// non-grammar format is not kept.
func NormalizedToResponsesRequest(req *types.NormalizedRequest, kinds ResponsesTools) (*types.ResponsesRequest, error) {
	var items []types.ResponsesInputItem
	for i, m := range req.Messages {
		var parts []types.ResponsesContentPart
		flush := func() error {
			if len(parts) == 0 {
				return nil
			}
			content, err := json.Marshal(parts)
			if err != nil {
				return err
			}
			items = append(items, types.ResponsesInputItem{Type: "message", Role: m.Role, Content: content})
			parts = nil
			return nil
		}
		for _, b := range m.Content {
			switch b.Type {
			case "text":
				if b.Text == "" {
					continue
				}
				kind := "input_text"
				if m.Role == "assistant" {
					kind = "output_text"
				}
				parts = append(parts, types.ResponsesContentPart{Type: kind, Text: b.Text})
			case "attachment":
				if b.IsImage() {
					parts = append(parts, types.ResponsesContentPart{Type: "input_image", ImageURL: b.AttachmentURL()})
				} else if b.IsURL {
					parts = append(parts, types.ResponsesContentPart{Type: "input_file", FileURL: b.AttachmentURL()})
				} else {
					parts = append(parts, types.ResponsesContentPart{Type: "input_file", FileData: b.AttachmentURL(), Filename: b.Name})
				}
			case "tool_use":
				if err := flush(); err != nil {
					return nil, fmt.Errorf("translator: messages[%d]: %w", i, err)
				}
				items = append(items, kinds.toolCallInput(b))
			case "tool_result":
				if err := flush(); err != nil {
					return nil, fmt.Errorf("translator: messages[%d]: %w", i, err)
				}
				out, err := json.Marshal(b.ToolResult)
				if err != nil {
					return nil, fmt.Errorf("translator: messages[%d]: %w", i, err)
				}
				kind := "function_call_output"
				if kinds.customCall(req.Messages, b.ToolResultForID) {
					kind = "custom_tool_call_output"
				}
				items = append(items, types.ResponsesInputItem{Type: kind, CallID: b.ToolResultForID, Output: out})
			default:
				// thinking: a reasoning item carries an encrypted payload only
				// OpenAI can produce, which Arbiter never has. Dropped, as on
				// the way in.
			}
		}
		if err := flush(); err != nil {
			return nil, fmt.Errorf("translator: messages[%d]: %w", i, err)
		}
	}

	input, err := json.Marshal(items)
	if err != nil {
		return nil, fmt.Errorf("translator: encode responses input: %w", err)
	}
	if items == nil {
		input = json.RawMessage("[]")
	}
	out := &types.ResponsesRequest{
		Model:           req.Model,
		Input:           input,
		Instructions:    req.SystemPrompt,
		Tools:           kinds.declarations(req.Tools),
		Stream:          req.Stream,
		MaxOutputTokens: req.MaxTokens,
		Temperature:     req.Temperature,
	}
	if req.OutputEffort != "" {
		out.Reasoning = &types.ResponsesReasoning{Effort: req.OutputEffort}
	}
	return out, nil
}

// toolCallInput renders a tool_use block as the input item its tool was
// declared as: a custom tool's call carries its one argument as raw text.
func (k ResponsesTools) toolCallInput(b types.ContentBlock) types.ResponsesInputItem {
	if k[b.ToolName].Custom {
		if s, ok := b.ToolInput[customToolInput].(string); ok {
			return types.ResponsesInputItem{Type: "custom_tool_call", CallID: b.ToolUseID, Name: b.ToolName, Input: s}
		}
	}
	args := []byte("{}")
	if b.ToolInput != nil {
		args, _ = json.Marshal(b.ToolInput)
	}
	return types.ResponsesInputItem{Type: "function_call", CallID: b.ToolUseID, Name: b.ToolName, Arguments: string(args)}
}

// customCall reports whether the call a tool result answers was made to a
// custom tool, so its output is a custom_tool_call_output. The result itself
// names only the call id, so the call is looked up.
func (k ResponsesTools) customCall(messages []types.Message, callID string) bool {
	for _, m := range messages {
		for _, b := range m.Content {
			if b.Type == "tool_use" && b.ToolUseID == callID {
				if !k[b.ToolName].Custom {
					return false
				}
				_, ok := b.ToolInput[customToolInput].(string)
				return ok
			}
		}
	}
	return false
}

// declarations rebuilds the tools block: custom tools as custom, and tools
// that were inside a namespace grouped back into it, in first-seen order.
func (k ResponsesTools) declarations(tools []types.Tool) []types.ResponsesTool {
	var out []types.ResponsesTool
	nsAt := map[string]int{}
	for _, t := range tools {
		kind := k[t.Name]
		var decl types.ResponsesTool
		if kind.Custom {
			desc, format := customDescription(t.Description)
			decl = types.ResponsesTool{Type: "custom", Name: t.Name, Description: desc, Format: format}
		} else {
			decl = types.ResponsesTool{Type: "function", Name: t.Name, Description: t.Description, Parameters: t.InputSchema}
		}
		if kind.Namespace == "" {
			out = append(out, decl)
			continue
		}
		i, ok := nsAt[kind.Namespace]
		if !ok {
			i = len(out)
			nsAt[kind.Namespace] = i
			out = append(out, types.ResponsesTool{Type: "namespace", Name: kind.Namespace})
		}
		out[i].Tools = append(out[i].Tools, decl)
	}
	return out
}

// customDescription splits a custom tool's description back into the
// client's own text and the grammar responsesTools appended to it, so the
// tool goes back with its format. Only a grammar format carries a
// definition, so that is the type restored.
func customDescription(desc string) (string, *types.ResponsesToolFormat) {
	marker := "\n\nThe " + customToolInput + " argument must follow this "
	i := strings.Index(desc, marker)
	if i < 0 {
		return desc, nil
	}
	syntax, def, ok := strings.Cut(desc[i+len(marker):], " grammar:\n")
	if !ok {
		return desc, nil
	}
	return desc[:i], &types.ResponsesToolFormat{Type: "grammar", Syntax: syntax, Definition: def}
}
