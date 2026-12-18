package ui

import (
	"net/http"

	"github.com/cnf/arbiter/internal/store"
)

// sessionOverview is the transcript's session-wide inspector (#94): what the
// pane shows when the page opens, and whenever the pinned "overview" entry
// above #1 is selected. Every figure covers the whole session, not the loaded
// page.
type sessionOverview struct {
	Stats   store.SessionStats
	Threads []sessionThreadOption

	// LatestContext is the newest client turn's context breakdown, which is
	// the conversation's current context size. nil when there is nothing
	// captured to show.
	LatestContext *contextUsageView
	LatestSeq     int64

	// StatsErr marks a failed stats read, so the pane says so instead of
	// showing zeroes as if they were real.
	StatsErr bool
}

// HasCache reports whether any prompt tokens moved, so the template can tell
// a real 0% cache hit from nothing having been cacheable.
func (o *sessionOverview) HasCache() bool { return o.Stats.Cacheable() }

// buildOverview reads the overview. Each read degrades on its own, as
// fillTranscript's do: a failed context query still leaves the stats.
func (h *Handler) buildOverview(r *http.Request, view *sessionView) *sessionOverview {
	ctx := r.Context()
	o := &sessionOverview{Threads: view.Threads}
	logWarn := func(phase string, err error) {
		h.logger.LogError(ctx, "warn", err, map[string]interface{}{"phase": phase, "session": view.Key})
	}

	stats, err := h.reader.SessionStats(ctx, view.Key)
	if err != nil {
		logWarn("admin_ui_transcript_overview_stats", err)
		o.StatsErr = true
	}
	o.Stats = stats

	if view.Total > 0 {
		o.LatestSeq = view.Total
		id, ok, err := h.reader.SessionTurnAt(ctx, view.Key, int(view.Total))
		if err != nil {
			logWarn("admin_ui_transcript_overview_latest", err)
		} else if ok {
			o.LatestContext = h.requestContextUsage(r, id)
		}
	}
	return o
}

// requestContextUsage is one request's breakdown, read on its own — the
// latest turn is usually not on the first page, so the page's batched usage
// does not have it.
func (h *Handler) requestContextUsage(r *http.Request, id int64) *contextUsageView {
	ctx := r.Context()
	row, ok, err := h.reader.GetRequest(ctx, id)
	if err != nil || !ok {
		if err != nil {
			h.logger.LogError(ctx, "warn", err, map[string]interface{}{"phase": "admin_ui_transcript_overview_latest"})
		}
		return nil
	}
	usage, err := h.reader.ContextUsage(ctx, []int64{id})
	if err != nil {
		h.logger.LogError(ctx, "warn", err, map[string]interface{}{"phase": "admin_ui_transcript_overview_latest"})
		return nil
	}
	return buildContextUsage(usage[id],
		promptTokens(h.providerType(row.Provider), row.InputTokens, row.CacheReadTokens, row.CacheWriteTokens))
}
