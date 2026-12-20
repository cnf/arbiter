package ui

import (
	"context"
	"strconv"
)

// discoveryCount returns the nav's unseen-pattern count from memory,
// computing it on first use (or after a failed count). ok is false when the
// store is disabled or the count cannot be had.
func (h *Handler) discoveryCount(ctx context.Context) (int64, bool) {
	if h.reader == nil {
		return 0, false
	}
	if n := h.discoveryUnseen.Load(); n >= 0 {
		return n, true
	}
	// The page being rendered shows the fresh value itself, so this first
	// count does not move the shell generation: a bump here would land after
	// base() read it and send every open page one pointless refetch.
	h.recountDiscovery(ctx, false)
	n := h.discoveryUnseen.Load()
	return n, n >= 0
}

// DiscoveryChanged recounts the unseen patterns after something changed the
// tables the count reads. The sweeper calls it after a rollup that folded new
// content in (cmd/arbiter/store.go); the state handler calls it after a mark.
// When the count moved, the shell generation moves too, so open pages pick
// the badge up on their next shell check.
func (h *Handler) DiscoveryChanged(ctx context.Context) {
	if h.reader == nil {
		return
	}
	h.recountDiscovery(ctx, true)
}

func (h *Handler) recountDiscovery(ctx context.Context, notify bool) {
	h.discoveryMu.Lock()
	defer h.discoveryMu.Unlock()
	n, err := h.reader.UnseenDiscoveryCount(ctx, discoveryDefaultMinSessions)
	if err != nil {
		h.logger.LogError(ctx, "warn", err, map[string]interface{}{"phase": "admin_ui_nav_discovery_unseen"})
		// Unknown again: the next page load retries rather than showing a
		// number that may be stale.
		n = -1
	}
	if h.discoveryUnseen.Swap(n) != n && notify {
		h.shellGen.Add(1)
	}
}

// discoveryStats is the shell poll's view of the badge: the value and
// whether it carries the attention style. Absent when unknown.
func (h *Handler) discoveryStats(stats map[string]string) {
	if n := h.discoveryUnseen.Load(); n >= 0 {
		stats["discovery"] = strconv.FormatInt(n, 10)
	}
}
