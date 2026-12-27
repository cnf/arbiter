package main

import (
	"fmt"
	"log/slog"
	stdhttp "net/http"
	"strings"

	arbiterhttp "github.com/cnf/arbiter/internal/http"
	"github.com/cnf/arbiter/internal/ui"
	"github.com/gorilla/mux"
)

// newRouter registers every HTTP route. Routes are grouped here rather than
// inline in main so the /admin/* gate is exercised by a real request in tests
// rather than asserted by reading the wiring. forwardAuthHeader is the
// configured admin gate header ("" = ungated). basePath is admin.base_path,
// the subpath a reverse proxy serves Arbiter under ("" = the root): routes stay
// at the root (stripBasePath removes the prefix from a request that still
// carries it), and only the redirects below, which the browser resolves, carry
// it.
func newRouter(handler *arbiterhttp.Handler, admin *arbiterhttp.AdminHandler, stats *arbiterhttp.StatsHandler, adminUI *ui.Handler, forwardAuthHeader, basePath string) *mux.Router {
	r := mux.NewRouter()
	r.NotFoundHandler = stdhttp.HandlerFunc(notFoundJSON)
	r.HandleFunc("/", func(w stdhttp.ResponseWriter, req *stdhttp.Request) {
		stdhttp.Redirect(w, req, basePath+"/admin/ui/", stdhttp.StatusFound)
	}).Methods("GET")
	// Both chat endpoints are registered plain and /v1-prefixed, matching
	// /models below: a client's base_url convention (whether it already
	// includes /v1) shouldn't decide whether Arbiter has a route.
	r.HandleFunc("/v1/messages", handler.MessagesHandler).Methods("POST")
	r.HandleFunc("/messages", handler.MessagesHandler).Methods("POST")
	r.HandleFunc("/chat/completions", handler.CompletionsHandler).Methods("POST")
	r.HandleFunc("/v1/chat/completions", handler.CompletionsHandler).Methods("POST")
	r.HandleFunc("/responses", handler.ResponsesHandler).Methods("POST")
	r.HandleFunc("/v1/responses", handler.ResponsesHandler).Methods("POST")
	r.HandleFunc("/embeddings", handler.EmbeddingsHandler).Methods("POST")
	r.HandleFunc("/v1/embeddings", handler.EmbeddingsHandler).Methods("POST")
	r.HandleFunc("/rerank", handler.RerankHandler).Methods("POST")
	r.HandleFunc("/v1/rerank", handler.RerankHandler).Methods("POST")
	r.HandleFunc("/models", handler.ModelsHandler).Methods("GET")
	r.HandleFunc("/v1/models", handler.ModelsHandler).Methods("GET")
	r.HandleFunc("/health", func(w stdhttp.ResponseWriter, req *stdhttp.Request) {
		w.Header().Set("Content-Type", "application/json")
		if _, err := fmt.Fprint(w, `{"status":"ok"}`); err != nil {
			slog.Error("health response failed", "error", err)
		}
	}).Methods("GET")

	// Admin surface. Path-and-verb registered (not just path) so a reverse
	// proxy in front can match on either independently; Arbiter's own control
	// is the presence-only forward-auth gate.
	r.HandleFunc("/admin/reload", arbiterhttp.Gate(forwardAuthHeader, admin.ReloadHandler)).Methods("POST")
	// Clearing 429 backoff is a deliberate action, never a side effect of a
	// reload — see AdminHandler.ClearCooldownsHandler. POST-only, like reload, so
	// a fronting proxy can allow reads while denying this.
	r.HandleFunc("/admin/cooldowns/clear", arbiterhttp.Gate(forwardAuthHeader, admin.ClearCooldownsHandler)).Methods("POST")
	// Raising a budget cap for the current day or month, and undoing that
	// (#156). POST-only for the same reason.
	r.HandleFunc("/admin/caps/raise", arbiterhttp.Gate(forwardAuthHeader, admin.RaiseCapHandler)).Methods("POST")
	r.HandleFunc("/admin/caps/clear", arbiterhttp.Gate(forwardAuthHeader, admin.ClearCapHandler)).Methods("POST")
	r.HandleFunc("/admin/stats", arbiterhttp.Gate(forwardAuthHeader, stats.OverallHandler)).Methods("GET")
	r.HandleFunc("/admin/stats/providers", arbiterhttp.Gate(forwardAuthHeader, stats.ProvidersHandler)).Methods("GET")
	r.HandleFunc("/admin/stats/epochs", arbiterhttp.Gate(forwardAuthHeader, stats.EpochsHandler)).Methods("GET")
	r.HandleFunc("/admin/stats/tools", arbiterhttp.Gate(forwardAuthHeader, stats.ToolsHandler)).Methods("GET")
	r.HandleFunc("/admin/stats/session", arbiterhttp.Gate(forwardAuthHeader, stats.SessionHandler)).Methods("GET")
	// Quota windows and metered credit as JSON (#90), for a ticker or client
	// app. Read from the tracker's memory; never causes an upstream request.
	r.HandleFunc("/admin/quota", arbiterhttp.Gate(forwardAuthHeader, stats.QuotaHandler)).Methods("GET")

	// Request list and detail. Same /admin/* gate and the same path-and-verb
	// registration, so a proxy can allow reads (GET) and the reload (POST)
	// independently. The detail route takes the store's rowid, which the list
	// returns as `id`.
	r.HandleFunc("/admin/requests", arbiterhttp.Gate(forwardAuthHeader, stats.RequestsHandler)).Methods("GET")
	r.HandleFunc("/admin/requests/{id}", arbiterhttp.Gate(forwardAuthHeader, stats.RequestHandler)).Methods("GET")

	// Content surface. Only useful with storage.capture_content on; without it
	// these return empty results rather than an error, because "no content
	// stored" is a legitimate answer and the endpoints are harmless.
	r.HandleFunc("/admin/content/repeated", arbiterhttp.Gate(forwardAuthHeader, stats.RepeatedContentHandler)).Methods("GET")

	// The admin UI. Same gate, same path-and-verb registration, so the whole
	// page can be allowed or denied by a fronting proxy alongside the JSON
	// reads it renders. Order matters: the concrete routes are registered
	// before the static PathPrefix, which would otherwise shadow them.
	//
	// The asset tree is behind the gate too, deliberately: an unauthenticated
	// peer should not be able to enumerate it any more than the data. The
	// consequence is that a direct-to-loopback browser with forward_auth_header
	// set gets an unstyled 401 on everything including the CSS — see the
	// README's admin section.
	r.HandleFunc("/admin/ui/", arbiterhttp.Gate(forwardAuthHeader, func(w stdhttp.ResponseWriter, req *stdhttp.Request) {
		stdhttp.Redirect(w, req, basePath+"/admin/ui/overview", stdhttp.StatusFound)
	})).Methods("GET")
	r.HandleFunc("/admin/ui/requests/{id}/guardrail-diff", arbiterhttp.Gate(forwardAuthHeader, adminUI.GuardrailDiffHandler)).Methods("GET")
	r.HandleFunc("/admin/ui/requests/{id}/json", arbiterhttp.Gate(forwardAuthHeader, adminUI.RequestJSONHandler)).Methods("GET")

	// Conversations. The key is a query parameter, not a path segment: session
	// keys are opaque and may be arbitrary client-supplied header values, so a
	// `/` or a `:` in one would break the route. This mirrors /admin/stats/session.
	r.HandleFunc("/admin/ui/sessions", arbiterhttp.Gate(forwardAuthHeader, adminUI.SessionsHandler)).Methods("GET")
	r.HandleFunc("/admin/ui/sessions/tail", arbiterhttp.Gate(forwardAuthHeader, adminUI.SessionsTailHandler)).Methods("GET")
	// Shell state (#113): the banner and in-memory nav stats, polled by
	// shell.js; a 204 until a reload changes them.
	r.HandleFunc("/admin/ui/shell", arbiterhttp.Gate(forwardAuthHeader, adminUI.ShellStateHandler)).Methods("GET")
	r.HandleFunc("/admin/ui/session", arbiterhttp.Gate(forwardAuthHeader, adminUI.SessionHandler)).Methods("GET")

	// Overview (#54): the routing-flow page. The old pivot explorer and its
	// series.json chart endpoint were deleted with it — the rebuild is
	// greenfield, so nothing of that page survives to route to.
	r.HandleFunc("/admin/ui/overview", arbiterhttp.Gate(forwardAuthHeader, adminUI.OverviewHandler)).Methods("GET")
	// Live KPI/quota refresh (#113): 204 unless a request or a quota poll
	// landed since the caller's markers; never re-runs the flow query.
	r.HandleFunc("/admin/ui/overview/live", arbiterhttp.Gate(forwardAuthHeader, adminUI.OverviewLiveHandler)).Methods("GET")
	// The per-node drawer, fetched on click. Registered before nothing in
	// particular, but kept adjacent to its page: it is a fragment-only endpoint
	// and has no full-page form.
	r.HandleFunc("/admin/ui/overview/node", arbiterhttp.Gate(forwardAuthHeader, adminUI.OverviewNodeHandler)).Methods("GET")
	r.HandleFunc("/admin/ui/overview/node/close", arbiterhttp.Gate(forwardAuthHeader, adminUI.OverviewNodeCloseHandler)).Methods("GET")

	// Config (#77 phase 1): a read-only YAML dump of the live, resolved
	// config. Does not depend on the event store, unlike every other page
	// here, so it is reachable even with storage.path unset.
	r.HandleFunc("/admin/ui/config", arbiterhttp.Gate(forwardAuthHeader, adminUI.ConfigHandler)).Methods("GET")
	// The config page's dry-run form (#106): POST traces a request against the
	// live config without sending it anywhere.
	r.HandleFunc("/admin/ui/config/dryrun", arbiterhttp.Gate(forwardAuthHeader, adminUI.DryRunHandler)).Methods("GET", "POST")
	// Models: every declared provider model with its catalog data and
	// recorded usage. Config-backed like /admin/ui/config, so it renders with
	// storage.path unset (without the usage columns).
	r.HandleFunc("/admin/ui/models", arbiterhttp.Gate(forwardAuthHeader, adminUI.ModelsHandler)).Methods("GET")
	// Endpoints (#127): stats and the newest calls for /v1/embeddings and
	// /v1/rerank, which carry no session and so have no lane.
	r.HandleFunc("/admin/ui/endpoints", arbiterhttp.Gate(forwardAuthHeader, adminUI.EndpointsHandler)).Methods("GET")
	// Stats: usage per calendar day, charts and a table.
	r.HandleFunc("/admin/ui/stats", arbiterhttp.Gate(forwardAuthHeader, adminUI.StatsHandler)).Methods("GET")

	// Discovery: the blocks that recur across requests, and the drill-down from
	// one block to the requests containing it. The block page takes ?hash= rather
	// than a path segment because a content hash is hex and long, and a segment
	// would need its own escaping rules for a value that is already opaque.
	r.HandleFunc("/admin/ui/content/repeated", arbiterhttp.Gate(forwardAuthHeader, adminUI.DiscoveryHandler)).Methods("GET")
	r.HandleFunc("/admin/ui/content/block", arbiterhttp.Gate(forwardAuthHeader, adminUI.BlockRequestsHandler)).Methods("GET")
	// The workspace pane's on-demand full-body fetch (#50 follow-up):
	// fragment-only, no full-page form, since the row's own htmx entry into
	// workspace mode is its only caller.
	r.HandleFunc("/admin/ui/content/block/body", arbiterhttp.Gate(forwardAuthHeader, adminUI.DiscoveryBlockBodyHandler)).Methods("GET")
	// The state-cycle endpoint: the first POST under /admin/ui/ — every other
	// route here is a read. Registered with its own Methods("POST") the same
	// way /admin/reload is, so a fronting proxy's forward_auth gate can allow
	// every GET under /admin/ui/ while still denying this one specifically, if
	// it chooses to draw that line.
	r.HandleFunc("/admin/ui/content/repeated/state", arbiterhttp.Gate(forwardAuthHeader, adminUI.DiscoverySetStateHandler)).Methods("POST")
	// PathPrefix, not HandleFunc: gorilla/mux's HandleFunc matches the exact
	// path, so a static route registered that way serves only "/static/" and
	// 404s every asset under it — which is exactly what a first version did.
	// Gate takes and returns an http.HandlerFunc, so the handler is passed as a
	// method value rather than as an http.Handler.
	r.PathPrefix("/admin/ui/static/").HandlerFunc(arbiterhttp.Gate(forwardAuthHeader, adminUI.StaticHandler)).Methods("GET")
	return r
}

// stripBasePath removes admin.base_path from a request that still carries it,
// so Arbiter answers both a proxy that strips the prefix and one that passes
// it through (#129). A request without the prefix is served unchanged: the
// API keeps answering at the root whatever the proxy does. A bare base path
// ("/arbiter") becomes "/", which redirects into the UI. Config validation
// keeps the prefix off Arbiter's own top-level paths, so stripping it can
// never rewrite one of Arbiter's own requests.
func stripBasePath(basePath string, h stdhttp.Handler) stdhttp.Handler {
	if basePath == "" {
		return h
	}
	strip := func(p string) (string, bool) {
		if p == basePath {
			return "/", true
		}
		if strings.HasPrefix(p, basePath+"/") {
			return p[len(basePath):], true
		}
		return p, false
	}
	return stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, req *stdhttp.Request) {
		p, ok := strip(req.URL.Path)
		if !ok {
			h.ServeHTTP(w, req)
			return
		}
		r2 := req.Clone(req.Context())
		r2.URL.Path = p
		if req.URL.RawPath != "" {
			// RawPath is only set when it differs from Path's own encoding;
			// a value that no longer lines up with the new Path is dropped
			// rather than kept stale.
			if rp, rok := strip(req.URL.RawPath); rok {
				r2.URL.RawPath = rp
			} else {
				r2.URL.RawPath = ""
			}
		}
		h.ServeHTTP(w, r2)
	})
}

// notFoundJSON answers an unmatched route with a JSON body instead of Go's
// default plain-text "404 page not found", so a client parsing every
// response as JSON (the common case for an API proxy) doesn't choke on one
// that isn't.
func notFoundJSON(w stdhttp.ResponseWriter, _ *stdhttp.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(stdhttp.StatusNotFound)
	_, _ = w.Write([]byte(`{"code":404,"detail":"Not Found"}`))
}
