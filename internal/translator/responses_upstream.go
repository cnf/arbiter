package translator

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/cnf/arbiter/pkg/types"
)

// normalizedToResponsesUpstream builds the body for an upstream that speaks
// the Responses API (provider type openai-responses, #141). Every tool goes
// out as a plain function, as on the Chat Completions wire. Two defaults of
// this API are turned off so a request means what it means there: the
// conversation is not stored, and tool schemas are not made strict.
func normalizedToResponsesUpstream(req *types.NormalizedRequest) (*types.ResponsesRequest, error) {
	out, err := NormalizedToResponsesRequest(req, nil)
	if err != nil {
		return nil, err
	}
	no := false
	out.Store = &no
	for i := range out.Tools {
		out.Tools[i].Strict = &no
		if out.Tools[i].Parameters == nil {
			out.Tools[i].Parameters = map[string]interface{}{"type": "object", "properties": map[string]interface{}{}}
		}
	}
	// The effort after rule shaping (#88), not the client's own.
	out.Reasoning = nil
	if effort := ReasoningFor(req, wireOpenAI).Effort; effort != "" {
		out.Reasoning = &types.ResponsesReasoning{Effort: effort}
	}
	return out, nil
}

// responsesReplyToNormalized converts a finished upstream reply. A reply can
// be a failure under HTTP 200; that is returned as an error. Reasoning items
// are skipped: they are opaque, and no summary is asked for. The upstream
// client keeps them for the next request (reasoningMemory).
func responsesReplyToNormalized(r *types.ResponsesReply) (*types.NormalizedResponse, error) {
	if err := responsesFailure(r); err != nil {
		return nil, err
	}
	var blocks []types.ContentBlock
	calls := false
	for _, it := range r.Output {
		switch it.Type {
		case "message":
			for _, p := range it.Content {
				if b, ok := p.ToBlock(); ok {
					blocks = append(blocks, b)
				}
			}
		case "function_call":
			calls = true
			var input map[string]interface{}
			_ = json.Unmarshal([]byte(it.Arguments), &input) // best-effort, as on the chat path
			blocks = append(blocks, types.ContentBlock{Type: "tool_use", ToolUseID: it.CallID, ToolName: it.Name, ToolInput: input})
		}
	}
	return &types.NormalizedResponse{
		Content:    blocks,
		StopReason: responsesStopReason(r, calls),
		Model:      r.Model,
		Usage:      responsesUsageToNormalized(r.Usage),
	}, nil
}

// responsesFailure returns the error a failed response carries, or nil.
func responsesFailure(r *types.ResponsesReply) error {
	if r.Status != "failed" && r.Error == nil {
		return nil
	}
	if r.Error == nil {
		return fmt.Errorf("upstream response failed without saying why")
	}
	return fmt.Errorf("upstream response failed: %s (%s)", r.Error.Message, r.Error.Code)
}

// responsesStopReason maps how a response ended. The API has no finish_reason:
// a tool call is only visible as an output item.
func responsesStopReason(r *types.ResponsesReply, calls bool) string {
	switch {
	case r.IncompleteDetails != nil && r.IncompleteDetails.Reason == "max_output_tokens":
		return "max_tokens"
	case calls:
		return "tool_use"
	}
	return "end_turn"
}

// responsesUsageToNormalized keeps the OpenAI meaning of input tokens: the
// whole prompt, cached part included.
func responsesUsageToNormalized(u *types.ResponsesUsage) types.Usage {
	if u == nil {
		return types.Usage{}
	}
	return types.Usage{
		InputTokens:  u.InputTokens,
		OutputTokens: u.OutputTokens,
		CacheRead:    u.InputTokensDetails.CachedTokens,
		CacheWrite:   u.InputTokensDetails.CacheWriteTokens,
	}
}

// ResponsesReplyStream turns an upstream's Responses events into normalized
// ones (#141). It keeps state because the API numbers output items, some of
// which (reasoning) are not passed on, and says how the reply ended only in
// its last event. The normalized blocks are numbered from 0 without gaps, and
// a tool call's index is its block's, as on the Anthropic wire.
type ResponsesReplyStream struct {
	blocks map[int]*replyBlock // by output_index
	next   int
	calls  bool
	ended  bool
	err    error
}

type replyBlock struct {
	index int
	tool  bool
	args  bool // argument fragments were sent
}

// NewResponsesReplyStream starts reading one stream.
func NewResponsesReplyStream() *ResponsesReplyStream {
	return &ResponsesReplyStream{blocks: map[int]*replyBlock{}}
}

func (s *ResponsesReplyStream) open(outputIndex int, tool bool) *replyBlock {
	b := &replyBlock{index: s.next, tool: tool}
	s.next++
	s.blocks[outputIndex] = b
	return b
}

// Next converts one event into zero or more normalized events.
func (s *ResponsesReplyStream) Next(evt *types.ResponsesReplyEvent) []*types.NormalizedStreamEvent {
	switch evt.Type {
	case "response.created":
		start := &types.NormalizedStreamEvent{Type: "message_start"}
		if evt.Response != nil {
			start.MessageID, start.MessageModel = evt.Response.ID, evt.Response.Model
		}
		return []*types.NormalizedStreamEvent{start}

	case "response.output_item.added":
		if evt.Item == nil || evt.Item.Type != "function_call" {
			return nil // a message opens with its first text
		}
		s.calls = true
		b := s.open(evt.OutputIndex, true)
		return []*types.NormalizedStreamEvent{{
			Type: "content_block_start", BlockType: "tool_use", BlockIndex: b.index,
			ToolCallIndex: b.index, ToolCallID: evt.Item.CallID, ToolCallName: evt.Item.Name,
		}}

	case "response.output_text.delta", "response.refusal.delta":
		if evt.Delta == "" {
			return nil
		}
		var out []*types.NormalizedStreamEvent
		b := s.blocks[evt.OutputIndex]
		if b == nil {
			b = s.open(evt.OutputIndex, false)
			out = append(out, &types.NormalizedStreamEvent{Type: "content_block_start", BlockType: "text", BlockIndex: b.index})
		}
		return append(out, &types.NormalizedStreamEvent{
			Type: "content_block_delta", DeltaType: "text_delta", BlockIndex: b.index, TextDelta: evt.Delta,
		})

	case "response.function_call_arguments.delta":
		b := s.blocks[evt.OutputIndex]
		if b == nil || !b.tool || evt.Delta == "" {
			return nil
		}
		b.args = true
		return []*types.NormalizedStreamEvent{toolArgsEvent(b, evt.Delta)}

	case "response.output_item.done":
		b := s.blocks[evt.OutputIndex]
		if b == nil {
			return nil
		}
		delete(s.blocks, evt.OutputIndex)
		var out []*types.NormalizedStreamEvent
		if b.tool && !b.args && evt.Item != nil && evt.Item.Arguments != "" {
			out = append(out, toolArgsEvent(b, evt.Item.Arguments))
		}
		return append(out, &types.NormalizedStreamEvent{Type: "content_block_stop", BlockIndex: b.index})

	case "response.completed", "response.incomplete":
		if evt.Response == nil {
			return nil
		}
		s.ended = true
		stop := responsesStopReason(evt.Response, s.calls)
		u := responsesUsageToNormalized(evt.Response.Usage)
		return []*types.NormalizedStreamEvent{
			{Type: "usage", MessageStopReason: stop, InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
				CacheReadTokens: u.CacheRead, CacheWriteTokens: u.CacheWrite},
			{Type: "message_stop", MessageStopReason: stop},
		}

	case "response.failed":
		s.err = errors.New("upstream response failed without saying why")
		if evt.Response != nil && evt.Response.Error != nil {
			s.err = responsesFailure(evt.Response)
		}

	case "error":
		s.err = fmt.Errorf("upstream stream error: %s (%s)", evt.Message, evt.Code)
	}
	return nil
}

func toolArgsEvent(b *replyBlock, args string) *types.NormalizedStreamEvent {
	return &types.NormalizedStreamEvent{
		Type: "content_block_delta", DeltaType: "tool_use_delta", BlockIndex: b.index, ToolCallIndex: b.index, ToolCallArgs: args,
	}
}

// Err reports how the stream ended, once it is read to its end: the failure
// the upstream sent, or a stream cut off before its last event.
func (s *ResponsesReplyStream) Err() error {
	if s.err == nil && !s.ended {
		return errors.New("upstream stream ended before the response was finished")
	}
	return s.err
}
