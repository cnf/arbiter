package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/internal/translator"
	"github.com/cnf/arbiter/internal/upstream"
	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// toolCallAccum reassembles one streamed tool call from its fragments: an
// identity fragment (id, name) on content_block_start/the first delta, then
// zero or more argument fragments concatenated in arrival order — the same
// by-index concatenation an OpenAI client is contractually required to do,
// done here one layer down so the stored row has the same call an executed
// client would have made.
type toolCallAccum struct {
	id, name, args string
}

// accumulateToolCall folds one stream event into the per-index tool-call
// accumulator, growing the slice as needed (so a gap — an index skipped because that block produced no delta —
// stays a nil entry rather than shifting a later call into the wrong slot).
func accumulateToolCall(calls []*toolCallAccum, evt *types.NormalizedStreamEvent) []*toolCallAccum {
	if evt.ToolCallIndex >= len(calls) {
		calls = append(calls, make([]*toolCallAccum, evt.ToolCallIndex-len(calls)+1)...)
	}
	if calls[evt.ToolCallIndex] == nil {
		calls[evt.ToolCallIndex] = &toolCallAccum{}
	}
	call := calls[evt.ToolCallIndex]
	if evt.ToolCallID != "" {
		call.id = evt.ToolCallID
	}
	if evt.ToolCallName != "" {
		call.name = evt.ToolCallName
	}
	call.args += evt.ToolCallArgs
	return calls
}

type streamContentKey struct {
	index int
	kind  string
}

type streamContentBlock struct {
	kind          string
	text          string
	toolCallIndex int
}

// streamContentCapture accumulates text, reasoning and tool calls in the order
// each logical block first appears in the stream. Text/reasoning deltas for one
// block are concatenated, while a tool call's id/name/arguments share one block.
type streamContentCapture struct {
	blocks     []*streamContentBlock
	textBlocks map[streamContentKey]*streamContentBlock
	toolBlocks map[int]*streamContentBlock
	toolCalls  []*toolCallAccum
}

func newStreamContentCapture() *streamContentCapture {
	return &streamContentCapture{
		textBlocks: make(map[streamContentKey]*streamContentBlock),
		toolBlocks: make(map[int]*streamContentBlock),
	}
}

func (c *streamContentCapture) appendText(index int, kind, text string) {
	if text == "" {
		return
	}
	key := streamContentKey{index: index, kind: kind}
	block := c.textBlocks[key]
	if block == nil {
		block = &streamContentBlock{kind: kind}
		c.textBlocks[key] = block
		c.blocks = append(c.blocks, block)
	}
	block.text += text
}

func (c *streamContentCapture) appendToolCall(evt *types.NormalizedStreamEvent) {
	c.toolCalls = accumulateToolCall(c.toolCalls, evt)
	block := c.toolBlocks[evt.ToolCallIndex]
	if block == nil {
		block = &streamContentBlock{kind: "tool_use", toolCallIndex: evt.ToolCallIndex}
		c.toolBlocks[evt.ToolCallIndex] = block
		c.blocks = append(c.blocks, block)
	}
}

// streamedToolCallNames lists the tool names accumulated from a stream, same
// shape as toolCallNames on the non-streaming path, so the reader/UI need no
// changes to read a streamed row's tool_calls_json.
func streamedToolCallNames(calls []*toolCallAccum) []string {
	var names []string
	for _, c := range calls {
		if c != nil && c.name != "" {
			names = append(names, c.name)
		}
	}
	return names
}

// capturedStreamBlocks turns accumulated stream content into capture blocks of
// the same shape as CaptureResponse: assistant text and reasoning are stored as
// separate blocks, and each tool call carries its reassembled arguments.
// Position is the order each block first appeared in the stream; this keeps
// text, reasoning and tool calls from colliding even though ToolCallIndex is a
// distinct index space from BlockIndex on the OpenAI-origin path (parallel
// tool calls number 0,1,2... while the single candidate's BlockIndex is always
// 0). Empty text entries are skipped rather than stored as an empty block that
// would dedup against every other empty block. A tool call's arguments are
// best-effort JSON: if the accumulated fragments don't parse (a stream that
// ended mid-argument), the call is stored with a nil input rather than
// dropped — the id/name are still worth having.
func capturedStreamBlocks(capture *streamContentCapture) []store.Block {
	var out []store.Block
	for position, block := range capture.blocks {
		if block.kind != "tool_use" {
			if block.text == "" {
				continue
			}
			out = append(out, store.Block{
				Kind:     block.kind,
				Body:     []byte(block.text),
				Role:     "assistant",
				MsgIndex: 0,
				Position: position,
			})
			continue
		}

		call := capture.toolCalls[block.toolCallIndex]
		if call == nil || (call.id == "" && call.name == "") {
			continue
		}
		var input map[string]interface{}
		if call.args != "" {
			_ = json.Unmarshal([]byte(call.args), &input) // best-effort; nil on failure
		}
		canonical, err := json.Marshal(struct {
			ID    string                 `json:"id"`
			Name  string                 `json:"name"`
			Input map[string]interface{} `json:"input"`
		}{call.id, call.name, input})
		if err != nil {
			continue
		}
		out = append(out, store.Block{
			Kind:     "tool_use",
			Body:     canonical,
			Role:     "assistant",
			MsgIndex: 0,
			Position: position,
		})
	}
	return out
}

// contentOrNil returns a pointer to the capture, or nil when there is nothing
// to store, so the Event carries no content field at all in the common case
// (capture off, or nothing extracted) rather than an empty non-nil value.
func contentOrNil(c store.CapturedContent) *store.CapturedContent {
	if c.Empty() {
		return nil
	}
	return &c
}

// aliasName reports the alias the client named, if req.Model resolves to one.
// Empty when the client named a literal model or nothing at all.
func (p *Pipeline) aliasName(model string) string {
	if p.aliasResolver != nil && p.aliasResolver.Has(model) {
		return model
	}
	return ""
}

// toolCallNames lists the tool names a response invoked, preserving order.
func toolCallNames(blocks []types.ContentBlock) []string {
	var names []string
	for _, b := range blocks {
		if b.Type == "tool_use" && b.ToolName != "" {
			names = append(names, b.ToolName)
		}
	}
	return names
}

// computeCost fills in cost from the static catalog when the upstream reported
// none (plain Anthropic/OpenAI report nothing; OpenRouter reports a real
// figure). A provider-reported cost is authoritative and left untouched.
// Cache-read and cache-write tokens are priced at the catalog's cache rates
// when it states them; a model with no cache pricing data (CacheReadCostPerMTok
// and CacheWriteCostPerMTok both 0) prices its cache tokens at 0, same as
// before these fields existed — this is a deliberate "unstated, not free"
// choice, not an estimate. On the OpenAI wire they are part of the input
// tokens, so there they stay at the input rate instead.
func (p *Pipeline) computeCost(provider, model string, usage types.Usage) float64 {
	if usage.CostUSD > 0 || p.costCatalog == nil {
		return usage.CostUSD
	}
	mc, ok := p.costCatalog.Lookup(provider, model)
	if !ok {
		return 0
	}
	const perMTok = 1_000_000.0
	// The OpenAI wire's input tokens include the cached ones, so those with a
	// rate of their own below would be paid for twice (#142). More cached
	// than input tokens means a proxy reported them separately after all.
	if translator.WireOf(p.providers[provider].Type) == translator.WireOf("openai") &&
		usage.CacheRead+usage.CacheWrite <= usage.InputTokens {
		if mc.CacheReadCostPerMTok > 0 {
			usage.InputTokens -= usage.CacheRead
		}
		if mc.CacheWriteCostPerMTok > 0 {
			usage.InputTokens -= usage.CacheWrite
		}
	}
	return (float64(usage.InputTokens)*mc.InputCostPerMTok +
		float64(usage.OutputTokens)*mc.OutputCostPerMTok +
		float64(usage.CacheRead)*mc.CacheReadCostPerMTok +
		float64(usage.CacheWrite)*mc.CacheWriteCostPerMTok) / perMTok
}

// isGeneratedContent reports whether a stream event carries model output.
func isGeneratedContent(evt *types.NormalizedStreamEvent) bool {
	return evt.TextDelta != "" || evt.Reasoning != "" || evt.ToolCallName != "" ||
		evt.ToolCallArgs != "" || evt.DeltaType == "tool_use_delta"
}

// sinceSentMs is a non-streamed call's time at the provider that answered
// (#146), taken as soon as its reply is in. At least 1 once sent, because 0
// means not measured; 0 when nothing was served.
func sinceSentMs(sentAt time.Time) int64 {
	if sentAt.IsZero() {
		return 0
	}
	return max(1, time.Since(sentAt).Milliseconds())
}

// ttftMs is the time from sending the request upstream to its first generated
// token. Measured from the successful attempt's send, not from arrival, so
// classification and failed fallback attempts are not charged to the model
// that answered; arrival is the fallback when the send time is unknown. 0
// means no token arrived (an empty or failed stream) and is stored as NULL.
func ttftMs(sentAt, arrival, first time.Time) int64 {
	if first.IsZero() {
		return 0
	}
	if sentAt.IsZero() {
		sentAt = arrival
	}
	ms := first.Sub(sentAt).Milliseconds()
	if ms < 1 {
		ms = 1
	}
	return ms
}

// executeStream handles streaming requests. It returns a channel of normalized
// stream events that the HTTP handler will translate and send to the client.
func (p *Pipeline) executeStream(ctx context.Context, traceID string, route types.Route, req *types.NormalizedRequest, sessionKey, promptHash string, hasKey bool, sig types.Signals, start time.Time, content store.CapturedContent, charEstimate int) (interface{}, error) {
	headers := headersFromContext(ctx)
	// Send the request upstream (with fallback/retry handling) and get the
	// event channel. A 429/5xx fails SendStream synchronously — the HTTP
	// status is known before any SSE bytes flow — so fallback works exactly
	// as on the non-streaming path.
	_, eventChan, errChan, served, err := p.tryUpstream(ctx, route, req)
	if err != nil {
		p.logger.LogError(ctx, "error", err, map[string]interface{}{"provider": route.Provider})
		on, origin := failedOn(route, served, err)
		p.recordClient(req, on.Provider, store.Event{
			TraceID:              traceID,
			SessionKey:           sessionKey,
			ThreadKey:            req.ThreadKey,
			Format:               req.OriginalFormat,
			Provider:             on.Provider,
			Model:                on.Model,
			AliasUsed:            p.aliasName(req.Model),
			RoutingRationale:     on.Rationale,
			RouteSource:          on.Source,
			FailedAttempts:       on.Failed,
			PinOriginJSON:        encodeOrigin(on.PinOrigin),
			Domain:               sig.Domain,
			RequestKind:          sig.RequestKind,
			Difficulty:           sig.Difficulty,
			Workload:             sig.Workload,
			Confidence:           sig.Confidence,
			RequiredCapabilities: sig.RequiredCapabilities,
			Tags:                 sig.Tags,
			ClientEffort:         sig.ClientEffort,
			ArrivalTs:            start,
			LatencyMs:            time.Since(start).Milliseconds(),
			StatusCode:           upstreamFailureStatus(err),
			Error:                err.Error(),
			ErrorOrigin:          origin,
			Stream:               true,
			Content:              contentOrNil(content),
			Headers:              headers,
			ReplyHeaders:         upstream.ReplyHeadersFrom(ctx).Get(),
		})
		return nil, err
	}
	if hasKey && p.pinsRoute(sig.RequestKind, route) {
		p.affinity.pinShaped(ctx, sessionKey, promptHash, req.Model, sig.RequestKind, req.Shaping, pinOriginFor(traceID, served), served.Provider, served.Model, p.cacheTTLFor(served.Provider))
	}

	// Forward upstream events, stamping each with the trace ID — the
	// equivalent of resp.TraceID on the non-streaming path — and the model
	// actually serving the request (upstream-reported when the upstream says
	// so on message_start, the routed model otherwise). Also accumulates
	// usage from stream events and logs the upstream call once (with latency)
	// when the stream ends, mirroring the non-streaming path's LogUpstream.
	//
	// The stream's terminal status is not assumed to be 200: errChan carries
	// the read goroutine's outcome, so a stream that dies mid-flight records
	// the failure rather than an optimistic success. Recording happens after
	// the event channel drains, where both usage and the terminal error are
	// known.
	//
	// With post-guardrails configured the reply is held back whole instead:
	// text already sent cannot be taken back (#152). relay then runs before
	// this function returns, so a refused reply, or a stream that broke off,
	// gets a real HTTP status rather than a 200 that ends early.
	out := make(chan *types.NormalizedStreamEvent)
	hold := len(p.postGuardrails) > 0
	var held []*types.NormalizedStreamEvent
	relay := func() error {
		streamStart := time.Now()
		var usage types.Usage
		// actualModel captures the upstream's own reported model before the
		// fallback below overwrites an absent one with served.Model — same
		// reasoning as the non-streaming path's actualModel.
		var actualModel string
		// contentCapture accumulates text deltas, reasoning deltas and
		// tool-call fragments (see toolCallAccum) so the streamed response body
		// can be captured after the fact, in the block order the client saw. A
		// streamed tool call thereby gets the same recorded row
		// (tool_calls_json, captured tool_use block) as the non-streaming path.
		contentCapture := newStreamContentCapture()
		// stopReason is the last normalized terminal reason the upstream sent.
		var stopReason string
		// firstTokenAt is when the first generated content arrived (#67):
		// text, reasoning or a tool call — whatever the model produced first.
		// Framing events (message_start, block starts, signatures, usage)
		// are not tokens and don't count.
		var firstTokenAt time.Time
		for evt := range eventChan {
			evt.TraceID = traceID
			if firstTokenAt.IsZero() && isGeneratedContent(evt) {
				firstTokenAt = time.Now()
			}
			if evt.MessageModel != "" && evt.MessageModel != served.Model && actualModel == "" {
				actualModel = evt.MessageModel
			}
			if evt.MessageModel == "" {
				evt.MessageModel = served.Model
			}
			if evt.InputTokens > 0 {
				usage.InputTokens = evt.InputTokens
			}
			if evt.MessageStopReason != "" {
				stopReason = evt.MessageStopReason
			}
			if evt.OutputTokens > 0 {
				usage.OutputTokens = evt.OutputTokens
			}
			// Cache counters and provider-reported cost arrive on the usage
			// event; copying them here is what makes a streamed row show real
			// token counts and let a cache-affinity check be read off the store.
			if evt.CacheReadTokens > 0 {
				usage.CacheRead = evt.CacheReadTokens
			}
			if evt.CacheWriteTokens > 0 {
				usage.CacheWrite = evt.CacheWriteTokens
			}
			if evt.CacheSeparate {
				usage.CacheSeparate = true
			}
			if evt.CostUSD > 0 {
				usage.CostUSD = evt.CostUSD
			}
			// Anthropic's message_delta — the event this stream's OpenAI-wire
			// translation actually attaches Usage to — carries only
			// OutputTokens; InputTokens and both cache counters exist ONLY
			// on message_start, an earlier, separate event. An OpenAI-format
			// client (Hermes) reads its whole usage picture off one chunk,
			// so without this backfill it saw prompt_tokens=0 on every
			// relayed Claude stream — a bigger gap than the missing cache
			// breakdown alone, and one a naive cache-percentage fix would
			// have made worse (a real cache count over a fabricated zero
			// denominator). The OpenAI-compatible upstream's own terminal
			// "usage" event already carries every field on itself, so this
			// backfill is a same-value no-op there — restricted to these two
			// types precisely because they are the only ones an OpenAI
			// client reads Usage from; touching any other type would risk
			// stamping stale totals onto an event that has no Usage field to
			// carry them in the first place.
			if evt.Type == "message_delta" || evt.Type == "usage" {
				evt.InputTokens = usage.InputTokens
				evt.CacheReadTokens = usage.CacheRead
				evt.CacheWriteTokens = usage.CacheWrite
				evt.CacheSeparate = usage.CacheSeparate
			}
			if evt.Reasoning != "" {
				contentCapture.appendText(evt.BlockIndex, "thinking", evt.Reasoning)
			}
			if evt.TextDelta != "" {
				contentCapture.appendText(evt.BlockIndex, "text", evt.TextDelta)
			}
			// A tool call's identity (id, name) arrives on content_block_start
			// (Anthropic) or the first tool_use_delta chunk (OpenAI); every
			// later fragment carries only the index and a slice of arguments.
			// evt.ToolCallID/Name/Args are unset on non-tool-call events, so
			// this only fires for the events that actually carry a call.
			if evt.ToolCallID != "" || evt.ToolCallName != "" || evt.DeltaType == "tool_use_delta" {
				contentCapture.appendToolCall(evt)
			}
			if hold {
				held = append(held, evt)
			} else {
				out <- evt
			}
		}

		// Drain-then-read: the contract SendStream documents. A nil error is
		// a clean finish; non-nil means the SSE read failed after the event
		// channel closed.
		streamErr := <-errChan
		status, errOrigin := streamOutcome(ctx, streamErr)
		errMsg := ""
		if streamErr != nil {
			errMsg = streamErr.Error()
		}
		p.logger.LogUpstream(ctx, served.Provider, status, time.Since(streamStart), usage)
		if streamErr == nil {
			p.sizes.record(sizeKey(sessionKey, promptHash, hasKey), charEstimate, translator.WireOf(served.Config.Type), usage)
		}

		usage.CostUSD = p.computeCost(served.Provider, served.Model, usage)

		var flags []types.ReplyFlag
		if len(p.replyFlaggers) > 0 {
			flags = p.flagReply(ctx, contentCapture.contentBlocks())
		}

		// replyErr is what a held reply's client gets instead of the reply.
		var replyErr error
		switch {
		case !hold:
		case streamErr != nil:
			replyErr = arbitererrors.NewUpstreamError(served.Provider, status, "the reply broke off before it was complete", streamErr)
		default:
			held, replyErr = p.guardHeldStream(ctx, held, contentCapture, stopReason, usage, served)
			if replyErr != nil {
				status, errMsg, errOrigin = arbitererrors.StatusFor(replyErr), replyErr.Error(), "arbiter"
			}
		}

		// Content capture on the streaming path. The response half is rebuilt
		// from the accumulated deltas, since the text arrives in fragments; the
		// REQUEST half is the capture taken before pre-guardrails at the top of
		// Execute and handed down here. Both halves must ride on the event: an
		// earlier version recorded only the response, so every streamed row had
		// a reply with no prompt, and a session transcript read as a list of
		// answers to questions nobody asked. A tool call's arguments are
		// reassembled from their fragments the same way orderedText
		// reassembles text — see toolCallAccum.
		respContent := content
		if p.captureContent {
			respContent.Response = capturedStreamBlocks(contentCapture)
		}
		p.recordClient(req, served.Provider, store.Event{
			TraceID:          traceID,
			SessionKey:       sessionKey,
			ThreadKey:        req.ThreadKey,
			Format:           req.OriginalFormat,
			Provider:         served.Provider,
			Model:            served.Model,
			ActualModel:      actualModel,
			AliasUsed:        p.aliasName(req.Model),
			RoutingRationale: served.Rationale,
			RouteSource:      served.Source,
			FailedAttempts:   served.Failed,
			PinOriginJSON:    encodeOrigin(served.PinOrigin),
			Domain:           sig.Domain,
			RequestKind:      sig.RequestKind,
			Difficulty:       sig.Difficulty,
			Workload:         sig.Workload,
			Confidence:       sig.Confidence,
			ClientEffort:     sig.ClientEffort,
			Usage:            usage,
			ArrivalTs:        start,
			LatencyMs:        time.Since(start).Milliseconds(),
			TTFTMs:           ttftMs(served.SentAt, start, firstTokenAt),
			StatusCode:       status,
			Error:            errMsg,
			ErrorOrigin:      errOrigin,
			Stream:           true,
			Content:          contentOrNil(respContent),
			StopReason:       stopReason,
			Flags:            flags,
			ToolCalls:        streamedToolCallNames(contentCapture.toolCalls),
			Headers:          headers,
			ReplyHeaders:     upstream.ReplyHeadersFrom(ctx).Get(),
		})
		return replyErr
	}

	if hold {
		if err := relay(); err != nil {
			return nil, err
		}
		// Room for every event, so nothing is left waiting if the client goes.
		out = make(chan *types.NormalizedStreamEvent, len(held))
		for _, evt := range held {
			out <- evt
		}
		close(out)
	} else {
		go func() {
			defer close(out)
			_ = relay() // only a held reply has an error to return
		}()
	}

	// The HTTP handler consumes this and flushes events as SSE.
	return &upstream.StreamResponse{EventChan: out}, nil
}

// Status codes for a stream that ended early without upstream sending an
// error. Arbiter must not record a 502 for these: nothing upstream returned
// one (#115). 499 is nginx's "client closed request"; 504 is a gateway
// timeout, which is what Arbiter's idle watchdog is.
const (
	statusClientClosed   = store.StatusClientClosed
	statusGatewayTimeout = http.StatusGatewayTimeout
)

// streamOutcome sorts a stream's terminal error by cause and origin. The
// order matters: the client's request context is checked first, because a
// hang-up also cancels the stream and would otherwise read as a failure.
func streamOutcome(ctx context.Context, streamErr error) (status int, origin string) {
	switch {
	case streamErr == nil:
		return http.StatusOK, ""
	case ctx.Err() != nil:
		return statusClientClosed, "client"
	case errors.Is(streamErr, upstream.ErrStreamIdle):
		return statusGatewayTimeout, "arbiter"
	default:
		return http.StatusBadGateway, "upstream"
	}
}
