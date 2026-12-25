package upstream

import (
	"encoding/json"
	"errors"
	"net/http"
	"sync"

	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// reasoningMemory keeps the encrypted reasoning a Responses upstream returned
// with its tool calls, so it can be sent back with them on the next request
// (#141). Without it the model starts its reasoning over after every tool
// call. Clients cannot carry it: their formats have no field for it.
//
// It is keyed by provider and tool call id, which clients do send back. The
// reasoning of a turn without a tool call has no such key and is not kept.
//
// In memory only: a restart costs the reasoning so far, nothing else.
type reasoningMemory struct {
	mu    sync.Mutex
	calls map[string]callReasoning
	order []string // keys, oldest first
	bytes int
	max   int
}

// callReasoning is what preceded one tool call: lead came before the turn's
// text, before between the text and the call. The API drops reasoning whose
// place in the history changed, so each goes back where it was.
type callReasoning struct {
	lead, before []json.RawMessage
}

func (c callReasoning) size() int {
	n := 0
	for _, list := range [][]json.RawMessage{c.lead, c.before} {
		for _, it := range list {
			n += len(it)
		}
	}
	return n
}

// reasoningMemoryMax bounds the kept items; past it the oldest are dropped.
const reasoningMemoryMax = 64 << 20

func newReasoningMemory(limit int) *reasoningMemory {
	return &reasoningMemory{calls: map[string]callReasoning{}, max: limit}
}

// sharedReasoning is process-wide because a config reload builds a new
// HTTPClient, and saving the config must not interrupt a conversation.
var sharedReasoning = newReasoningMemory(reasoningMemoryMax)

func reasoningKey(provider, callID string) string { return provider + "\x00" + callID }

// record keeps the reasoning in one reply's output items.
func (m *reasoningMemory) record(provider string, output []types.ResponsesReplyItem) {
	var lead, pending []json.RawMessage
	for _, it := range output {
		switch it.Type {
		case "reasoning":
			if it.EncryptedContent == "" {
				continue
			}
			summary := it.Summary
			if len(summary) == 0 {
				summary = json.RawMessage("[]")
			}
			raw, err := json.Marshal(map[string]interface{}{
				"type": "reasoning", "id": it.ID, "summary": summary, "encrypted_content": it.EncryptedContent,
			})
			if err == nil {
				pending = append(pending, raw)
			}
		case "message":
			lead, pending = append(lead, pending...), nil
		case "function_call":
			if it.CallID != "" && len(lead)+len(pending) > 0 {
				m.put(reasoningKey(provider, it.CallID), callReasoning{lead: lead, before: pending})
			}
			lead, pending = nil, nil
		}
	}
}

func (m *reasoningMemory) put(key string, c callReasoning) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if old, ok := m.calls[key]; ok {
		m.bytes -= old.size()
	} else {
		m.order = append(m.order, key)
	}
	m.calls[key] = c
	m.bytes += c.size()
	for m.bytes > m.max && len(m.order) > 0 {
		m.drop(m.order[0])
		m.order = m.order[1:]
	}
}

func (m *reasoningMemory) drop(key string) {
	m.bytes -= m.calls[key].size()
	delete(m.calls, key)
}

// forget drops the given keys.
func (m *reasoningMemory) forget(keys []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	gone := map[string]bool{}
	for _, k := range keys {
		gone[k] = true
		m.drop(k)
	}
	kept := m.order[:0]
	for _, k := range m.order {
		if !gone[k] {
			kept = append(kept, k)
		}
	}
	m.order = kept
}

// replay puts the kept reasoning back into a request's input, and returns the
// keys it used.
func (m *reasoningMemory) replay(provider string, input json.RawMessage) (json.RawMessage, []string) {
	var items []json.RawMessage
	if json.Unmarshal(input, &items) != nil {
		return input, nil
	}
	var used []string
	out := make([]json.RawMessage, 0, len(items))
	afterText := false // the last item in out is the assistant's text
	for _, raw := range items {
		var it struct {
			Type   string `json:"type"`
			Role   string `json:"role"`
			CallID string `json:"call_id"`
		}
		_ = json.Unmarshal(raw, &it)
		if it.Type == "function_call" {
			key := reasoningKey(provider, it.CallID)
			m.mu.Lock()
			c, ok := m.calls[key]
			m.mu.Unlock()
			if ok {
				used = append(used, key)
				if afterText {
					text := out[len(out)-1]
					out = append(append(out[:len(out)-1], c.lead...), text)
				} else {
					out = append(out, c.lead...)
				}
				out = append(out, c.before...)
			}
		}
		out = append(out, raw)
		afterText = it.Type == "message" && it.Role == "assistant"
	}
	if len(used) == 0 {
		return input, nil
	}
	b, err := json.Marshal(out)
	if err != nil {
		return input, nil
	}
	return b, used
}

// withReasoning adds the memory to a Responses wire: kept reasoning goes into
// the request, and a finished reply's is kept. used receives the keys sent.
// Other wires are returned as they are.
func (c *HTTPClient) withReasoning(provider string, wf wireFormat, used *[]string) wireFormat {
	if wf.path != responsesWire.path {
		return wf
	}
	toWire, fromWire := wf.toWire, wf.fromWire
	wf.toWire = func(t Translator, req *types.NormalizedRequest) (any, error) {
		body, err := toWire(t, req)
		if rr, ok := body.(*types.ResponsesRequest); ok && err == nil {
			rr.Input, *used = c.reasoning.replay(provider, rr.Input)
		}
		return body, err
	}
	wf.fromWire = func(t Translator, body []byte) (*types.NormalizedResponse, error) {
		resp, err := fromWire(t, body)
		if err == nil {
			var reply types.ResponsesReply
			if json.Unmarshal(body, &reply) == nil {
				c.reasoning.record(provider, reply.Output)
			}
		}
		return resp, err
	}
	return wf
}

// reasoningRefused reports whether err is the upstream refusing encrypted
// reasoning it was sent, as it does after a change of organization or key.
// The request is fine without it.
func reasoningRefused(err error) bool {
	var ue *arbitererrors.UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != http.StatusBadRequest {
		return false
	}
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	return json.Unmarshal([]byte(ue.Message), &body) == nil && body.Error.Code == "invalid_encrypted_content"
}
