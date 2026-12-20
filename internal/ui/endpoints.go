// The Endpoints page (#127 follow-up): one line per client endpoint (chat and
// one-shot), so which ones are in use reads at a glance, then the one-shot
// endpoints — /v1/embeddings and /v1/rerank — in detail. Their calls carry no
// session key and no transcript, so neither the Sessions lanes nor a
// transcript shows them; here they get a stats table per provider/model over
// a window, and the newest calls under it. Chat detail lives on the other
// pages, so chat gets the summary line only.
package ui

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/pkg/types"
)

// endpointsRecentLimit caps the call list. It is a glance at what just
// happened, not a browser: older calls are in /admin/requests.
const endpointsRecentLimit = 100

// endpointsView is the page's data.
type endpointsView struct {
	viewBase
	SinceRaw string
	// Summary is one line per endpoint, chat endpoints included, so which
	// ones are in use reads at a glance.
	Summary []endpointSummary
	// Groups are the stats table rows, one endpoint's rows together.
	Groups []endpointsGroup
	// Recent is the newest calls in the window, newest first.
	Recent []store.RequestRow
	// RecentCapped is set when the window holds more calls than are listed.
	RecentCapped bool
	RecentLimit  int
	// StatsErr is set when a store read failed; the rest still renders.
	StatsErr string
}

// endpointsGroup is one endpoint's block in the stats table.
type endpointsGroup struct {
	Route string // "/v1/embeddings"
	Kind  string // "embedding"
	Rows  []store.EndpointUsage
	// Totals across the endpoint's rows (latency percentiles excluded: they
	// do not add up).
	Requests, Errors, Fallbacks, InputTokens int64
	CostUSD, RealCostUSD                     float64
}

// endpointSummary is one endpoint's line in the summary table. Usage is the
// zero value (Requests 0) for an endpoint with no calls in the window.
type endpointSummary struct {
	Route string
	Usage store.FormatUsage
}

// chatEndpoints maps the chat endpoints to the format their rows are recorded
// with (translator.Translate sets it per ingress). /v1/models and /health are
// not listed: they are never recorded.
var chatEndpoints = []struct{ Route, Format string }{
	{"/v1/messages", "anthropic"},
	{"/v1/chat/completions", "openai"},
	{"/v1/responses", "responses"},
}

// buildEndpointSummary lays out one line per endpoint: chat ones first, then
// the one-shot ones, every one present whether called or not. A recorded
// format no endpoint claims (one since removed) gets a line of its own after
// them, named by the format.
func buildEndpointSummary(usage []store.FormatUsage) []endpointSummary {
	var out []endpointSummary
	index := map[string]int{}
	for _, c := range chatEndpoints {
		index[c.Format] = len(out)
		out = append(out, endpointSummary{Route: c.Route, Usage: store.FormatUsage{Format: c.Format}})
	}
	for _, e := range types.OneShotEndpoints() {
		index[e.Format] = len(out)
		out = append(out, endpointSummary{Route: e.Route, Usage: store.FormatUsage{Format: e.Format}})
	}
	for _, u := range usage {
		if i, ok := index[u.Format]; ok {
			out[i].Usage = u
			continue
		}
		out = append(out, endpointSummary{Route: u.Format, Usage: u})
	}
	return out
}

// EndpointsHandler handles GET /admin/ui/endpoints.
func (h *Handler) EndpointsHandler(w http.ResponseWriter, r *http.Request) {
	view := endpointsView{viewBase: h.base(r.Context(), "Endpoints"), RecentLimit: endpointsRecentLimit}
	view.Title = "endpoints"

	since := overviewDefaultWindow
	view.SinceRaw = r.URL.Query().Get("since")
	if view.SinceRaw != "" {
		d, err := time.ParseDuration(view.SinceRaw)
		if err != nil || d <= 0 {
			h.fail(w, r, http.StatusBadRequest,
				`since must be a positive Go duration, e.g. "24h" or "168h"`)
			return
		}
		since = d
	} else {
		view.SinceRaw = defaultSinceChoice
	}

	if h.reader != nil {
		win := store.WindowFrom(since)
		formats, err := h.reader.FormatUsage(r.Context(), win)
		if err != nil {
			h.logger.LogError(r.Context(), "warn", err,
				map[string]interface{}{"phase": "admin_ui_endpoints_formats"})
			view.StatsErr = "reading recorded calls failed: " + err.Error()
		} else {
			view.Summary = buildEndpointSummary(formats)
		}
		usage, err := h.reader.EndpointUsage(r.Context(), win)
		if err != nil {
			h.logger.LogError(r.Context(), "warn", err,
				map[string]interface{}{"phase": "admin_ui_endpoints_usage"})
			view.StatsErr = "reading recorded calls failed: " + err.Error()
		} else {
			view.Groups = groupEndpointUsage(usage)
		}
		recent, err := h.reader.RecentOneShotRequests(r.Context(), win, endpointsRecentLimit+1)
		if err != nil {
			h.logger.LogError(r.Context(), "warn", err,
				map[string]interface{}{"phase": "admin_ui_endpoints_recent"})
			view.StatsErr = "reading recorded calls failed: " + err.Error()
		} else {
			if len(recent) > endpointsRecentLimit {
				recent, view.RecentCapped = recent[:endpointsRecentLimit], true
			}
			view.Recent = recent
		}
	}
	h.render(w, r, "endpoints", "endpoints-body", view)
}

// groupEndpointUsage splits the store's rows into one block per endpoint, in
// the endpoints' own order. Every endpoint gets a block, called or not, so
// an endpoint with no traffic reads as "no calls" rather than as missing.
// A recorded kind no endpoint claims (an endpoint since removed) gets a
// block of its own after them, named by its kind.
func groupEndpointUsage(usage []store.EndpointUsage) []endpointsGroup {
	var out []endpointsGroup
	index := map[string]int{}
	for _, e := range types.OneShotEndpoints() {
		index[e.Kind] = len(out)
		out = append(out, endpointsGroup{Route: e.Route, Kind: e.Kind})
	}
	for _, u := range usage {
		i, ok := index[u.RequestKind]
		if !ok {
			i = len(out)
			index[u.RequestKind] = i
			out = append(out, endpointsGroup{Route: u.RequestKind, Kind: u.RequestKind})
		}
		g := &out[i]
		g.Rows = append(g.Rows, u)
		g.Requests += u.Requests
		g.Errors += u.Errors
		g.Fallbacks += u.Fallbacks
		g.InputTokens += u.InputTokens
		g.CostUSD += u.CostUSD
		g.RealCostUSD += u.RealCostUSD
	}
	return out
}

// fmtPer1kItems is the per-1k-items list cost cell: "—" when no counted row
// carries an item count (chat, or rows recorded before item_count).
func fmtPer1kItems(u store.EndpointUsage) string {
	v, ok := u.CostPer1kItems()
	if !ok {
		return "—"
	}
	return fmtUSD(v)
}

// fmtItems is an item-count cell: "—" for 0, which means unknown here (a
// one-shot call always carries at least one item), never zero.
func fmtItems(n int64) string {
	if n <= 0 {
		return "—"
	}
	return fmtTokens(n)
}

// endpointRoute is the client-facing path for a recorded request kind, the
// kind itself when no endpoint claims it.
func endpointRoute(kind string) string {
	if e := types.EndpointForKind(kind); e != nil {
		return e.Route
	}
	return kind
}

// endpointsCallsFor24h is the nav bar's Endpoints stat: one-shot calls over
// the last day. A failure costs only the stat, which degrades to a dash.
func (h *Handler) endpointsCallsFor24h(ctx context.Context) (string, bool) {
	if h.reader == nil {
		return "", false
	}
	n, err := h.reader.OneShotCallCount(ctx, store.WindowFrom(24*time.Hour))
	if err != nil {
		h.logger.LogError(ctx, "warn", err,
			map[string]interface{}{"phase": "admin_ui_nav_endpoints_calls"})
		return "", false
	}
	return strconv.FormatInt(n, 10), true
}
