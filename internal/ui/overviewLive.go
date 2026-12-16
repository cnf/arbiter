package ui

import (
	"bytes"
	"net/http"
	"strconv"
	"time"

	"github.com/cnf/arbiter/internal/store"
)

// overviewLiveResponse is what OverviewLiveHandler returns. A strip that did
// not change is omitted (nil), and the client leaves it alone.
type overviewLiveResponse struct {
	// Req and Quota are the markers this answer was read at; the client
	// sends them back on its next poll.
	Req   int64  `json:"req"`
	Quota uint64 `json:"quota"`
	// KPIs is the KPI strip's inner markup, present only when a request was
	// recorded since the caller's marker.
	KPIs *string `json:"kpis,omitempty"`
	// QuotaHTML is the quota card's markup (empty string = no card),
	// present only when the quota tracker moved.
	QuotaHTML *string `json:"quota_html,omitempty"`
	// NavCost is the Overview nav stat (24h real spend), refreshed with the
	// KPIs at no extra cost when the page's window is the nav's own 24h.
	NavCost string `json:"nav_cost,omitempty"`
}

// OverviewLiveHandler serves GET /admin/ui/overview/live?since=D&req=N&quota=G,
// polled by overviewLive.js once a minute on a visible single-window
// Overview (#113).
//
// Nothing changed: a 204 after one MAX(id) seek on requests and a mutex read
// of the quota tracker. A new request: one SummarizeWindow for the KPI strip.
// New quota numbers: the in-memory snapshots, re-rendered. The routing-flow
// diagram is never refreshed here — RoutingFlow is the page's heaviest query
// and replacing the SVG would close an open node drawer.
func (h *Handler) OverviewLiveHandler(w http.ResponseWriter, r *http.Request) {
	if h.reader == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "the event store is disabled")
		return
	}
	q := r.URL.Query()
	ctx := r.Context()

	since, err := time.ParseDuration(q.Get("since"))
	if err != nil || since <= 0 {
		writeJSONError(w, http.StatusBadRequest, `since must be a positive Go duration, e.g. "24h"`)
		return
	}
	// Unparseable markers read as 0, which simply forces a refresh.
	haveReq, _ := strconv.ParseInt(q.Get("req"), 10, 64)
	haveQuota, _ := strconv.ParseUint(q.Get("quota"), 10, 64)

	latest, err := h.reader.LatestRequestID(ctx)
	if err != nil {
		h.logger.LogError(ctx, "warn", err, map[string]interface{}{"phase": "admin_ui_overview_live"})
		writeJSONError(w, http.StatusInternalServerError, "query failed")
		return
	}
	var quotaGen uint64
	if h.quota != nil {
		quotaGen = h.quota.Gen()
	}
	if latest == haveReq && quotaGen == haveQuota {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
		return
	}

	resp := overviewLiveResponse{Req: latest, Quota: quotaGen}
	set := h.fragments["fragments"]

	if latest != haveReq {
		sum, err := h.reader.SummarizeWindow(ctx, store.Window{Since: time.Now().UTC().Add(-since)})
		if err != nil {
			h.logger.LogError(ctx, "warn", err, map[string]interface{}{"phase": "admin_ui_overview_live_summary"})
			writeJSONError(w, http.StatusInternalServerError, "query failed")
			return
		}
		var buf bytes.Buffer
		if err := set.ExecuteTemplate(&buf, "overview-kpis", singleKPIs(sum)); err != nil {
			h.logger.LogError(ctx, "warn", err, map[string]interface{}{"phase": "admin_ui_overview_live_render"})
			writeJSONError(w, http.StatusInternalServerError, "rendering failed")
			return
		}
		s := buf.String()
		resp.KPIs = &s
		// The nav's 24h spend is this very summary when the window is 24h.
		if since == 24*time.Hour {
			resp.NavCost = navCost(sum)
		}
	}

	if quotaGen != haveQuota && h.quota != nil {
		var buf bytes.Buffer
		if err := set.ExecuteTemplate(&buf, "overview-quota", quotaRows(h.quota.Snapshots(), time.Now())); err != nil {
			h.logger.LogError(ctx, "warn", err, map[string]interface{}{"phase": "admin_ui_overview_live_render"})
			writeJSONError(w, http.StatusInternalServerError, "rendering failed")
			return
		}
		s := buf.String()
		resp.QuotaHTML = &s
	}

	h.writeJSON(w, r, resp)
}
