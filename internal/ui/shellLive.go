package ui

import (
	"bytes"
	"net/http"
	"strconv"
	"time"
)

// shellStateResponse is what ShellStateHandler returns when the shell state
// moved since the caller's generation.
type shellStateResponse struct {
	// Gen is the generation this state was read at; the client polls from
	// it next.
	Gen uint64 `json:"gen"`
	// Banner is the rejected-config banner's markup, empty when no load is
	// currently rejected.
	Banner string `json:"banner"`
	// Config is the markup of the header's Config stat.
	Config string `json:"config"`
	// Stats maps a nav stat's data-nav-stat key to its new value. Only
	// in-memory stats are here (Models from the config, Discovery's unseen
	// count, which is kept in memory and recounted on change); the Overview
	// spend stays with the Overview's own refresh and Sessions with its tail.
	Stats map[string]string `json:"stats"`
	// Attention says, per stat key, whether the stat carries the errval
	// highlight (Discovery's badge when anything is unseen).
	Attention map[string]bool `json:"attention,omitempty"`
}

// ShellStateHandler serves GET /admin/ui/shell?gen=N, polled by shell.js on
// every page (#113). When the shell state's generation is still N it answers
// 204 with no body: one atomic load, no store query, no render. Only after a
// reload or a rejected reload does it render the banner and return the new
// values.
func (h *Handler) ShellStateHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	// Read the generation before the state it covers, as base() does.
	gen := h.shellGen.Load()
	if raw := r.URL.Query().Get("gen"); raw != "" {
		if n, err := strconv.ParseUint(raw, 10, 64); err == nil && n == gen {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}

	var banner bytes.Buffer
	data := viewBase{Rejected: h.rejected.Load()}
	if err := h.fragments["fragments"].ExecuteTemplate(&banner, "shellBanner", data); err != nil {
		h.logger.LogError(r.Context(), "warn", err,
			map[string]interface{}{"phase": "admin_ui_shell_banner"})
		writeJSONError(w, http.StatusInternalServerError, "rendering failed")
		return
	}
	var cfgStat bytes.Buffer
	if err := h.fragments["fragments"].ExecuteTemplate(&cfgStat, "configStat", h.configStat(time.Now())); err != nil {
		h.logger.LogError(r.Context(), "warn", err,
			map[string]interface{}{"phase": "admin_ui_shell_config_stat"})
		writeJSONError(w, http.StatusInternalServerError, "rendering failed")
		return
	}
	stats := map[string]string{"models": strconv.Itoa(configuredModelCount(h.cfg.Load()))}
	h.discoveryStats(stats)
	resp := shellStateResponse{Gen: gen, Banner: banner.String(), Config: cfgStat.String(), Stats: stats}
	if v, ok := stats["discovery"]; ok {
		resp.Attention = map[string]bool{"discovery": v != "0"}
	}
	h.writeJSON(w, r, resp)
}
