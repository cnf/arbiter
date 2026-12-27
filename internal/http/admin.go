package http

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/cnf/arbiter/internal/logging"
	"github.com/cnf/arbiter/internal/pipeline"
)

// ReloadFunc reloads Arbiter's configuration, returning an error if the
// config failed to load, validate, or build (in which case the previous
// configuration keeps serving). It is supplied by the caller rather than
// implemented here so the HTTP layer never owns config policy — the same
// reload the file watcher uses is the one this endpoint triggers.
type ReloadFunc func(ctx context.Context) error

// ClearCooldownsFunc drops every provider's 429 backoff, returning how many were
// active. Supplied by the caller for the same reason ReloadFunc is: the HTTP
// layer does not own routing state.
//
// This exists because a config reload deliberately does NOT clear cooldowns. The
// user's reasoning: a reload is what you do while fixing something, so clearing
// as a side effect of an unrelated edit re-opens a flood you were already
// backing off from. Clearing therefore wants its own deliberate action.
type ClearCooldownsFunc func() int

// CapRaiser changes budget caps for the current period (#156);
// *pipeline.UsageLedger in production.
type CapRaiser interface {
	RaiseBudget(provider, period string, limit float64) error
	ClearBudgetRaise(provider, period string) (bool, error)
}

// AdminHandler serves Arbiter's /admin/* surface. Requests reaching it are
// assumed already gated (see Gate); it carries no auth of its own.
type AdminHandler struct {
	logger         logging.Logger
	reload         ReloadFunc
	clearCooldowns ClearCooldownsFunc
	capMeters      func() []pipeline.CapMeter // see SetCaps
	capRaiser      CapRaiser
}

// NewAdminHandler builds the admin surface around a reload it may trigger.
func NewAdminHandler(reload ReloadFunc, l logging.Logger) *AdminHandler {
	return &AdminHandler{logger: l, reload: reload}
}

// SetClearCooldowns supplies the cooldown-reset action. Kept as a setter rather
// than a constructor argument so existing callers (and tests) that do not care
// about cooldowns are unaffected — the same shape SetCaptureContent uses on the
// pipeline.
func (h *AdminHandler) SetClearCooldowns(f ClearCooldownsFunc) {
	h.clearCooldowns = f
}

// ClearCooldownsHandler handles POST /admin/cooldowns/clear: it drops every
// provider's 429 backoff and reports how many were active, so the operator gets
// feedback rather than silence.
func (h *AdminHandler) ClearCooldownsHandler(w http.ResponseWriter, r *http.Request) {
	if h.clearCooldowns == nil {
		writeError(w, http.StatusServiceUnavailable, "cooldown state is not available")
		return
	}
	n := h.clearCooldowns()
	h.logger.LogError(r.Context(), "info",
		fmt.Errorf("cooldowns cleared"), map[string]interface{}{"phase": "admin_clear_cooldowns", "active": n})
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"status":"cleared","active":%d}`, n)
}

// SetCaps supplies what the cap actions work on: meters reports every cap the
// live config sets, and raiser holds the raises.
func (h *AdminHandler) SetCaps(meters func() []pipeline.CapMeter, raiser CapRaiser) {
	h.capMeters, h.capRaiser = meters, raiser
}

// CapsReport is the body of a cap action: what happened, and every cap as it
// stands now, in the form GET /admin/quota uses.
type CapsReport struct {
	Status string   `json:"status"` // "raised", "cleared" or "not raised"
	Note   string   `json:"note,omitempty"`
	Caps   []CapUse `json:"caps"`
}

// RaiseCapHandler handles POST /admin/caps/raise with the parameters provider
// (empty for the budget of all providers together), period and limit: it raises
// that budget cap to limit until the period resets. Only a configured cap can
// be raised, and only above its configured value; anything else is a 400, so a
// typo cannot look like it worked.
func (h *AdminHandler) RaiseCapHandler(w http.ResponseWriter, r *http.Request) {
	provider, period, ok := h.capParams(w, r)
	if !ok {
		return
	}
	limit, err := strconv.ParseFloat(r.Form.Get("limit"), 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("limit must be an amount in US dollars, got %q", r.Form.Get("limit")))
		return
	}
	meter, ok := h.budgetMeter(provider, period)
	if !ok {
		writeError(w, http.StatusBadRequest, noBudget(provider, period))
		return
	}
	if limit <= meter.Configured {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("limit %v is not above the configured cap of %v; a raise cannot lower a cap", limit, meter.Configured))
		return
	}
	if err := h.capRaiser.RaiseBudget(provider, period, limit); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	h.logger.LogError(r.Context(), "info", errors.New("budget cap raised"), map[string]interface{}{
		"phase": "admin_raise_cap", "cap_provider": provider, "period": period, "limit": limit, "configured": meter.Configured})
	h.writeCaps(w, r, "raised", "lasts until the cap's resets_at; restarting Arbiter drops it earlier")
}

// ClearCapHandler handles POST /admin/caps/clear with the parameters provider
// and period: it drops a raise, which puts the configured cap back.
func (h *AdminHandler) ClearCapHandler(w http.ResponseWriter, r *http.Request) {
	provider, period, ok := h.capParams(w, r)
	if !ok {
		return
	}
	had, err := h.capRaiser.ClearBudgetRaise(provider, period)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !had {
		if _, ok := h.budgetMeter(provider, period); !ok {
			writeError(w, http.StatusBadRequest, noBudget(provider, period))
			return
		}
		h.writeCaps(w, r, "not raised", "")
		return
	}
	h.logger.LogError(r.Context(), "info", errors.New("budget cap raise cleared"), map[string]interface{}{
		"phase": "admin_clear_cap", "cap_provider": provider, "period": period})
	h.writeCaps(w, r, "cleared", "")
}

// capParams reads which cap a request is about, from the query or a form body,
// and answers the request itself when it cannot. provider has to be present
// even when empty, so leaving it out does not change the total budget.
func (h *AdminHandler) capParams(w http.ResponseWriter, r *http.Request) (provider, period string, ok bool) {
	if h.capMeters == nil || h.capRaiser == nil {
		writeError(w, http.StatusServiceUnavailable, "budget caps are not available")
		return "", "", false
	}
	if err := r.ParseForm(); err != nil {
		writeError(w, http.StatusBadRequest, "bad parameters: "+err.Error())
		return "", "", false
	}
	if !r.Form.Has("provider") {
		writeError(w, http.StatusBadRequest, "provider is required; leave its value empty for the budget of all providers together")
		return "", "", false
	}
	period = r.Form.Get("period")
	if period != "day" && period != "month" {
		writeError(w, http.StatusBadRequest, fmt.Sprintf(`period must be "day" or "month", got %q`, period))
		return "", "", false
	}
	return r.Form.Get("provider"), period, true
}

// budgetMeter is the meter of one configured budget cap.
func (h *AdminHandler) budgetMeter(provider, period string) (pipeline.CapMeter, bool) {
	for _, m := range h.capMeters() {
		if m.Kind == "budget" && m.Provider == provider && m.Period == period {
			return m, true
		}
	}
	return pipeline.CapMeter{}, false
}

func noBudget(provider, period string) string {
	if provider == "" {
		return fmt.Sprintf("no budget per %s is configured for all providers together", period)
	}
	return fmt.Sprintf("no budget per %s is configured for a provider %q", period, provider)
}

func (h *AdminHandler) writeCaps(w http.ResponseWriter, r *http.Request, status, note string) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(CapsReport{Status: status, Note: note, Caps: capUses(h.capMeters())}); err != nil {
		h.logger.LogError(r.Context(), "error", err, map[string]interface{}{"phase": "encode_caps"})
	}
}

// ReloadHandler handles POST /admin/reload: it reloads the config and reports
// the outcome. A rejected reload is a 500 — the request was well-formed, but
// Arbiter could not do what it asked, and the previous config is still
// serving (so the caller knows nothing changed).
func (h *AdminHandler) ReloadHandler(w http.ResponseWriter, r *http.Request) {
	if err := h.reload(r.Context()); err != nil {
		h.logger.LogError(r.Context(), "error", err, map[string]interface{}{"phase": "admin_reload"})
		writeError(w, http.StatusInternalServerError, "reload rejected: "+err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"status":"reloaded"}`))
}

// Gate wraps an /admin/* handler with the config-driven forward-auth check: a
// request lacking the configured header is rejected 401 before the inner
// handler runs. An empty header name means the gate is open.
//
// This checks only that the header is *present*; it cannot and does not
// verify who set it. It is therefore an access control only insofar as
// Arbiter's listener is reachable exclusively through a proxy that sets the
// header — the binding (loopback/unix socket/tailnet) is the actual control.
func Gate(header string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if header != "" && r.Header.Get(header) == "" {
			writeError(w, http.StatusUnauthorized, "missing "+header)
			return
		}
		next(w, r)
	}
}
