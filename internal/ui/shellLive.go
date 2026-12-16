package ui

import (
	"bytes"
	"net/http"
	"strconv"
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
	// Stats maps a nav stat's data-nav-stat key to its new value. Only
	// in-memory stats are here; the store-backed ones (Overview spend,
	// Discovery's unseen count) stay page-load only, because refreshing them
	// would put a query on every poll.
	Stats map[string]string `json:"stats"`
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
	h.writeJSON(w, r, shellStateResponse{
		Gen:    gen,
		Banner: banner.String(),
		Stats:  map[string]string{"models": strconv.Itoa(configuredModelCount(h.cfg.Load()))},
	})
}
