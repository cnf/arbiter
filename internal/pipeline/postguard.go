package pipeline

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/cnf/arbiter/pkg/types"
)

// flagReply runs the response_flag guardrails on what the model said, so call
// it before a post-guardrail changes the reply.
func (p *Pipeline) flagReply(ctx context.Context, reply []types.ContentBlock) []types.ReplyFlag {
	var out []types.ReplyFlag
	for _, f := range p.replyFlaggers {
		flags := f.Flag(reply)
		if len(flags) > 0 {
			p.logger.LogGuardrail(ctx, f.Name(), "flagged", false)
		}
		out = append(out, flags...)
	}
	if !p.captureContent {
		for i := range out {
			out[i].Excerpt = ""
		}
	}
	return out
}

// applyPostGuardrails runs guardrails.post on a complete reply, in order. An
// error is a refusal: the client must not get the reply.
func (p *Pipeline) applyPostGuardrails(ctx context.Context, resp *types.NormalizedResponse, served types.Route) (*types.NormalizedResponse, error) {
	for _, g := range p.postGuardrails {
		mutated, err := g.ApplyPost(ctx, resp, served)
		if err != nil {
			p.logger.LogGuardrail(ctx, g.Name(), "rejected", false)
			return nil, err
		}
		p.logger.LogGuardrail(ctx, g.Name(), "applied", true)
		resp = mutated
	}
	return resp, nil
}

// guardHeldStream runs guardrails.post on a streamed reply that was held back
// whole, and returns the events to send. Changed text is also written to
// capture, so the stored reply is the one the client gets.
func (p *Pipeline) guardHeldStream(ctx context.Context, events []*types.NormalizedStreamEvent, capture *streamContentCapture, stopReason string, usage types.Usage, served types.Route) ([]*types.NormalizedStreamEvent, error) {
	resp, err := p.applyPostGuardrails(ctx, &types.NormalizedResponse{
		Content:    capture.contentBlocks(),
		StopReason: stopReason,
		Model:      served.Model,
		Usage:      usage,
	}, served)
	if err != nil {
		return nil, err
	}
	if len(resp.Content) != len(capture.blocks) {
		return nil, fmt.Errorf("post-guardrails changed the number of blocks in a streamed reply from %d to %d", len(capture.blocks), len(resp.Content))
	}

	position := make(map[*streamContentBlock]int, len(capture.blocks))
	for i, b := range capture.blocks {
		position[b] = i
	}
	changed := map[int]string{} // BlockIndex -> new text
	for key, b := range capture.textBlocks {
		if text := resp.Content[position[b]].Text; key.kind == "text" && text != b.text {
			changed[key.index] = text
			b.text = text
		}
	}
	return replaceStreamText(events, changed), nil
}

// replaceStreamText puts each changed block's whole new text on the first
// event that carried text for it, and takes the text off the later ones.
func replaceStreamText(events []*types.NormalizedStreamEvent, changed map[int]string) []*types.NormalizedStreamEvent {
	if len(changed) == 0 {
		return events
	}
	out := make([]*types.NormalizedStreamEvent, 0, len(events))
	for _, evt := range events {
		if text, ok := changed[evt.BlockIndex]; ok && evt.TextDelta != "" {
			evt.TextDelta = text
			changed[evt.BlockIndex] = ""
			if text == "" && evt.Type == "content_block_delta" && evt.DeltaType == "text_delta" {
				continue
			}
		}
		out = append(out, evt)
	}
	return out
}

// contentBlocks is the accumulated reply as a non-streamed one would hold it,
// one entry per captured block and in the same order.
func (c *streamContentCapture) contentBlocks() []types.ContentBlock {
	out := make([]types.ContentBlock, len(c.blocks))
	for i, b := range c.blocks {
		if b.kind != "tool_use" {
			out[i] = types.ContentBlock{Type: b.kind, Text: b.text}
			continue
		}
		call := c.toolCalls[b.toolCallIndex]
		out[i] = types.ContentBlock{Type: "tool_use", ToolUseID: call.id, ToolName: call.name}
		if call.args != "" {
			_ = json.Unmarshal([]byte(call.args), &out[i].ToolInput) // best-effort, as in capturedStreamBlocks
		}
	}
	return out
}

// dropEmptyText removes text blocks a guardrail emptied. Anthropic refuses an
// empty text block when the client sends the conversation back.
func dropEmptyText(blocks []types.ContentBlock) []types.ContentBlock {
	out := make([]types.ContentBlock, 0, len(blocks))
	for _, b := range blocks {
		if b.Type != "text" || b.Text != "" {
			out = append(out, b)
		}
	}
	return out
}
