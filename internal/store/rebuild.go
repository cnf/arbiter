package store

import (
	"encoding/json"
	"sort"
	"strings"

	"github.com/cnf/arbiter/pkg/types"
)

// Rebuilt is a request's conversation turned back from its stored blocks into
// the normalized shape it was captured from (#119): the inverse of
// CaptureRequest and CaptureResponse, as far as the store allows.
//
// What the store never kept comes back as a placeholder rather than being
// dropped, so a view built on this still shows where it sat. The counts say
// how many of each kind there were, so a caller can explain them in terms of
// its own wire format.
type Rebuilt struct {
	Request  *types.NormalizedRequest
	Response []types.ContentBlock

	// Attachments is how many attachment blocks (images, documents) the
	// request and response carried. Only their identity is stored, so Data
	// is a placeholder.
	Attachments int
	// Thinking is how many thinking blocks the request and response carried.
	// Their text is stored; their signature is not.
	Thinking int
	// Uncaptured is how many blocks have a reference but no stored body (a
	// block type the store keeps hash-only). Each is a placeholder text block.
	Uncaptured int
	// EmptyMessages is how many messages left no block at all: capture skips
	// empty blocks, so a message made only of them is not in the store.
	EmptyMessages int
}

// NotStored is the prefix of every placeholder Rebuild writes, so a view can
// pick them out of the encoded JSON.
const NotStored = "<not stored"

// RebuildRequest turns one request's blocks (from ContentForRequest) back
// into a normalized request plus its response blocks. Blocks of any request
// direction are read as the request side: pass the view (as sent or
// guardrailed) the caller wants.
func RebuildRequest(blocks []ContentBlock) Rebuilt {
	out := Rebuilt{Request: &types.NormalizedRequest{}}

	var reqBlocks, respBlocks []ContentBlock
	for _, b := range blocks {
		if b.Direction == "response" {
			respBlocks = append(respBlocks, b)
		} else {
			reqBlocks = append(reqBlocks, b)
		}
	}
	order := func(bs []ContentBlock) {
		sort.SliceStable(bs, func(i, j int) bool {
			if bs[i].MsgIndex != bs[j].MsgIndex {
				return bs[i].MsgIndex < bs[j].MsgIndex
			}
			return bs[i].Position < bs[j].Position
		})
	}
	order(reqBlocks)
	order(respBlocks)

	lastMsg := int64(-1)
	firstMsg := int64(-1)
	for _, b := range reqBlocks {
		switch {
		case b.BlockType == "tool_def":
			var t struct {
				Name        string                 `json:"name"`
				Description string                 `json:"description"`
				InputSchema map[string]interface{} `json:"input_schema"`
			}
			if b.Captured && json.Unmarshal([]byte(b.Body), &t) == nil {
				out.Request.Tools = append(out.Request.Tools, types.Tool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
			} else {
				out.Uncaptured++
			}
			continue
		case b.Role == "system" && b.MsgIndex == 0:
			out.Request.SystemPrompt = b.Body
			continue
		}

		cb := out.block(b)
		msgs := out.Request.Messages
		if len(msgs) == 0 || b.MsgIndex != lastMsg {
			if lastMsg >= 0 && b.MsgIndex > lastMsg+1 {
				out.EmptyMessages += int(b.MsgIndex - lastMsg - 1)
			}
			if firstMsg < 0 {
				firstMsg = b.MsgIndex
			}
			out.Request.Messages = append(msgs, types.Message{Role: b.Role})
			lastMsg = b.MsgIndex
		}
		m := &out.Request.Messages[len(out.Request.Messages)-1]
		m.Content = append(m.Content, cb)
	}
	// Messages start at 1 after a system prompt, at 0 without one.
	start := int64(0)
	if out.Request.SystemPrompt != "" {
		start = 1
	}
	if firstMsg > start {
		out.EmptyMessages += int(firstMsg - start)
	}

	for _, b := range respBlocks {
		out.Response = append(out.Response, out.block(b))
	}
	return out
}

// block is blockBody's inverse for one stored block.
func (out *Rebuilt) block(b ContentBlock) types.ContentBlock {
	if !b.Captured {
		out.Uncaptured++
		return types.ContentBlock{Type: "text", Text: NotStored + ": " + b.BlockType + " block>"}
	}
	switch b.BlockType {
	case "text":
		return types.ContentBlock{Type: "text", Text: b.Body}
	case "thinking":
		out.Thinking++
		return types.ContentBlock{Type: "thinking", Text: b.Body, Signature: NotStored + ">"}
	case "tool_use":
		var v struct {
			ID    string                 `json:"id"`
			Name  string                 `json:"name"`
			Input map[string]interface{} `json:"input"`
		}
		_ = json.Unmarshal([]byte(b.Body), &v)
		return types.ContentBlock{Type: "tool_use", ToolUseID: v.ID, ToolName: v.Name, ToolInput: v.Input}
	case "tool_result":
		var v struct {
			ForID   string `json:"for_id"`
			Content string `json:"content"`
			IsError bool   `json:"is_error"`
		}
		_ = json.Unmarshal([]byte(b.Body), &v)
		return types.ContentBlock{Type: "tool_result", ToolResultForID: v.ForID, ToolResult: v.Content, ToolIsError: v.IsError}
	case "attachment":
		out.Attachments++
		var v struct {
			MediaType string `json:"media_type"`
			Name      string `json:"name"`
			IsURL     bool   `json:"is_url"`
			Payload   string `json:"payload_sha256"`
		}
		_ = json.Unmarshal([]byte(b.Body), &v)
		what := "payload"
		if v.IsURL {
			what = "URL"
		}
		short := v.Payload
		if len(short) > 12 {
			short = short[:12]
		}
		cb := types.AttachmentBlock(v.MediaType, NotStored+": "+what+", sha256 "+short+"…>", b.Name, v.IsURL)
		// The image/document choice is not stored; the media type is the only
		// hint left, as IsImage itself falls back to.
		cb.Image = strings.HasPrefix(v.MediaType, "image/")
		return cb
	default:
		out.Uncaptured++
		return types.ContentBlock{Type: "text", Text: NotStored + ": " + b.BlockType + " block>"}
	}
}
