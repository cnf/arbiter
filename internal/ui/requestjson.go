package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gorilla/mux"

	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/internal/translator"
	"github.com/cnf/arbiter/pkg/types"
)

// requestJSONView is the "request-json" fragment (#119): one request rebuilt
// from the store as the JSON its client sent, and the reply as the client got
// it, with the gaps the store cannot fill listed beside it.
type requestJSONView struct {
	ID     int64
	Format string
	// Note explains an empty view: nothing captured, an unknown format.
	Note string

	// Guardrailed is whether a pre-guardrail rewrote this request, so the
	// "after guardrails" tab is worth offering. AsSent is which one is shown.
	Guardrailed bool
	AsSent      bool

	// Request and Response are the rebuilt bodies as rendered tokens, each
	// stored block wrapped as a node linked to the turn it entered the
	// conversation on (renderJSON).
	Request  []jsonTok
	Response []jsonTok
	// Stream is whether the client got the reply as an SSE stream; Response
	// is then the equivalent single body.
	Stream bool

	Missing []string
}

// RequestJSONHandler handles GET /admin/ui/requests/{id}/json: the fragment
// the transcript inspector's "JSON" button opens. ?view=guardrailed shows the
// request as pre-guardrails left it; the default is what the client sent.
func (h *Handler) RequestJSONHandler(w http.ResponseWriter, r *http.Request) {
	if h.reader == nil {
		h.fail(w, r, http.StatusServiceUnavailable, storeDisabledNote)
		return
	}
	id, err := strconv.ParseInt(mux.Vars(r)["id"], 10, 64)
	if err != nil || id < 1 {
		h.fail(w, r, http.StatusBadRequest, "request id must be a positive integer")
		return
	}
	row, ok, err := h.reader.GetRequest(r.Context(), id)
	if err != nil {
		h.logger.LogError(r.Context(), "error", err, map[string]interface{}{"phase": "admin_ui_request_json"})
		h.fail(w, r, http.StatusInternalServerError, "query failed: "+err.Error())
		return
	}
	if !ok {
		h.fail(w, r, http.StatusNotFound, "no request with that id")
		return
	}
	asSent := r.URL.Query().Get("view") != "guardrailed"
	blocks, guardrailed, err := h.reader.ContentForRequest(r.Context(), id, asSent)
	if err != nil {
		h.logger.LogError(r.Context(), "error", err, map[string]interface{}{"phase": "admin_ui_request_json"})
		h.fail(w, r, http.StatusInternalServerError, "query failed: "+err.Error())
		return
	}
	var alt map[string]string
	if guardrailed {
		other, _, err := h.reader.ContentForRequest(r.Context(), id, !asSent)
		if err != nil {
			h.logger.LogError(r.Context(), "warn", err, map[string]interface{}{"phase": "admin_ui_request_json_alt"})
		}
		alt = counterparts(blocks, other)
	}
	view := buildRequestJSON(row, blocks, h.blockOrigins(r.Context(), row, blocks, alt),
		h.providerType(row.Provider) == "anthropic")
	view.Guardrailed, view.AsSent = guardrailed, asSent || !guardrailed
	h.exec(w, r, h.fragments, "fragments", "request-json", view)
}

// buildRequestJSON rebuilds the client's request and the reply it got.
// cacheSeparate is types.Usage.CacheSeparate for the row's provider.
func buildRequestJSON(row store.RequestDetail, blocks []store.ContentBlock, l *linker, cacheSeparate bool) requestJSONView {
	view := requestJSONView{ID: row.ID, Format: row.Format, Stream: row.Stream}
	if len(blocks) == 0 {
		view.Note = "no content was captured for this request: storage.capture_content was off when it arrived, or its content is past storage.content_ttl"
		return view
	}
	rb := store.RebuildRequest(blocks)
	req := rb.Request
	req.OriginalFormat = row.Format
	// The model the client named: the alias when it named one, else the
	// recorded model (the same choice the dry-run prefill makes).
	req.Model = row.AliasUsed
	if req.Model == "" {
		req.Model = row.Model
	}
	req.Stream = row.Stream
	req.OutputEffort = row.ClientEffort
	req.Thinking = parseThinkingLabel(row.ClientThinking)

	resp := &types.NormalizedResponse{
		Content:    rb.Response,
		StopReason: row.StopReason,
		Model:      firstNonEmpty(row.ActualModel, row.Model),
		TraceID:    row.TraceID,
		Usage: types.Usage{
			InputTokens: int(row.InputTokens), OutputTokens: int(row.OutputTokens),
			CacheRead: int(row.CacheReadTokens), CacheWrite: int(row.CacheWriteTokens),
			CacheSeparate: cacheSeparate,
		},
	}
	created := int64(0)
	if t, ok := parseTS(firstNonEmpty(row.ArrivalTs, row.Ts)); ok {
		created = t.Unix()
	}

	var reqBody, respBody interface{}
	var err error
	switch row.Format {
	case "anthropic":
		reqBody, respBody, err = anthropicJSON(req, resp)
	case "openai":
		reqBody, respBody, err = openAIJSON(req, resp, created)
	case "responses":
		reqBody, respBody, err = responsesJSON(req, resp, created)
	default:
		view.Note = fmt.Sprintf("request format %q has no JSON rebuild", row.Format)
		return view
	}
	if err != nil {
		view.Note = "could not rebuild this request: " + err.Error()
		return view
	}
	view.Request = renderJSON(reqBody, l)
	if len(rb.Response) > 0 {
		view.Response = renderJSON(respBody, l)
	}
	view.Missing = missingFields(row.Format, rb)
	return view
}

// anthropicJSON encodes a request and reply on the Anthropic Messages wire.
// The encoder is the upstream one, so what it adds for Arbiter's own upstream
// call is taken back out: cache_control markers (Arbiter places its own), and
// the default max_tokens, which the client must have sent but the store does
// not keep.
func anthropicJSON(req *types.NormalizedRequest, resp *types.NormalizedResponse) (interface{}, interface{}, error) {
	t := translator.NewDefaultTranslator()
	wire, err := t.NormalizedToAnthropicRequest(req)
	if err != nil {
		return nil, nil, err
	}
	reqBody, err := generic(wire)
	if err != nil {
		return nil, nil, err
	}
	stripKey(reqBody, "cache_control")
	if m, ok := reqBody.(map[string]interface{}); ok {
		m["max_tokens"] = store.NotStored + ">"
	}
	out, err := t.FromNormalized(resp, "anthropic")
	if err != nil {
		return nil, nil, err
	}
	respBody, err := generic(out)
	return reqBody, respBody, err
}

// openAIJSON encodes on the Chat Completions wire. stream_options is
// dropped: Arbiter adds it for its own upstream call whether or not the
// client sent one, so leaving it in would show something the client may never
// have written.
func openAIJSON(req *types.NormalizedRequest, resp *types.NormalizedResponse, created int64) (interface{}, interface{}, error) {
	t := translator.NewDefaultTranslator()
	wire, err := t.NormalizedToOpenAIRequest(req)
	if err != nil {
		return nil, nil, err
	}
	wire.StreamOptions = nil
	reqBody, err := generic(wire)
	if err != nil {
		return nil, nil, err
	}
	out, err := t.FromNormalized(resp, "openai")
	if err != nil {
		return nil, nil, err
	}
	respBody, err := generic(out)
	if m, ok := respBody.(map[string]interface{}); ok && created > 0 {
		m["created"] = created
	}
	return reqBody, respBody, err
}

// responsesJSON encodes on the Responses wire. The tool kinds come from the
// original body, which is not stored, so every tool is a plain function (#119
// decision: listed as missing rather than stored).
func responsesJSON(req *types.NormalizedRequest, resp *types.NormalizedResponse, created int64) (interface{}, interface{}, error) {
	wire, err := translator.NormalizedToResponsesRequest(req, nil)
	if err != nil {
		return nil, nil, err
	}
	reqBody, err := generic(wire)
	if err != nil {
		return nil, nil, err
	}
	respBody, err := generic(translator.NormalizedToResponses(resp, resp.TraceID, created, nil))
	return reqBody, respBody, err
}

// missingFields lists what the rebuilt JSON cannot show: fields Arbiter never
// records, and the counted gaps of this request's own blocks.
func missingFields(format string, rb store.Rebuilt) []string {
	var out []string
	if rb.Attachments > 0 {
		out = append(out, fmt.Sprintf("%d attachment payload(s): only media type, name and a hash are stored", rb.Attachments))
	}
	if rb.Thinking > 0 {
		out = append(out, fmt.Sprintf("%d thinking signature(s): the text is stored, the signature is not", rb.Thinking))
	}
	if rb.Uncaptured > 0 {
		out = append(out, fmt.Sprintf("%d block(s) stored by hash only, shown as placeholders", rb.Uncaptured))
	}
	if rb.EmptyMessages > 0 {
		out = append(out, fmt.Sprintf("%d message(s) with no content are left out (empty blocks are not stored)", rb.EmptyMessages))
	}
	common := []string{
		"temperature, top_p and stop sequences: not recorded",
		"tool_choice and metadata: not recorded",
		"model: the alias the client named, or the model Arbiter recorded; a variant suffix on a literal model is not kept",
		"field order, whitespace, and any field Arbiter does not parse",
	}
	switch format {
	case "anthropic":
		out = append(out,
			"max_tokens: not recorded",
			"cache_control markers the client set: not recorded",
			"system: shown as one text block; whether the client sent a string or several blocks is not kept",
			"top_k: not recorded",
		)
	case "openai":
		out = append(out,
			"max_tokens / max_completion_tokens: not recorded",
			"stream_options: not recorded",
			"system messages: several are joined into one, and shown first",
			"tool results are shown as role \"tool\" messages right where they were read; their exact placement among other parts is not kept",
		)
	case "responses":
		out = append(out,
			"tool kinds: custom and namespaced tools are shown as plain functions, and their calls as function_call items",
			"reasoning items, hosted tools (web_search and the like), parallel_tool_calls, include, prompt_cache_key and store: not recorded",
			"max_output_tokens: not recorded",
			"instructions: several developer/system messages are joined into one",
		)
	}
	return append(out, common...)
}

// parseThinkingLabel reverses types.ThinkingLabel ("adaptive", "enabled
// (budget 8000)"), the only form the client's thinking block is stored in.
func parseThinkingLabel(label string) *types.AnthropicThinking {
	if label == "" {
		return nil
	}
	t := &types.AnthropicThinking{Type: label}
	if i := strings.Index(label, " (budget "); i > 0 {
		t.Type = label[:i]
		n, _ := strconv.Atoi(strings.TrimSuffix(label[i+len(" (budget "):], ")"))
		t.BudgetTokens = n
	}
	return t
}

// generic round-trips v through JSON so the encoders' MarshalJSON shapes are
// applied and the result can be edited as plain maps.
func generic(v interface{}) (interface{}, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out interface{}
	return out, json.Unmarshal(b, &out)
}

// stripKey deletes key from every object in v, at any depth.
func stripKey(v interface{}, key string) {
	switch x := v.(type) {
	case map[string]interface{}:
		delete(x, key)
		for _, c := range x {
			stripKey(c, key)
		}
	case []interface{}:
		for _, c := range x {
			stripKey(c, key)
		}
	}
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}

// blockOrigins links each block of a request to the turn it entered the
// conversation on. This request's own parts (system prompt, tool definitions,
// its newest message, its reply) are the ones its inspector shows, so they
// link here; every earlier message links to the first turn of the same thread
// that carried it. A failed lookup degrades to linking everything here.
func (h *Handler) blockOrigins(ctx context.Context, row store.RequestDetail, blocks []store.ContentBlock, alt map[string]string) *linker {
	newest := int64(-1)
	for _, b := range blocks {
		if b.Direction == "request" && b.BlockType != "tool_def" && b.MsgIndex > newest {
			newest = b.MsgIndex
		}
	}
	own := func(b store.ContentBlock) bool {
		return b.Direction == "response" || b.BlockType == "tool_def" || b.Role == "system" || b.MsgIndex == newest
	}
	var earlier []string
	for _, b := range blocks {
		if !own(b) && b.Captured {
			earlier = append(earlier, b.Hash)
		}
	}
	origin := map[string]int64{}
	if len(earlier) > 0 {
		first, err := h.reader.FirstSeen(ctx, row.SessionKey, row.ThreadKey, row.ID, earlier)
		if err != nil {
			h.logger.LogError(ctx, "warn", err, map[string]interface{}{"phase": "admin_ui_request_json_origin"})
		}
		if first != nil {
			origin = first
		}
	}
	for _, b := range blocks {
		if own(b) {
			origin[b.Hash] = row.ID
		}
	}
	var ids []int64
	seen := map[int64]bool{}
	for _, id := range origin {
		if id != row.ID && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	seq, err := h.reader.TurnNumbers(ctx, row.SessionKey, ids)
	if err != nil {
		h.logger.LogError(ctx, "warn", err, map[string]interface{}{"phase": "admin_ui_request_json_seq"})
	}
	return newLinker(blocks, row.ID, origin, seq, alt)
}

// counterparts maps each request block's hash to the hash of the block at the
// same (msg_index, position) in the other view, where the two differ: the
// blocks a pre-guardrail rewrote.
func counterparts(shown, other []store.ContentBlock) map[string]string {
	type key struct{ msg, pos int64 }
	at := map[key]string{}
	for _, b := range other {
		if b.Direction != "response" {
			at[key{b.MsgIndex, b.Position}] = b.Hash
		}
	}
	out := map[string]string{}
	for _, b := range shown {
		if b.Direction == "response" {
			continue
		}
		if h, ok := at[key{b.MsgIndex, b.Position}]; ok && h != b.Hash {
			out[b.Hash] = h
		}
	}
	return out
}
