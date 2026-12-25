package translator

import (
	"encoding/json"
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
// are skipped: they are opaque, and no summary is asked for.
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
