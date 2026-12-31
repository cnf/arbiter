package ui

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/pkg/types"
)

// transcriptPageSize is how many turns one page of the transcript list loads
// — the lazy-load window (#73), not "the whole conversation so far" the way
// the old 100-turn page was. A typical screen fits 10-20 rows; 30 leaves
// headroom for the auto-fill-viewport check in transcript.js without
// shipping a page's worth of hidden inspector markup nobody will open.
const transcriptPageSize = 30

// sessionView is the session transcript page: a scrollable list of one
// conversation's turns (each with the classifier/title calls it triggered
// nested beneath it) beside a persistent inspector for whichever turn is
// selected.
//
// The page is server-rendered end to end — every turn's list row *and* its
// full inspector markup are produced here and shipped in one document, so
// selecting a turn is a class swap in the DOM rather than a fetch. The browser
// script (transcript.js) only moves the selection, filters the rendered list,
// and opens what is already on the page; the single thing fetched on demand is
// a captured body's full text, which goes through the existing
// /admin/ui/requests/{id}/content fragment (see #48) rather than a new
// endpoint.
type sessionView struct {
	viewBase

	Key      string
	ShortKey string

	// Found distinguishes "no such session" from "a session with no turns",
	// which are different answers for a reader who followed a link.
	Found bool

	// Turns are the client turns loaded so far, in conversation order, each
	// carrying its nested internal calls.
	Turns []transcriptTurnView

	// Totals is the whole conversation's headline numbers — not just the
	// loaded page's, because the header's job is to describe the session.
	Totals store.SessionTotals

	// Threads are the session's child threads (title calls, subagent runs),
	// the options of the toolbar's thread picker. Empty hides the picker.
	Threads []sessionThreadOption

	// Paging state. Loaded is how many turns are on the page; Total is the
	// conversation's true length; HasMore is Loaded < Total.
	Loaded  int
	Total   int64
	HasMore bool
	Offset  int
	Limit   int

	// MoreURL is the htmx target that appends the next page of turns. Empty
	// when there is nothing more to load.
	MoreURL string

	// HasOlder/OlderURL are MoreURL's backward twin (#73): whether turns
	// exist before the earliest one currently loaded (Offset > 0), and the
	// htmx target that prepends the previous window if so. Populated
	// whenever a page's window does not start at the conversation's
	// beginning — a jump/deep-link included, not just a "load older" click.
	HasOlder bool
	OlderURL string

	// Overview is the session-wide inspector (#94), the pane's default.
	// Built only for a render that includes the pane, never for a load-more
	// fragment; nil otherwise.
	Overview *sessionOverview

	// Set only by a jump (?seq=N): the turn the page should open with.
	SelectedID int64

	// SeqLoadedMax is the highest turn number on the page, so the browser's
	// jump control can tell "jump to what is already here" from "that turn is
	// on a later page".
	SeqLoadedMax int
}

// transcriptTurnView is one turn as the transcript renders it.
type transcriptTurnView struct {
	store.RequestRow

	// Seq is the turn's 1-based position in the conversation — the number the
	// list shows and the jump control accepts. It is computed from the page's
	// offset, not from the store, because "turn number" is a property of the
	// conversation's order rather than of the row.
	Seq int

	// RequestKind is the internal request's kind when this turn is not a user
	// turn — "title" or "subagent" today, empty for everything a client sent
	// under its own prompt. The template uses it as its own test for "this row
	// is internal", so it gates both the badge and the row's blue treatment;
	// derive the "is internal" class from the same value rather than a second
	// flag that could disagree with it.
	RequestKind string

	// Dot is the list row's dot class, on the Sessions page's scheme so the
	// two views read alike: "err" for a 5xx, "warn" for a 4xx, the request
	// kind ("title", "subagent") for an internal call, "user" when the turn
	// introduced a user message, "ok" otherwise. See turnDot.
	Dot string

	// Badge/Summary are the list row's one-line description of the turn.
	Badge   string
	Summary string

	// SummaryIsReply is true when Summary describes what came back (the
	// assistant's reasoning or tool calls) rather than echoing the user
	// preview. The row marks it with a download glyph to mirror the upload
	// glyph on sent text (#116);
	// a user-only turn falls back to its own preview, and a chevron there
	// would label sent text as received.
	SummaryIsReply bool

	// UserPreview is the first user message's opening text, for the list row.
	UserPreview string

	// Inspector is everything the detail pane shows for this turn.
	Inspector transcriptInspector

	// Children are the internal calls this turn spawned (a classifier call
	// today), each rendered as its own inspector when selected.
	Children []transcriptTurnView
}

// signalState is how a request's classification should read in the
// inspector. It exists because the pane used to decide what to render from
// three independent booleans (IsClassifier, HasVerdict, HasClassification)
// that overlapped: HasVerdict meant "an axis or a confidence exists",
// HasClassification meant "classification ran at all", and the template had
// to interleave the two to work out which of three labels it was looking at.
// One value describing the outcome says it once.
type signalState int

const (
	// signalNone is a request nothing was recorded for: a row predating the
	// signals columns, or an internal call that filled no axis. The pane
	// still renders for a classifier call, which has a rationale worth
	// showing even when it produced no axis.
	signalNone signalState = iota
	// signalPresent is a classification that carried at least one value —
	// an axis or a capability. This is the case with something to list.
	signalPresent
	// signalEmpty is a classification that ran but named no axis and no
	// capability. It is a real outcome ("nothing matched"), and the one the
	// pane must not render as an absence of classification.
	signalEmpty
)

// Label is the placeholder shown in place of values. Exported because
// text/template resolves methods by reflection and can only see exported ones
// — the same reason HasValues is.
func (s signalState) Label() string {
	if s == signalEmpty {
		return "classified; no signals matched"
	}
	return "no axis reported"
}

// HasValues reports whether there are fields to list, as opposed to only a
// label.
func (s signalState) HasValues() bool { return s == signalPresent }

// signalStateFor derives the state from what was recorded. The values are
// what count: a confidence with no axis is still "nothing matched" (the pane
// shows it alongside the label rather than pretending it is an axis), and a
// capability with no axis is a value like any other — reading only the axes
// was how a capability-only classification rendered as "no signals matched"
// and hid the capability it had found.
func signalStateFor(row store.RequestRow, confidence float64) signalState {
	if row.Domain != "" || row.Difficulty != "" || row.Workload != "" ||
		len(row.RequiredCapabilities) > 0 || len(row.Tags) > 0 {
		return signalPresent
	}
	if row.HasClassification() || confidence > 0 {
		return signalEmpty
	}
	return signalNone
}

// transcriptInspector is one turn's detail-pane content.
type transcriptInspector struct {
	// IsClassifier marks a call Arbiter made on its own behalf, which is
	// rendered with the same layout as a client turn plus a verdict section —
	// the mockup's rule, and the reason a classifier call is legible in
	// context rather than hidden.
	IsClassifier bool

	// ParentSeq/ParentID are set on a child turn, so its inspector can offer
	// "back to parent request".
	ParentSeq int
	ParentID  int64

	// Verdict is the classifier's own answer. Zero-valued for a client turn
	// except for the rationale, which every request carries.
	Domain               string
	Difficulty           string
	Workload             string
	RequiredCapabilities []string
	// Tags is the freeform operator-owned label set (see types.Signals.Tags).
	// Rendered in the same axes span as the other classifier verdicts: like
	// capabilities it is classification OUTPUT, not a client-sent request
	// fact (those live in the "routing & model" meta-grid).
	Tags       []string
	Confidence float64

	// Signals is the one description of what the classification produced;
	// ShowSignals is whether the section belongs on the pane at all. Both are
	// derived once in buildTurn — templates cannot call a method with an
	// argument, so "is there a section" cannot be a method on Signals.
	Signals     signalState
	ShowSignals bool

	// Route is the "routing & model" card and the header's model chip
	// (#112), derived once from the row's routing facts in buildRouteView.
	Route routeView

	// Content, split the way a reader scans it rather than the way it was
	// stored: the user message(s), the assistant's reasoning, and the tool
	// calls with their results paired up.
	UserMessages []blockView
	Reasoning    []blockView
	Calls        []toolCallPairView

	// ToolDefs is the toolset the client offered for the whole conversation
	// (msg_index = toolDefsMsgIndex, so it belongs to no single message) —
	// rendered as its own request-scoped section, like Headers, rather than
	// folded into a turn's message flow (#63).
	ToolDefs []toolDefView

	// ToolDefsBytes is the summed size of ToolDefs' captured JSON bodies —
	// shown next to the section toggle so a reader can tell "12 tools" apart
	// from "12 tools, 40KB of schema" without expanding it. Bytes, not
	// tokens: Arbiter has no real tokenizer, only a char/4 routing estimate
	// (internal/classifier.estimateTokens) never meant to be shown as fact.
	ToolDefsBytes int

	// ContextUsage is this request's whole input split by category (#51);
	// nil when nothing was captured or no prompt size was reported.
	ContextUsage *contextUsageView
	// PromptTokens is the whole prompt; CacheReadTokens is the part of it
	// served from cache (#167 follow-up).
	PromptTokens, CacheReadTokens int64

	// Headers is the inbound request's captured headers, nil when none were
	// recorded (an internal call never has any).
	Headers map[string]string

	// Stream is this request's own SSE reply, set only on a streamed row
	// (#117): where it started and ended and what ended it. One request is
	// one stream — the section exists so a run of streamed turns is not
	// read as one long stream.
	Stream *streamSpanView

	// ReplyHeaders is the upstream's reply headers for the attempt that
	// decided the outcome (#117); nil when none were recorded.
	ReplyHeaders map[string]string

	// SystemPrompt is this request's own system prompt, in both forms when a
	// pre-guardrail touched it — the same shape transcriptPreamble builds for
	// the session opener (see systemPromptFor), but scoped to this request
	// rather than assuming the opener's preamble applies to every turn.
	SystemPrompt transcriptPreamble

	// CaptureOff is true when nothing was captured for this request at all —
	// rendered as its own note, because "nothing captured" and "nothing to
	// capture" are different answers and the store keeps them apart.
	CaptureOff bool

	// Flags are the phrases found in this request's reply (#165).
	Flags []types.ReplyFlag

	// ContentLoaded records that a content read was attempted, so a turn whose
	// read failed is not presented as a turn with no content.
	ContentLoaded bool
	ContentErr    bool
}

// toolCallPairView is one tool_use block with the tool_result that answered it.
//
// Pairing them is what makes a call readable: the mockup renders each call as
// one block (name, its input, its result) rather than as two unrelated
// entries, and the store's tool_result body carries the for_id that makes the
// match exact rather than positional.
type toolCallPairView struct {
	Call   toolCallView
	Result *toolResultView
	// CallHash/ResultHash are the two blocks' content hashes, so the JSON
	// view (#119) can point at this call from either half.
	CallHash, ResultHash string
}

// transcriptPreamble is the session's system preamble, in both forms, for the
// page's preamble modal.
type transcriptPreamble struct {
	Present bool

	// Guardrailed is true when a pre-guardrail rewrote the preamble before it
	// went upstream — the mockup's "touched dot". AsSent and Original are
	// identical when it is false, and the modal says so rather than rendering
	// an empty diff.
	Guardrailed bool

	AsSent   string
	Original string
	Diff     []store.DiffOp

	// Hash is the system block's content hash (#119); empty when the
	// prompt was not one captured block.
	Hash string
}

// SessionHandler handles GET /admin/ui/session?key=…: one conversation, as a
// turn-by-turn list beside a persistent inspector.
//
// The key is a query parameter rather than a path segment because session keys
// are opaque and may be arbitrary client-supplied values — a `/` or a `:` in
// one would break the route. It mirrors /admin/stats/session's own `?key=`.
func (h *Handler) SessionHandler(w http.ResponseWriter, r *http.Request) {
	if disabled := h.storeDisabled(w, r); disabled && fragmentsRequested(r) {
		return
	}
	key := r.URL.Query().Get("key")
	if key == "" {
		h.fail(w, r, http.StatusBadRequest, "missing required query parameter: key")
		return
	}

	q := r.URL.Query()
	offset := 0
	if raw := q.Get("offset"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			h.fail(w, r, http.StatusBadRequest, "offset must be a non-negative integer")
			return
		}
		offset = n
	}
	limit := transcriptPageSize
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			h.fail(w, r, http.StatusBadRequest, "limit must be a positive integer")
			return
		}
		limit = n
	}
	// before names a position to load the window immediately BEFORE — the
	// transcript's "load older" direction (#73, see SessionClientPageBefore).
	// It is its own query parameter rather than a signed/negative offset
	// because offset already has a well-established forward meaning
	// (RFC-quality query strings should not need a sign to change what a
	// number means); a before value simply switches which direction this
	// request reads, checked ahead of seq/id/offset below.
	before := 0
	haveBefore := false
	if raw := q.Get("before"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			h.fail(w, r, http.StatusBadRequest, "before must be a non-negative integer")
			return
		}
		before = n
		haveBefore = true
	}

	view := sessionView{
		viewBase: h.base(r.Context(), "Sessions"),
		Key:      key,
		ShortKey: shortSessionKey(key),
		Offset:   offset,
		Limit:    limit,
	}
	view.Title = "session " + shortSessionKey(key)

	if h.reader == nil {
		h.render(w, r, "session", "session-turns", view)
		return
	}

	if haveBefore {
		// The "load older" append: a window immediately before a position
		// already on the page, never combined with seq/id/a fresh offset —
		// the reader is scrolling an already-open transcript, not jumping.
		if err := h.fillTranscriptBefore(r, &view, before); err != nil {
			h.fail(w, r, http.StatusInternalServerError, "query failed: "+err.Error())
			return
		}
		h.render(w, r, "session", "transcript-older", view)
		return
	}

	// A jump to a turn number is resolved here, before any turns are read:
	// the handler has to know how far into the conversation that turn is
	// before it can load a window containing it. Reading it as its own step
	// also means a jump is one request — "load a window around turn N" —
	// rather than the browser paging forward until it arrives.
	//
	// The window is centered on the turn rather than page-aligned forward
	// from it (#73): a jump into the middle of a long conversation should
	// land with room to scroll toward either edge, not just forward — the
	// whole point of pairing this with the "load older" direction above.
	if raw := q.Get("seq"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			h.fail(w, r, http.StatusBadRequest, "seq must be a positive integer (a turn number)")
			return
		}
		id, ok, err := h.reader.SessionTurnAt(r.Context(), key, n)
		if err != nil {
			h.fail(w, r, http.StatusInternalServerError, "query failed: "+err.Error())
			return
		}
		if !ok {
			h.fail(w, r, http.StatusNotFound,
				fmt.Sprintf("session %s has no turn #%d", shortSessionKey(key), n))
			return
		}
		offset = centeredOffset(n, limit)
		view.Offset = offset
		view.SelectedID = id
	} else if raw := q.Get("id"); raw != "" {
		// ?id=<request id> is how a link from outside the transcript
		// (a Sessions lane node, a satellite/child call included) names
		// its target: an id has no turn number of its own to page by, so
		// it is resolved to the turn its owning client row falls on —
		// SessionTurnForRequest does the client-vs-satellite distinction
		// laneRow.OpenHref itself doesn't need to know about. The turn
		// only decides which window to load; SelectedID stays the id that
		// was asked for, so a satellite child is what actually gets
		// selected — select() in transcript.js already matches
		// .child-row by its own data-id, not just .row.
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			h.fail(w, r, http.StatusBadRequest, "id must be an integer (a request id)")
			return
		}
		turnKey, n, ok, err := h.reader.SessionTurnForRequest(r.Context(), id)
		if err != nil {
			h.fail(w, r, http.StatusInternalServerError, "query failed: "+err.Error())
			return
		}
		if !ok || turnKey != key {
			h.fail(w, r, http.StatusNotFound,
				fmt.Sprintf("session %s has no request #%d", shortSessionKey(key), id))
			return
		}
		offset = centeredOffset(n, limit)
		view.Offset = offset
		view.SelectedID = id
	}

	if err := h.fillTranscript(r, &view); err != nil {
		h.fail(w, r, http.StatusInternalServerError, "query failed: "+err.Error())
		return
	}

	// The fragment form exists only for the "load more" append: the page
	// itself is one server-rendered document, but a conversation longer
	// than one window grows by appending the next one rather than by
	// re-rendering everything already read. Extra pages carry turns only;
	// the toolbar and the preamble modal belong to the first page and are
	// not duplicated into an append.
	if offset > 0 {
		h.render(w, r, "session", "transcript-more", view)
		return
	}

	if view.Found {
		view.Overview = h.buildOverview(r, &view)
	}
	h.render(w, r, "session", "session-turns", view)
}

// centeredOffset is the starting offset for a limit-sized window centered on
// turn n (1-based) — see SessionHandler's jump handling (#73). Clamped to 0
// rather than negative: a turn near the start of the conversation gets a
// window that starts at the beginning and runs long, not a window that would
// reach before turn 1.
func centeredOffset(n, limit int) int {
	offset := n - 1 - limit/2
	if offset < 0 {
		return 0
	}
	return offset
}

// fillTranscript reads one page of a conversation and everything the page
// shows about it. Every read degrades rather than failing the page: a session
// whose content cannot be read still has correct metadata, and a reader
// following a link is better served by a partially-filled page than by a 500.
// The one read that cannot degrade is the page of turns itself — a transcript
// with no list is not a transcript — so that failure is returned for the
// caller to report.
func (h *Handler) fillTranscript(r *http.Request, view *sessionView) error {
	ctx := r.Context()

	totals, err := h.reader.SessionTotals(ctx, view.Key)
	if err != nil {
		h.logger.LogError(ctx, "warn", err,
			map[string]interface{}{"phase": "admin_ui_transcript_totals", "session": view.Key})
	}
	view.Totals = totals
	view.Total = totals.Turns
	h.fillThreads(r, view)

	rows, err := h.reader.SessionClientPage(ctx, view.Key, view.Limit, view.Offset)
	if err != nil {
		h.logger.LogError(ctx, "error", err,
			map[string]interface{}{"phase": "admin_ui_transcript", "session": view.Key})
		return err
	}

	turns := h.buildTurns(r, rows, view.Offset)
	view.Turns = turns
	view.Found = len(rows) > 0 || view.Offset > 0
	view.Loaded = len(rows)
	view.HasMore = int64(view.Offset+len(rows)) < totals.Turns
	view.HasOlder = view.Offset > 0
	if view.HasOlder {
		older := url.Values{}
		older.Set("key", view.Key)
		older.Set("before", strconv.Itoa(view.Offset))
		older.Set("limit", strconv.Itoa(view.Limit))
		view.OlderURL = "/admin/ui/session?" + older.Encode()
	}
	if view.Loaded > 0 {
		view.SeqLoadedMax = view.Offset + view.Loaded
		if view.HasMore {
			next := url.Values{}
			next.Set("key", view.Key)
			next.Set("offset", strconv.Itoa(view.Offset+view.Loaded))
			next.Set("limit", strconv.Itoa(view.Limit))
			view.MoreURL = "/admin/ui/session?" + next.Encode()
		}
	}

	return nil
}

// sessionThreadOption is one entry of the transcript's thread picker.
type sessionThreadOption struct {
	Key   string
	Label string
	Turns int64
}

// fillThreads reads the session's child threads for the thread picker. A
// failure only hides the picker, so it is logged, not returned.
func (h *Handler) fillThreads(r *http.Request, view *sessionView) {
	threads, err := h.reader.SessionThreads(r.Context(), view.Key)
	if err != nil {
		h.logger.LogError(r.Context(), "warn", err,
			map[string]interface{}{"phase": "admin_ui_transcript_threads", "session": view.Key})
		return
	}
	view.Threads = view.Threads[:0]
	for _, t := range threads {
		view.Threads = append(view.Threads, sessionThreadOption{
			Key: t.Key, Label: threadLabel(t.Key, t.RequestKind), Turns: t.Turns,
		})
	}
}

// fillTranscriptBefore is fillTranscript's backward twin (#73): it loads the
// window immediately before a position already on the page — the "load
// older" append — rather than the page containing a given offset. Totals are
// re-read for the same reason fillTranscript reads them: the header
// describes the whole conversation, not just what is loaded, and totals can
// have grown since the page first rendered.
func (h *Handler) fillTranscriptBefore(r *http.Request, view *sessionView, before int) error {
	ctx := r.Context()

	totals, err := h.reader.SessionTotals(ctx, view.Key)
	if err != nil {
		h.logger.LogError(ctx, "warn", err,
			map[string]interface{}{"phase": "admin_ui_transcript_totals", "session": view.Key})
	}
	view.Totals = totals
	view.Total = totals.Turns

	rows, offset, err := h.reader.SessionClientPageBefore(ctx, view.Key, view.Limit, before)
	if err != nil {
		h.logger.LogError(ctx, "error", err,
			map[string]interface{}{"phase": "admin_ui_transcript_older", "session": view.Key})
		return err
	}

	view.Offset = offset
	view.Turns = h.buildTurns(r, rows, offset)
	view.Found = true
	view.Loaded = len(rows)
	view.HasOlder = offset > 0
	if view.HasOlder {
		older := url.Values{}
		older.Set("key", view.Key)
		older.Set("before", strconv.Itoa(offset))
		older.Set("limit", strconv.Itoa(view.Limit))
		view.OlderURL = "/admin/ui/session?" + older.Encode()
	}

	return nil
}

// buildTurns turns a page's client rows into turn views, numbering them by the
// conversation's order and attaching each turn's internal calls.
//
// Every DB read below is batched once for the whole page — content blocks,
// request extras (confidence/headers) and children — rather than once per
// turn. A transcript page used to run two queries per turn (one contentFor,
// one GetRequest) on top of the children query, which was the dominant cost
// once pages stopped being a handful of rows; see #59.
func (h *Handler) buildTurns(r *http.Request, rows []store.RequestRow, offset int) []transcriptTurnView {
	ctx := r.Context()

	traceIDs := make([]string, 0, len(rows))
	byTrace := make(map[string]int, len(rows))
	for i, row := range rows {
		if row.TraceID != "" {
			traceIDs = append(traceIDs, row.TraceID)
			byTrace[row.TraceID] = i
		}
	}

	children := make([][]store.RequestRow, len(rows))
	if kids, err := h.reader.SessionChildren(ctx, traceIDs); err != nil {
		h.logger.LogError(ctx, "warn", err,
			map[string]interface{}{"phase": "admin_ui_transcript_children"})
	} else {
		for _, kid := range kids {
			if i, ok := byTrace[kid.TraceID]; ok {
				children[i] = append(children[i], kid)
			}
		}
	}

	// One id list covering every row that will need a buildTurn call —
	// parents and children alike — so the content and extras reads below are
	// each a single query for the whole page, not one per turn.
	ids := make([]int64, 0, len(rows)*2)
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	for _, kids := range children {
		for _, kid := range kids {
			ids = append(ids, kid.ID)
		}
	}

	page := transcriptPageContent{}
	if blocks, hasGuardrailed, err := h.reader.ContentForRequests(ctx, ids); err != nil {
		h.logger.LogError(ctx, "warn", err,
			map[string]interface{}{"phase": "admin_ui_transcript_content"})
	} else {
		page.blocks = blocks
		page.hasGuardrailed = hasGuardrailed
		page.contentLoaded = true
	}
	if extras, err := h.reader.RequestExtras(ctx, ids); err != nil {
		h.logger.LogError(ctx, "warn", err,
			map[string]interface{}{"phase": "admin_ui_transcript_extras"})
	} else {
		page.extras = extras
	}
	if usage, err := h.reader.ContextUsage(ctx, ids); err != nil {
		h.logger.LogError(ctx, "warn", err,
			map[string]interface{}{"phase": "admin_ui_transcript_context_usage"})
	} else {
		page.usage = usage
	}
	if attempts, err := h.reader.FailedAttempts(ctx, ids); err != nil {
		h.logger.LogError(ctx, "warn", err,
			map[string]interface{}{"phase": "admin_ui_transcript_failed_attempts"})
	} else {
		page.attempts = attempts
	}
	if flags, err := h.reader.ReplyFlags(ctx, ids); err != nil {
		h.logger.LogError(ctx, "warn", err,
			map[string]interface{}{"phase": "admin_ui_transcript_flags"})
	} else {
		page.flags = flags
	}

	// The parent's turn number is needed by each child's "back to parent"
	// link, so numbering happens before the children are built.
	out := make([]transcriptTurnView, 0, len(rows))

	for i, row := range rows {
		turn := h.buildTurn(r, row, offset+i+1, page)
		for _, kid := range children[i] {
			child := h.buildTurn(r, kid, 0, page)
			child.Inspector.ParentSeq = turn.Seq
			child.Inspector.ParentID = turn.ID
			turn.Children = append(turn.Children, child)
		}
		out = append(out, turn)
	}
	h.resolvePinOrigins(r, out)
	return out
}

// resolvePinOrigins turns each pin hit's origin trace into a turn number and
// link (#112). A session's pin hits nearly all point at one or two origin
// turns, so each distinct trace is resolved once: from this page's own rows
// when the origin is loaded, else with one store lookup. An origin that
// cannot be found (aged out) keeps its reason and loses only the link.
func (h *Handler) resolvePinOrigins(r *http.Request, turns []transcriptTurnView) {
	type found struct {
		id   int64
		turn int
	}
	onPage := make(map[string]found, len(turns))
	for _, t := range turns {
		if t.TraceID != "" {
			onPage[t.TraceID] = found{t.ID, t.Seq}
		}
	}
	resolved := map[string]found{}
	for i := range turns {
		rv := &turns[i].Inspector.Route
		if rv.originTrace == "" || len(rv.Hops) == 0 {
			continue
		}
		f, ok := resolved[rv.originTrace]
		if !ok {
			if f, ok = onPage[rv.originTrace]; !ok {
				id, n, hit, err := h.reader.ClientTurnForTrace(r.Context(), turns[i].SessionKey, rv.originTrace)
				if err != nil {
					h.logger.LogError(r.Context(), "warn", err,
						map[string]interface{}{"phase": "admin_ui_transcript_pin_origin"})
				}
				if hit {
					f = found{id, n}
				}
			}
			resolved[rv.originTrace] = f
		}
		if o := rv.Hops[len(rv.Hops)-1].Origin; o != nil && f.turn > 0 {
			o.Turn, o.ID = f.turn, f.id
			o.Href = "/admin/ui/session?key=" + url.QueryEscape(turns[i].SessionKey) + "&id=" + strconv.FormatInt(f.id, 10)
		}
	}
}

// transcriptPageContent is one page's worth of per-request reads, fetched
// once in buildTurns and looked up by buildTurn — see buildTurns' doc
// comment. A row missing from blocks/extras just means that id had none
// (capture off, or no matching requests row); contentLoaded distinguishes
// "the batch read failed" from "this id legitimately has zero blocks", the
// same distinction buildTurn's own ContentErr already made per-request.
type transcriptPageContent struct {
	blocks         map[int64][]store.ContentBlock
	hasGuardrailed map[int64]bool
	extras         map[int64]store.RequestExtra
	usage          map[int64][]store.ContextPart
	attempts       map[int64][]types.FailedAttempt
	flags          map[int64][]types.ReplyFlag
	contentLoaded  bool
}

// streamSpanView is one streamed request's span (#117). Start is when the
// request reached Arbiter (arrival_ts) and End when its row was written (ts),
// so the span includes routing; FirstTokenMs is measured from the upstream
// send. EndedBy says in words what closed it.
type streamSpanView struct {
	Start, End   string
	DurationMs   int64
	FirstTokenMs int64
	EndedBy      string
	// NeverStarted marks a streamed request that failed before any data
	// flowed: there was a request, but no stream.
	NeverStarted bool
}

// streamSpanFor builds the span for a streamed row, nil for any other.
func streamSpanFor(row store.RequestRow) *streamSpanView {
	if !row.Stream {
		return nil
	}
	v := &streamSpanView{
		Start:        row.ArrivalTs,
		End:          row.Ts,
		DurationMs:   row.LatencyMs,
		FirstTokenMs: row.TTFTMs,
	}
	if v.Start == "" {
		v.Start = row.Ts
	}
	switch {
	case row.StatusCode == http.StatusOK && row.StopReason != "":
		v.EndedBy = "upstream finished (" + row.StopReason + ")"
	case row.StatusCode == http.StatusOK:
		v.EndedBy = "upstream closed the stream without a stop reason"
	case outcomeLabel(row.StatusCode, row.Error, row.ErrorOrigin) != "":
		v.EndedBy = outcomeLabel(row.StatusCode, row.Error, row.ErrorOrigin)
	case row.ErrorOrigin == "":
		// A failure with no origin is the synchronous path: it failed
		// before any SSE data. Who failed it is not recorded there (an
		// upstream error status, or Arbiter's own cooldown/window refusal),
		// so the label does not guess.
		v.NeverStarted = true
		v.EndedBy = fmt.Sprintf("failed before any data (HTTP %d)", row.StatusCode)
	default:
		v.EndedBy = fmt.Sprintf("HTTP %d", row.StatusCode)
	}
	return v
}

// turnDot picks a transcript row's dot. Failure outranks everything (5xx red,
// 4xx orange, as statusClass colours them on the Sessions page); then an
// internal call's kind (title teal, subagent pink, specialist magenta,
// assistant lime, as there); then a turn that carries a user message gets the
// user colour so the user's own lines are easy to find; anything else is a
// plain ok.
func turnDot(status int64, requestKind string, hasUser bool) string {
	switch {
	case status == store.StatusClientClosed:
		return "cancel"
	case status >= 500:
		return "err"
	case status >= 400:
		return "warn"
	}
	switch requestKind {
	case "title", "subagent", "specialist", "assistant":
		return requestKind
	}
	if hasUser {
		return "user"
	}
	return "ok"
}

// buildTurn derives one request's list row and inspector from data already
// read for the whole page (see transcriptPageContent) — it makes no DB calls
// of its own.
func (h *Handler) buildTurn(r *http.Request, row store.RequestRow, seq int, page transcriptPageContent) transcriptTurnView {
	ctx := r.Context()

	turn := transcriptTurnView{
		RequestRow:  row,
		Seq:         seq,
		Dot:         "ok",
		Badge:       row.RequestKind,
		RequestKind: row.RequestKind,
		Inspector: transcriptInspector{
			IsClassifier:         row.Kind != "client",
			Domain:               row.Domain,
			Difficulty:           row.Difficulty,
			Workload:             row.Workload,
			RequiredCapabilities: row.RequiredCapabilities,
			Tags:                 row.Tags,
		},
	}
	if turn.Badge == "" {
		turn.Badge = row.Kind
	}

	if page.contentLoaded {
		blocks := page.blocks[row.ID]
		hasGuardrailed := page.hasGuardrailed[row.ID]
		turn.Inspector.ContentLoaded = true
		turn.Inspector.CaptureOff = len(blocks) == 0
		h.splitBlocks(&turn, blocks)
		turn.Inspector.SystemPrompt = h.buildPreamble(ctx, row.ID, blocks, hasGuardrailed)
	} else {
		turn.Inspector.ContentErr = true
	}

	extra := page.extras[row.ID]
	turn.Inspector.Confidence = extra.Confidence
	turn.Inspector.Headers = extra.Headers
	turn.Inspector.Flags = page.flags[row.ID]
	turn.Inspector.ReplyHeaders = extra.ReplyHeaders
	turn.Inspector.Stream = streamSpanFor(row)
	turn.Inspector.PromptTokens = promptTokens(h.providerType(row.Provider), row.InputTokens, extra.CacheReadTokens, extra.CacheWriteTokens)
	turn.Inspector.CacheReadTokens = extra.CacheReadTokens
	turn.Inspector.ContextUsage = buildContextUsage(page.usage[row.ID], turn.Inspector.PromptTokens)
	// Signals/ShowSignals replace what were three overlapping booleans
	// (IsClassifier, HasClassification, HasVerdict). The section earns its
	// place when there is an answer to show — a classifier's own call always
	// has a rationale, even a rationale that says nothing matched — and a
	// client turn only when something about its classification is worth
	// reporting.
	turn.Inspector.Signals = signalStateFor(row, extra.Confidence)
	turn.Inspector.ShowSignals = turn.Inspector.IsClassifier || turn.Inspector.Signals != signalNone
	turn.Inspector.Route = buildRouteView(row)
	turn.Inspector.Route.Tried = triedViews(page.attempts[row.ID])
	h.summarizeTurn(&turn)
	turn.Dot = turnDot(row.StatusCode, row.RequestKind, len(turn.Inspector.UserMessages) > 0)
	return turn
}

// splitBlocks sorts one request's captured blocks into the inspector's
// sections and derives the list row's one-line preview.
//
// Only the newest message on the request side is considered "this turn's
// content" — a stateless chat API resends the whole prior conversation with
// every request, so without this every turn after the first would show every
// earlier user message and every earlier tool call all over again (see the
// bug this fixes: two different turns rendering byte-identical user-message
// panes). newestRequestMessage narrows the request-direction blocks to the
// single highest MsgIndex before anything else runs; response-direction
// blocks need no such filter, since a response is always this turn's own
// output, never a resend.
func (h *Handler) splitBlocks(turn *transcriptTurnView, blocks []store.ContentBlock) {
	blocks = newestRequestMessage(blocks)

	// tool_use blocks are indexed by their tool id so each result can be
	// paired with the call it answered; the store records that id in the
	// result's for_id, so the match is exact rather than positional.
	pending := make(map[string]int, len(blocks))
	var calls []toolCallPairView

	for _, b := range blocks {
		if !b.Captured {
			continue
		}
		bv := blockView{ContentBlock: b, OwnerID: turn.ID}
		switch {
		case b.BlockType == "tool_use":
			v := parseToolCall(b.Body)
			calls = append(calls, toolCallPairView{Call: v, CallHash: b.Hash})
			if v.ID != "" {
				pending[v.ID] = len(calls) - 1
			}
		case b.BlockType == "tool_result":
			v := parseToolResult(b.Body)
			if i, ok := pending[v.ForID]; ok {
				calls[i].Result = &v
				calls[i].ResultHash = b.Hash
				continue
			}
			// A result whose call is not on this request (a replayed
			// conversation re-sends results without the calls): render it on
			// its own rather than dropping it.
			calls = append(calls, toolCallPairView{Result: &v, ResultHash: b.Hash})
		case b.BlockType == "tool_def":
			def := parseToolDef(b.Body)
			def.Hash = b.Hash
			turn.Inspector.ToolDefs = append(turn.Inspector.ToolDefs, def)
			turn.Inspector.ToolDefsBytes += len(b.Body)
		case b.Direction == "request" && b.Role == "user":
			turn.Inspector.UserMessages = append(turn.Inspector.UserMessages, bv)
			if turn.UserPreview == "" {
				turn.UserPreview = oneLine(b.Body, 90)
			}
		case b.Direction == "response" && isReasoning(b.BlockType):
			turn.Inspector.Reasoning = append(turn.Inspector.Reasoning, bv)
		case b.Direction == "response" && b.BlockType == "text":
			turn.Inspector.Reasoning = append(turn.Inspector.Reasoning, bv)
		}
	}
	turn.Inspector.Calls = calls
}

// summarizeTurn fills the list row's badge and summary: the assistant's
// reasoning if there is any, else the tool calls, else a plain note. This is
// the mockup's own precedence, and it is what makes a row scannable without
// opening it.
//
// An internal request (title/subagent) is badged with its kind by the
// template, which reads turn.RequestKind directly — so this only has to leave
// that badge alone. The content branches below would otherwise overwrite it
// with a description of what the turn *did* ("reasoning", a tool name), a
// question nobody asks of a title-generation call, and the row then rendered
// identical to any ordinary turn — the reason the list showed no trace of the
// kind the request had been categorised by. The summary is still filled, so
// the line reads "subagent — <what it did>" rather than a bare kind.
func (h *Handler) summarizeTurn(turn *transcriptTurnView) {
	hasReply := len(turn.Inspector.Reasoning) > 0 || len(turn.Inspector.Calls) > 0
	if turn.RequestKind != "" {
		if turn.Summary == "" {
			turn.Summary = turn.contentSummary()
			turn.SummaryIsReply = hasReply
		}
		return
	}
	turn.SummaryIsReply = hasReply
	if len(turn.Inspector.Reasoning) > 0 {
		turn.Badge = "reasoning"
		turn.Summary = oneLine(turn.Inspector.Reasoning[0].Body, 110)
		return
	}
	if len(turn.Inspector.Calls) > 0 {
		first := turn.Inspector.Calls[0]
		badge, text := summarizeCallPair(first)
		if len(turn.Inspector.Calls) > 1 {
			badge = fmt.Sprintf("%d× %s", len(turn.Inspector.Calls), badge)
		}
		turn.Badge = badge
		turn.Summary = text
		return
	}
	if turn.UserPreview != "" {
		turn.Badge = "user"
		turn.Summary = turn.UserPreview
	}
}

// contentSummary is summarizeTurn's content precedence without the badge:
// the assistant's reasoning, else its tool calls, else the user preview. An
// internal request uses it to keep its kind as the badge while still carrying
// a one-line description, so the two paths cannot drift.
func (t *transcriptTurnView) contentSummary() string {
	if len(t.Inspector.Reasoning) > 0 {
		return oneLine(t.Inspector.Reasoning[0].Body, 110)
	}
	if len(t.Inspector.Calls) > 0 {
		first := t.Inspector.Calls[0]
		_, text := summarizeCallPair(first)
		if len(t.Inspector.Calls) > 1 {
			text = fmt.Sprintf("%d calls: %s", len(t.Inspector.Calls), text)
		}
		return text
	}
	return t.UserPreview
}

// summarizeCallPair renders one call's badge and one-line text for the list.
func summarizeCallPair(p toolCallPairView) (badge, text string) {
	switch {
	case p.Call.Name == "" && p.Result != nil:
		return "result", oneLine(p.Result.Content, 110)
	case p.Call.Name == "":
		return "—", "no tool call"
	}
	badge = toolBadge(p.Call.Name)
	text = p.Call.Summary
	if text == "" && p.Result != nil {
		text = oneLine(p.Result.Content, 110)
	}
	return badge, text
}

// toolBadge names a tool for the list's badge column, grouping the several
// names different clients use for the same capability. It consults the same
// classification summarizeToolInput uses (see toolKindMatchers), so the badge
// and the summary can never disagree about what a given tool name is.
func toolBadge(name string) string {
	switch classifyTool(name) {
	case toolKindTerminal:
		return "terminal"
	case toolKindSearch:
		return "search"
	case toolKindEdit:
		return "edit"
	case toolKindRead:
		return "read"
	default:
		return name
	}
}

// isReasoning reports whether a block type carries the model's own thinking,
// which the inspector shows as "assistant reasoning" rather than as output.
func isReasoning(blockType string) bool {
	return blockType == "thinking" || blockType == "reasoning"
}

// newestRequestMessage narrows a request's captured blocks to only the
// request-direction message the client actually added on this turn.
//
// A stateless chat API resends the whole prior conversation with every
// request — turn 5's request body carries turns 1 through 4 all over again,
// not just what changed. Response-direction blocks need no filtering (a
// response is always this turn's own output), but without filtering the
// request side, every turn after the first would show every earlier turn's
// user message and every earlier tool result a second time.
//
// The newest thing the client added is always the highest MsgIndex among the
// request's blocks: a plain follow-up turn appends one new user message; a
// tool round-trip appends the assistant's own text (a resend of what this
// conversation's *previous* turn already produced as its Response, and so
// not shown again here) followed by the tool result answering it — and the
// tool result lands at the higher index. Parallel tool results from one round
// share that same single index as separate blocks (same MsgIndex, distinct
// Position), so they all survive the filter together. A client that queues
// more than one genuinely new message before ever sending a request is the
// one case this does not handle — narrower than "since last turn" would be,
// but doing that instead needs a high-water mark threaded across the whole
// page, which would wrongly clip a classifier child's own low indices when
// mixed with its much-further-along parent's; keeping this per-request and
// stateless was the safer trade.
//
// Tool definitions (BlockType "tool_def", MsgIndex toolDefsMsgIndex) are a
// different kind of exception: they belong to no message at all, so
// "newest" has no meaning for them — they survive this filter unconditionally
// rather than competing with message indices for it.
func newestRequestMessage(blocks []store.ContentBlock) []store.ContentBlock {
	newest := int64(-1)
	for _, b := range blocks {
		if b.Direction == "request" && b.BlockType != "tool_def" && b.MsgIndex > newest {
			newest = b.MsgIndex
		}
	}
	out := make([]store.ContentBlock, 0, len(blocks))
	for _, b := range blocks {
		if b.Direction == "request" && b.BlockType != "tool_def" && b.MsgIndex != newest {
			continue
		}
		out = append(out, b)
	}
	return out
}

// oneLine collapses a body to a single trimmed line for a preview, cutting on
// a rune boundary.
func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= max {
		return s
	}
	cut := s[:max]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut + "…"
}

// buildPreamble derives one request's system prompt in both forms: the form
// that actually went upstream (asSentBlocks, which the caller already has from
// its own content read) and, only when a pre-guardrail actually produced a
// distinct capture (hasGuardrailed), the client's original — fetched with a
// second query only in that case. The common case (no guardrail touched this
// request) costs zero extra queries: AsSent and Original are identical, so
// there is nothing a second read could add.
func (h *Handler) buildPreamble(ctx context.Context, requestID int64, asSentBlocks []store.ContentBlock, hasGuardrailed bool) transcriptPreamble {
	p := h.preambleText(ctx, requestID, asSentBlocks, hasGuardrailed)
	for _, b := range asSentBlocks {
		if b.Direction == "request" && b.Role == "system" && b.Captured {
			p.Hash = b.Hash
			break
		}
	}
	return p
}

func (h *Handler) preambleText(ctx context.Context, requestID int64, asSentBlocks []store.ContentBlock, hasGuardrailed bool) transcriptPreamble {
	asSent := systemText(asSentBlocks)
	if !hasGuardrailed {
		p := transcriptPreamble{AsSent: asSent, Original: asSent}
		p.Present = asSent != ""
		return p
	}

	originalBlocks, _, err := h.reader.ContentForRequest(ctx, requestID, true)
	if err != nil {
		h.logger.LogError(ctx, "warn", err,
			map[string]interface{}{"phase": "admin_ui_transcript_preamble_orig", "request_id": requestID})
		return transcriptPreamble{}
	}

	p := transcriptPreamble{
		AsSent:   asSent,
		Original: systemText(originalBlocks),
	}
	p.Present = p.AsSent != "" || p.Original != ""
	p.Guardrailed = p.AsSent != p.Original
	if p.Guardrailed {
		p.Diff = store.LineDiff(p.Original, p.AsSent)
	}
	return p
}

// systemText returns the joined text of a block set's system-role request
// blocks — a client's standing instructions, which is what a "system preamble"
// means in practice.
func systemText(blocks []store.ContentBlock) string {
	var parts []string
	for _, b := range blocks {
		if b.Direction == "request" && b.Role == "system" && b.Captured && b.Body != "" {
			parts = append(parts, b.Body)
		}
	}
	return strings.Join(parts, "\n\n")
}

// providerType is the configured wire type of a provider, "" when there is no
// live config or the provider has since been removed from it.
func (h *Handler) providerType(name string) string {
	cfg := h.cfg.Load()
	if cfg == nil {
		return ""
	}
	return cfg.Providers[name].Type
}
