package translator

import (
	"fmt"

	"github.com/cnf/arbiter/pkg/types"
)

// ResponsesStream turns the normalized event stream into the Responses API's
// typed events. Unlike the chat formats it is stateful: Responses frames the
// reply as output items (a message, a reasoning item, one per tool call),
// each opened with output_item.added and closed with output_item.done
// carrying the finished item, and ends with response.completed carrying all
// of them plus usage. Clients act on the done events (Codex runs a tool call
// when its output_item.done arrives), so every item must be closed.
type ResponsesStream struct {
	traceID string
	created int64
	kinds   ResponsesTools

	seq     int
	model   string
	started bool
	items   []*types.ResponsesOutputItem
	open    int // index into items of the item being streamed, -1 for none
	tools   map[int]int
	stop    string
	usage   types.Usage
}

// NewResponsesStream starts a stream for one response.
func NewResponsesStream(traceID string, created int64, kinds ResponsesTools) *ResponsesStream {
	return &ResponsesStream{traceID: traceID, created: created, kinds: kinds, open: -1, tools: map[int]int{}}
}

func intRef(v int) *int { return &v }

func (s *ResponsesStream) event(e types.ResponsesStreamEvent) types.ResponsesStreamEvent {
	e.SequenceNumber = s.seq
	s.seq++
	return e
}

func (s *ResponsesStream) response(status string) *types.ResponsesResponse {
	out := make([]types.ResponsesOutputItem, 0, len(s.items))
	for _, it := range s.items {
		out = append(out, *it)
	}
	return &types.ResponsesResponse{
		ID: ResponsesID(s.traceID), Object: "response", CreatedAt: s.created,
		Status: status, Model: s.model, Output: out,
	}
}

// start emits response.created and response.in_progress once.
func (s *ResponsesStream) start() []types.ResponsesStreamEvent {
	if s.started {
		return nil
	}
	s.started = true
	return []types.ResponsesStreamEvent{
		s.event(types.ResponsesStreamEvent{Type: "response.created", Response: s.response("in_progress")}),
		s.event(types.ResponsesStreamEvent{Type: "response.in_progress", Response: s.response("in_progress")}),
	}
}

// closeOpen finishes the item being streamed.
func (s *ResponsesStream) closeOpen() []types.ResponsesStreamEvent {
	if s.open < 0 {
		return nil
	}
	i := s.open
	s.open = -1
	it := s.items[i]
	it.Status = "completed"
	var evs []types.ResponsesStreamEvent
	switch it.Type {
	case "message":
		text := it.Text
		evs = append(evs,
			s.event(types.ResponsesStreamEvent{Type: "response.output_text.done", OutputIndex: intRef(i), ContentIndex: intRef(0), ItemID: it.ID, Text: &text}),
			s.event(types.ResponsesStreamEvent{Type: "response.content_part.done", OutputIndex: intRef(i), ContentIndex: intRef(0), ItemID: it.ID,
				Part: &types.ResponsesOutputPart{Type: "output_text", Text: text, Annotations: []interface{}{}}}),
		)
	case "reasoning":
		text := it.Text
		evs = append(evs, s.event(types.ResponsesStreamEvent{Type: "response.reasoning_text.done", OutputIndex: intRef(i), ContentIndex: intRef(0), ItemID: it.ID, Text: &text}))
	case "function_call":
		args := it.Arguments
		evs = append(evs, s.event(types.ResponsesStreamEvent{Type: "response.function_call_arguments.done", OutputIndex: intRef(i), ItemID: it.ID, Arguments: &args}))
	}
	if it.Type == "custom_tool_call" || it.Type == "function_call" {
		// Rebuilt from the accumulated arguments: a custom tool's input is
		// only known once all of its argument fragments have arrived.
		done := s.kinds.toolCallItem(it.ID, it.CallID, it.Name, it.Arguments)
		*it = done
	}
	done := *it
	evs = append(evs, s.event(types.ResponsesStreamEvent{Type: "response.output_item.done", OutputIndex: intRef(i), Item: &done}))
	return evs
}

// openItem closes whatever is streaming and opens a new item.
func (s *ResponsesStream) openItem(it *types.ResponsesOutputItem) []types.ResponsesStreamEvent {
	evs := s.closeOpen()
	i := len(s.items)
	it.Status = "in_progress"
	s.items = append(s.items, it)
	s.open = i
	added := *it
	evs = append(evs, s.event(types.ResponsesStreamEvent{Type: "response.output_item.added", OutputIndex: intRef(i), Item: &added}))
	if it.Type == "message" {
		evs = append(evs, s.event(types.ResponsesStreamEvent{Type: "response.content_part.added", OutputIndex: intRef(i), ContentIndex: intRef(0), ItemID: it.ID,
			Part: &types.ResponsesOutputPart{Type: "output_text", Text: "", Annotations: []interface{}{}}}))
	}
	return evs
}

func (s *ResponsesStream) itemID(prefix string) string {
	return fmt.Sprintf("%s_%s_%d", prefix, s.traceID, len(s.items))
}

// Next converts one normalized event into zero or more Responses events.
func (s *ResponsesStream) Next(evt *types.NormalizedStreamEvent) []types.ResponsesStreamEvent {
	if evt == nil {
		return nil
	}
	if s.model == "" && evt.MessageModel != "" {
		s.model = evt.MessageModel
	}
	evs := s.start()

	if evt.InputTokens > 0 {
		s.usage.InputTokens = evt.InputTokens
	}
	if evt.OutputTokens > 0 {
		s.usage.OutputTokens = evt.OutputTokens
	}
	if evt.CacheReadTokens > 0 {
		s.usage.CacheRead = evt.CacheReadTokens
	}
	if evt.CacheWriteTokens > 0 {
		s.usage.CacheWrite = evt.CacheWriteTokens
	}
	if evt.CacheSeparate {
		s.usage.CacheSeparate = true
	}
	if evt.MessageStopReason != "" {
		s.stop = evt.MessageStopReason
	}

	isTool := evt.DeltaType == "tool_use_delta" || evt.DeltaType == "input_json_delta" ||
		(evt.Type == "content_block_start" && evt.BlockType == "tool_use")
	switch {
	case isTool:
		evs = append(evs, s.toolFragment(evt)...)
	case evt.DeltaType == "reasoning_delta" || evt.DeltaType == "thinking_delta":
		if evt.Reasoning == "" {
			break
		}
		if s.open < 0 || s.items[s.open].Type != "reasoning" {
			evs = append(evs, s.openItem(&types.ResponsesOutputItem{Type: "reasoning", ID: s.itemID("rs")})...)
		}
		it := s.items[s.open]
		it.Text += evt.Reasoning
		evs = append(evs, s.event(types.ResponsesStreamEvent{Type: "response.reasoning_text.delta", OutputIndex: intRef(s.open), ContentIndex: intRef(0), ItemID: it.ID, Delta: evt.Reasoning}))
	case evt.TextDelta != "":
		if s.open < 0 || s.items[s.open].Type != "message" {
			evs = append(evs, s.openItem(&types.ResponsesOutputItem{Type: "message", ID: s.itemID("msg")})...)
		}
		it := s.items[s.open]
		it.Text += evt.TextDelta
		evs = append(evs, s.event(types.ResponsesStreamEvent{Type: "response.output_text.delta", OutputIndex: intRef(s.open), ContentIndex: intRef(0), ItemID: it.ID, Delta: evt.TextDelta}))
	}
	return evs
}

// toolFragment handles a tool call's opening (id and name) and its argument
// fragments, keyed by the call's index within the message.
func (s *ResponsesStream) toolFragment(evt *types.NormalizedStreamEvent) []types.ResponsesStreamEvent {
	var evs []types.ResponsesStreamEvent
	i, known := s.tools[evt.ToolCallIndex]
	if !known {
		kind := "function_call"
		if s.kinds[evt.ToolCallName].Custom {
			kind = "custom_tool_call"
		}
		evs = s.openItem(&types.ResponsesOutputItem{
			Type: kind, ID: s.itemID("fc"), CallID: evt.ToolCallID, Name: evt.ToolCallName,
			Namespace: s.kinds[evt.ToolCallName].Namespace,
		})
		i = s.open
		s.tools[evt.ToolCallIndex] = i
	}
	it := s.items[i]
	if it.CallID == "" {
		it.CallID = evt.ToolCallID
	}
	if it.Name == "" && evt.ToolCallName != "" {
		it.Name = evt.ToolCallName
	}
	if evt.ToolCallArgs == "" {
		return evs
	}
	it.Arguments += evt.ToolCallArgs
	if it.Type == "function_call" && i == s.open {
		evs = append(evs, s.event(types.ResponsesStreamEvent{Type: "response.function_call_arguments.delta", OutputIndex: intRef(i), ItemID: it.ID, Delta: evt.ToolCallArgs}))
	}
	return evs
}

// Finish closes the open item and emits the terminal event: completed, or
// incomplete when the reply hit the output limit.
func (s *ResponsesStream) Finish() []types.ResponsesStreamEvent {
	evs := s.start()
	evs = append(evs, s.closeOpen()...)
	resp := s.response("completed")
	resp.Usage = ResponsesUsage(s.usage)
	typ := "response.completed"
	if s.stop == "max_tokens" {
		typ = "response.incomplete"
		resp.Status = "incomplete"
		resp.IncompleteDetails = &types.ResponsesIncompleteDetails{Reason: "max_output_tokens"}
	}
	return append(evs, s.event(types.ResponsesStreamEvent{Type: typ, Response: resp}))
}
