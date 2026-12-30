package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/pkg/types"
)

// defaultWindow is the sessions index's default window. It matches the JSON
// admin surface's own default (internal/http's defaultStatsWindow) so the two
// describe "recently" the same way, without this package reaching into that one
// for an unexported constant.
const defaultWindow = 7 * 24 * time.Hour

// affinityDefaultTTL is the pin TTL routing hands out when a provider config
// doesn't set its own — see internal/pipeline. The store only ever persists
// the resulting expires_at, not the TTL that produced it (per-provider TTLs
// can differ), so this is the one place the UI has to assume a number rather
// than read it back.
const affinityDefaultTTL = 25 * time.Hour

// liveOnlyGraceWindow is how long a lane keeps showing under "live only"
// after its pin expires, instead of disappearing the instant the pin does.
// A hard cutoff at expiry would make an in-progress read (you're mid-reply,
// the tab is open) blink out from under you; 2x the default pin TTL gives
// enough slack for that without the filter drifting far from "live" as a
// word — the tradeoff explicitly asked for over an exact per-pin TTL, which
// the store doesn't retain.
const liveOnlyGraceWindow = 2 * affinityDefaultTTL

// liveActivityWindow is how long a session without a pin stays "live" after
// its last request. Pins are only written on success, so a session whose
// requests all failed never has one and would otherwise be hidden (#140).
// Short on purpose: it shows recent problems and lets them slide off.
const liveActivityWindow = time.Hour

// recentlyActive reports whether a session's last request (RFC3339, as
// store.SessionSummary carries it) falls inside liveActivityWindow.
func recentlyActive(lastSeen string, now time.Time) bool {
	t, err := time.Parse(time.RFC3339, lastSeen)
	return err == nil && !t.Before(now.Add(-liveActivityWindow))
}

// sessionKeyDisplayLen is how much of a session key the UI shows.
//
// A content-derived key is 64 hex characters (a sha256 of the client's system
// prompt plus its first user turn), and a header-supplied one can be anything.
// Neither is meant to be read character by character — it is an opaque handle —
// so rendering it in full turns every table column and every link into a wall
// of hex that pushes the columns a reader actually wants off screen. The full
// value is still what goes in the href, the fetch and the query: truncation is
// display-only, and the tooltip carries the whole thing.
const sessionKeyDisplayLen = 10

// shortSessionKey renders a session key for display, keeping the full value
// available to the caller for links. It is a display helper and nothing else —
// it must never be used to build a query or a href, which is why the templates
// take it as a separate field rather than filtering the value in place.
func shortSessionKey(key string) string {
	if len(key) <= sessionKeyDisplayLen {
		return key
	}
	return key[:sessionKeyDisplayLen]
}

// previewBytes caps how much of a session's opening message the lane header
// shows — a one-line preview, not a transcript excerpt (the full text is a
// click away, on the session's own transcript page).
const previewBytes = 200

// sessionNodeHref is a lane node's "open" link: every node — a plain client
// request, a satellite (classifier/title) call, or a folded stack of
// streamed turns — opens the SAME destination, the session's own transcript
// page, landed on the turn that node belongs to. There used to be a second
// destination (a flat, filtered requests list) for a folded run's node; that
// page was removed in #54, so this is now the only "open" link any node has
// — see SessionHandler's ?id= handling and store.SessionTurnForRequest,
// which resolves a satellite's own id to its parent client turn.
//
// head.ID is the newest row of a folded/nested group (requestLineView.Head),
// which is a real, resolvable request id in every case: a satellite's Head
// is its own row (folding only merges same-identity streamed repeats, and a
// satellite line is never a Run), and a stack's Head is one of the streamed
// requests it stands for, which SessionTurnForRequest resolves like any
// other client row.
func sessionNodeHref(sessionKey string, head requestRowView) string {
	q := url.Values{}
	q.Set("key", sessionKey)
	q.Set("id", strconv.FormatInt(head.ID, 10))
	return "/admin/ui/session?" + q.Encode()
}

// noClientBodyPreview stands in for a session whose earliest client row has
// no captured request body — a pre-guardrail rejection with content capture
// on (#5: "nothing invisible", so the row itself still exists), content
// capture off entirely, or a client row whose only content was a system
// preamble with no user turn. All three read identically from here: there is
// nothing to preview, and the reason is a capture-page question, not a
// lanes-page one.
const noClientBodyPreview = "(no client body captured)"

// laneRow is one conversation in the sessions lane view: the aggregate,
// its already-folded/nested request lines (the exact computation the flat
// requests page uses — see foldRequestLines/attachTraceChildren), and the
// display-only bits the lane header needs.
type laneRow struct {
	store.SessionSummary
	ShortKey string

	// Active is true when this session has a live affinity pin — the same
	// "still within cache TTL" definition the nav bar's "N active" stat
	// uses. Drives the lane header's subtle "hot" dot: not merely "had a
	// request recently", but "the next turn, if there is one, still reuses
	// this session's prompt cache instead of re-routing from scratch."
	Active bool

	// PinExpiresAt is this session's affinity pin expiry, when it has one
	// (zero otherwise) — Active's underlying timestamp, kept alongside the
	// bool so the live-updates poller can tell the client when a lane's
	// dot is due to go dark without re-deriving it server-side per poll.
	PinExpiresAt time.Time

	// Lines is this session's requests, folded and nested exactly as the
	// requests page computes them: a streamed run collapses into one Run
	// line (the lane's "stack" node), and a classifier call nests under the
	// client line sharing its trace_id (a "satellite" node on that line's
	// stem). No new query or grouping logic — this is the same
	// requestLineView tree, rendered as a timeline instead of table rows.
	Lines []requestLineView

	// Threads are the session's child threads (title calls, subagent runs —
	// rows carrying a thread_key), each its own folded/nested timeline,
	// rendered collapsed beneath the main one rather than interleaved on it.
	// Lines holds the main thread only.
	Threads []laneThread

	// SatelliteCount totals every nested (non-top-level) line across Lines,
	// for the lane header's "N satellites" count. Only one nesting level
	// exists today (attachTraceChildren does not recurse), so this is a
	// flat sum of each top-level line's Children.
	SatelliteCount int

	// Flagged is how many of the lane's requests have a flagged reply (#165),
	// child threads included: those are collapsed, so the lane has to say it.
	Flagged int

	// Preview is the opening client message of the session (its earliest
	// kind="client" row's first user-role request block), truncated to
	// previewBytes. Empty when there is nothing to show — see
	// PreviewNote for why.
	Preview string

	// PreviewNote explains an empty Preview: capture is off, the row's
	// content was never captured (a guardrail rejection before capture),
	// or the session's earliest row carried no user-role block at all.
	// Rendered in place of Preview so an empty lane header reads as
	// "nothing to show and here is why", not as a blank cell.
	PreviewNote string

	// Title is the session's generated title (#114): the reply of its newest
	// title-generation call, when one was captured. Shown in the header in
	// place of Preview, which then moves to the tooltip.
	Title string

	// LastUserText is the newest text the user typed in the main thread
	// (#114), shown on its own line at the bottom of the lane. Empty when it
	// would only repeat the opening message, or nothing was captured.
	LastUserText string
}

// laneThread is one child thread on a lane: its key, a short label for the
// header ("subagent · 864e6f43"), and its own timeline.
type laneThread struct {
	Key         string
	RequestKind string
	Label       string
	Turns       int
	Errors      int
	Lines       []requestLineView
}

// threadLabel is a thread key's readable form: its request kind and the
// prompt-hash suffix that tells two threads of one kind apart.
func threadLabel(key, requestKind string) string {
	suffix := key
	if i := strings.LastIndex(key, "/"); i >= 0 {
		suffix = key[i+1:]
	}
	if requestKind == "" {
		return suffix
	}
	return requestKind + " · " + suffix
}

// splitThreads separates a lane's rows into the main thread and its child
// threads. A client row's thread is its own thread_key; a classifier row has
// none and follows the client row sharing its trace_id, so the classifier
// call a subagent turn triggered sits on that subagent's timeline. Row order
// is preserved within each part; threads come out in the order they started.
func splitThreads(rows []store.RequestRow) (main []store.RequestRow, threads []laneThread, byThread map[string][]store.RequestRow) {
	traceThread := map[string]string{}
	kinds := map[string]string{}
	for _, row := range rows {
		if row.Kind == "client" && row.ThreadKey != "" && row.TraceID != "" {
			traceThread[row.TraceID] = row.ThreadKey
		}
	}
	byThread = map[string][]store.RequestRow{}
	var order []string
	started := map[string]string{} // thread key → its earliest row's Ts
	for _, row := range rows {
		key := row.ThreadKey
		if key == "" && row.Kind != "client" {
			key = traceThread[row.TraceID]
		}
		if key == "" {
			main = append(main, row)
			continue
		}
		if _, seen := byThread[key]; !seen {
			order = append(order, key)
		}
		byThread[key] = append(byThread[key], row)
		if s, ok := started[key]; !ok || row.Ts < s {
			started[key] = row.Ts
		}
		if row.Kind == "client" && row.RequestKind != "" {
			kinds[key] = row.RequestKind
		}
	}
	sort.SliceStable(order, func(i, j int) bool { return started[order[i]] < started[order[j]] })
	for _, key := range order {
		t := laneThread{Key: key, RequestKind: kinds[key], Label: threadLabel(key, kinds[key])}
		for _, row := range byThread[key] {
			if row.Kind != "client" {
				continue
			}
			t.Turns++
			if store.IsErrorStatus(row.StatusCode) {
				t.Errors++
			}
		}
		threads = append(threads, t)
	}
	return main, threads, byThread
}

// sessionsView is the sessions lane page.
type sessionsView struct {
	viewBase

	Rows []laneRow

	// SessionlessCount is how many requests in the window have no session key.
	// It gets its own row rather than being folded into the list, because those
	// requests are not one conversation — but hiding them entirely would lose
	// real traffic (a conversation that opens with too little text is never
	// pinned, on any of its turns).
	SessionlessCount int64

	SinceRaw string
	Since    time.Duration

	// Capped says the index hit its limit, so a truncated list is not read as
	// the whole picture.
	Capped bool
	Limit  int

	// Filter state, echoed back into the toolbar — the same "the address bar
	// is the view" convention the requests page's filter form uses.
	Query      string
	ErrorsOnly bool
	ClientOnly bool

	// LiveOnly hides lanes with neither an affinity pin that is live or
	// expired within liveOnlyGraceWindow, nor a request within
	// liveActivityWindow (#140). Defaults to on: a query string with no live_only param at all
	// means "on"; everything it hides is history, not "live".
	// An explicit live_only=0 is the only way to see the unfiltered list.
	LiveOnly bool

	// InView totals the lanes actually rendered (post-filter), for the
	// detail panel's default "in view" stat grid.
	InViewSessions int
	InViewRequests int64
	InViewErrors   int64
	InViewCostUSD  float64
	InViewRealUSD  float64
}

// sessionsHandler handles GET /admin/ui/sessions: one lane per conversation,
// most recently active first, its requests (and the classifier calls they
// triggered) laid out as a timeline instead of cross-referenced against a
// separate requests list.
func (h *Handler) SessionsHandler(w http.ResponseWriter, r *http.Request) {
	if disabled := h.storeDisabled(w, r); disabled && fragmentsRequested(r) {
		return
	}
	q := r.URL.Query()

	since := defaultWindow
	if raw := q.Get("since"); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			h.fail(w, r, http.StatusBadRequest,
				`since must be a positive Go duration, e.g. "24h" or "168h"`)
			return
		}
		since = d
	}

	view := sessionsView{
		viewBase:   h.base(r.Context(), "Sessions"),
		SinceRaw:   q.Get("since"),
		Since:      since,
		Limit:      store.MaxSessionListLimit,
		Query:      q.Get("q"),
		ErrorsOnly: q.Get("errors") == "1",
		ClientOnly: q.Has("client_only"),
		LiveOnly:   q.Get("live_only") != "0",
	}
	view.Title = "sessions"

	if h.reader != nil {
		ctx := r.Context()
		w0 := store.Window{Since: time.Now().UTC().Add(-since)}
		sessions, err := h.reader.Sessions(ctx, w0, view.Limit)
		if err != nil {
			h.logger.LogError(ctx, "error", err,
				map[string]interface{}{"phase": "admin_ui_sessions"})
			h.fail(w, r, http.StatusInternalServerError, "query failed: "+err.Error())
			return
		}
		view.Capped = len(sessions) == view.Limit

		pinExpiry, err := h.reader.SessionPinExpiry(ctx, time.Now().Add(-liveOnlyGraceWindow))
		if err != nil {
			// Degrade rather than fail: the lane list itself loaded fine, and
			// the "hot" dot / live-only filter are courtesy features on top
			// of it — losing them for one request is preferable to losing
			// the whole page. Degrading here means every lane reads as
			// "not active" and live_only=1 (the default) shows only the
			// recently active ones.
			h.logger.LogError(ctx, "warn", err,
				map[string]interface{}{"phase": "admin_ui_sessions_pin_expiry"})
			pinExpiry = map[string]time.Time{}
		}
		now := time.Now()

		search, err := h.newLaneSearch(ctx, w0.Since, view.Query)
		if err != nil {
			h.logger.LogError(ctx, "error", err,
				map[string]interface{}{"phase": "admin_ui_sessions_search"})
			h.fail(w, r, http.StatusInternalServerError, "query failed: "+err.Error())
			return
		}
		for _, s := range sessions {
			if view.ErrorsOnly && s.Errors == 0 {
				continue
			}

			_, hasPin := pinExpiry[s.Key]
			if view.LiveOnly && !hasPin && !recentlyActive(s.LastSeen, now) {
				// No pin within the grace floor already applied to the
				// query, and no recent request either.
				continue
			}

			lane, err := h.buildLane(ctx, s, pinExpiry, now, w0.Since, view.ClientOnly)
			if err != nil {
				h.logger.LogError(ctx, "error", err,
					map[string]interface{}{"phase": "admin_ui_sessions_lane", "session": s.Key})
				h.fail(w, r, http.StatusInternalServerError, "query failed: "+err.Error())
				return
			}

			if !search.matches(lane) {
				continue
			}

			view.InViewSessions++
			view.InViewRequests += s.Turns
			view.InViewErrors += s.Errors
			view.InViewCostUSD += s.CostUSD
			view.InViewRealUSD += s.RealCostUSD
			view.Rows = append(view.Rows, lane)
		}

		n, err := h.reader.SessionlessRequestCount(ctx, w0)
		if err != nil {
			// Degrade rather than fail: the sessions themselves loaded, and the
			// sessionless row is a courtesy. Its absence is visible (the row is
			// simply not there), not silently wrong.
			h.logger.LogError(ctx, "warn", err,
				map[string]interface{}{"phase": "admin_ui_sessions_sessionless"})
		}
		view.SessionlessCount = n
	}

	h.render(w, r, "sessions", "session-rows", view)
}

// buildLane assembles one session's lane row: its requests (folded/nested
// exactly as the requests page computes them), its opening-message preview,
// and its Active/PinExpiresAt fields from an already-fetched pin-expiry map.
//
// Factored out of SessionsHandler so the live-tail poller (see
// SessionsTailHandler) can rebuild exactly one lane — the one whose pin
// changed — without duplicating the per-lane query and folding logic the
// full page render already has. clientOnly mirrors the toolbar's own
// "client only" chip; the poller passes the same value the page was loaded
// with, carried in the tail's own query string.
func (h *Handler) buildLane(ctx context.Context, s store.SessionSummary, pinExpiry map[string]time.Time, now time.Time, since time.Time, clientOnly bool) (laneRow, error) {
	kindFilter := ""
	if clientOnly {
		kindFilter = "client"
	}
	rows, err := h.reader.ListRequests(ctx, store.RequestFilter{
		SessionKey: s.Key,
		Since:      since,
		Limit:      maxRequestRows,
		Kind:       kindFilter,
	})
	if err != nil {
		return laneRow{}, err
	}

	lane := laneRow{SessionSummary: s, ShortKey: shortSessionKey(s.Key)}
	if expiresAt, hasPin := pinExpiry[s.Key]; hasPin {
		lane.PinExpiresAt = expiresAt
		lane.Active = !expiresAt.Before(now)
	}
	lane.Preview, lane.PreviewNote = h.lanePreview(ctx, rows)
	if h.captureContent.Load() {
		lane.Title = h.laneTitle(ctx, rows)
		lane.LastUserText = h.laneLastUserText(ctx, rows)
		if lane.LastUserText == lane.Preview {
			lane.LastUserText = ""
		}
	}

	ids := make([]int64, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	flags, err := h.reader.ReplyFlags(ctx, ids)
	if err != nil {
		h.logger.LogError(ctx, "warn", err, map[string]interface{}{"phase": "admin_ui_sessions_flags"})
	}
	lane.Flagged = len(flags)

	mainRows, threads, byThread := splitThreads(rows)
	lane.Lines = h.laneLines(s.Key, lane.ShortKey, mainRows, flags)
	for i := range threads {
		threads[i].Lines = h.laneLines(s.Key, lane.ShortKey, byThread[threads[i].Key], flags)
	}
	lane.Threads = threads
	for _, line := range lane.Lines {
		lane.SatelliteCount += len(line.Children)
	}
	return lane, nil
}

// laneLines folds and nests one timeline's rows (the main thread or one child
// thread) exactly as the requests page computes them, with each node's
// open-in-transcript link filled in.
func (h *Handler) laneLines(sessionKey, shortKey string, rows []store.RequestRow, flags map[int64][]types.ReplyFlag) []requestLineView {
	views := make([]requestRowView, 0, len(rows))
	for _, row := range rows {
		views = append(views, requestRowView{RequestRow: row, ShortSession: shortKey, Flags: flags[row.ID]})
	}
	lines := attachTraceChildren(foldRequestLines(views))
	for i := range lines {
		lines[i].OpenHref = sessionNodeHref(sessionKey, lines[i].Head)
		for j := range lines[i].Children {
			lines[i].Children[j].OpenHref = sessionNodeHref(sessionKey, lines[i].Children[j].Head)
		}
	}
	return lines
}

// lanePreview finds a lane's opening message: the earliest kind="client" row
// among rows (which ListRequests returns newest-first, so the oldest client
// row is the last one seen), and the first user-role request block it
// captured.
//
// This is a per-lane content fetch, not a new aggregate query — the same
// N+1 shape the requests page already accepts for attachTitleChildren's
// per-line ParentSessionForTitle call. Single-user, single-digit-concurrency
// scale (per the deployment this UI serves) makes that a non-issue here.
func (h *Handler) lanePreview(ctx context.Context, rows []store.RequestRow) (preview, note string) {
	if !h.captureContent.Load() {
		return "", "content capture is off — set storage.capture_content to preview messages"
	}
	var earliest *store.RequestRow
	for i := range rows {
		if rows[i].Kind == "client" {
			earliest = &rows[i]
		}
	}
	if earliest == nil {
		return "", noClientBodyPreview
	}
	blocks, _, err := h.reader.ContentForRequest(ctx, earliest.ID, false)
	if err != nil {
		h.logger.LogError(ctx, "warn", err,
			map[string]interface{}{"phase": "admin_ui_sessions_preview", "request_id": earliest.ID})
		return "", noClientBodyPreview
	}
	for _, b := range blocks {
		if b.Direction == "request" && b.Role == "user" && b.Captured {
			body := b.Body
			if len(body) > previewBytes {
				body = truncBody(body[:min(len(body), previewBytes+1)])
			}
			return strings.TrimSpace(body), ""
		}
	}
	return "", noClientBodyPreview
}

// clipPreview cuts a lane text to previewBytes on a rune boundary, the same
// limit the opening-message preview uses.
func clipPreview(s string) string {
	if len(s) > previewBytes {
		s = truncBody(s[:min(len(s), previewBytes+1)])
	}
	return strings.TrimSpace(s)
}

// laneTitle is the session's generated title: the captured reply text of the
// newest title-generation call among rows (ListRequests is newest-first, so
// the first title row with a captured reply wins). A reply that is a JSON
// object with a "title" field (how Hermes answers) is unwrapped; any other
// reply is shown as plain text. "" when no title call was captured.
func (h *Handler) laneTitle(ctx context.Context, rows []store.RequestRow) string {
	for _, row := range rows {
		if row.Kind != "client" || row.RequestKind != "title" || store.IsErrorStatus(row.StatusCode) {
			continue
		}
		blocks, _, err := h.reader.ContentForRequest(ctx, row.ID, false)
		if err != nil {
			h.logger.LogError(ctx, "warn", err,
				map[string]interface{}{"phase": "admin_ui_sessions_title", "request_id": row.ID})
			return ""
		}
		for _, b := range blocks {
			if b.Direction == "response" && b.BlockType == "text" && b.Captured {
				if t := titleFromReply(b.Body); t != "" {
					return clipPreview(t)
				}
			}
		}
	}
	return ""
}

// titleFromReply pulls the title out of a title-generation reply. Models
// answer in several loose shapes, so it accepts, in order:
//   - a markdown code fence around the reply (```json ... ```), stripped first;
//   - a JSON object with a "title" field (how Hermes answers);
//   - a JSON-ish object JSON rejects — unquoted or single-quoted key/value,
//     e.g. { title: "some title" };
//   - a "Title: some title" line;
//
// and otherwise returns the reply itself. Surrounding quotes are dropped and
// the result is collapsed to one line.
func titleFromReply(body string) string {
	body = stripCodeFence(strings.TrimSpace(body))
	if t, ok := titleField(body); ok {
		body = t
	}
	body = strings.Join(strings.Fields(body), " ")
	return trimQuotes(body)
}

// codeFence matches a whole reply wrapped in a markdown fence, with an
// optional language tag (```json).
var codeFence = regexp.MustCompile("(?s)^```[A-Za-z0-9_-]*\\s*(.*?)\\s*```$")

func stripCodeFence(s string) string {
	if m := codeFence.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return s
}

// looseTitle matches a title key in a JSON-ish object or a "Title:" line:
// the key may be bare, single- or double-quoted, followed by : or =, and
// the value quoted (either quote) or bare up to a comma, brace or line end.
var looseTitle = regexp.MustCompile(`(?im)^\s*\{?\s*["']?title["']?\s*[:=]\s*(?:"((?:[^"\\]|\\.)*)"|'((?:[^'\\]|\\.)*)'|([^,}\n]+))`)

// titleField finds a title field in s: strict JSON first (so escapes decode
// properly), then the loose match.
func titleField(s string) (string, bool) {
	var obj map[string]any
	if json.Unmarshal([]byte(s), &obj) == nil {
		for k, v := range obj {
			if t, ok := v.(string); ok && strings.EqualFold(k, "title") && strings.TrimSpace(t) != "" {
				return t, true
			}
		}
	}
	if m := looseTitle.FindStringSubmatch(s); m != nil {
		for _, g := range m[1:] {
			if t := strings.TrimSpace(g); t != "" {
				return strings.NewReplacer(`\"`, `"`, `\'`, `'`).Replace(t), true
			}
		}
	}
	return "", false
}

// trimQuotes drops one pair of matching quotes around a whole title.
func trimQuotes(s string) string {
	if len(s) >= 2 {
		if f, l := s[0], s[len(s)-1]; f == l && (f == '"' || f == '\'') {
			return strings.TrimSpace(s[1 : len(s)-1])
		}
	}
	return s
}

// laneLastUserText is the newest text the user typed in the session's main
// thread: on the newest main-thread client row, the user-role text block of
// the highest message index (tool results are user-role too, but are not
// text blocks, so they never qualify). Read through a narrow store query
// rather than the row's whole history, which every request resends.
func (h *Handler) laneLastUserText(ctx context.Context, rows []store.RequestRow) string {
	for _, row := range rows {
		if row.Kind != "client" || row.ThreadKey != "" || row.RequestKind != "" {
			continue
		}
		text, err := h.reader.LastUserText(ctx, row.ID)
		if err != nil {
			h.logger.LogError(ctx, "warn", err,
				map[string]interface{}{"phase": "admin_ui_sessions_last_user", "request_id": row.ID})
		}
		return clipPreview(text)
	}
	return ""
}

// laneSearch is the Sessions search (#114): a lane matches when the needle is
// in its key, providers, title or opening message, or anywhere in the text
// the user typed in its main thread (one store query for the whole page, see
// store.Reader.SessionsMatchingUserText). The page and the live tail share
// it, so a polled lane passes exactly the filter the page was loaded with.
type laneSearch struct {
	needle   string          // lower-cased; "" matches everything
	textHits map[string]bool // session keys whose user text contains needle
}

func (h *Handler) newLaneSearch(ctx context.Context, since time.Time, raw string) (laneSearch, error) {
	s := laneSearch{needle: strings.ToLower(strings.TrimSpace(raw))}
	if s.needle == "" {
		return s, nil
	}
	hits, err := h.reader.SessionsMatchingUserText(ctx, since, s.needle)
	if err != nil {
		return s, err
	}
	s.textHits = hits
	return s, nil
}

func (s laneSearch) matches(lane laneRow) bool {
	if s.needle == "" || s.textHits[lane.Key] {
		return true
	}
	haystack := strings.ToLower(lane.Key + " " + lane.Providers + " " + lane.Title + " " + lane.Preview)
	return strings.Contains(haystack, s.needle)
}
