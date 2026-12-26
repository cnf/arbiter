package main

import (
	"log"
	"net/http"

	"github.com/cnf/arbiter/internal/logging"
	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/internal/ui"
	"github.com/gorilla/mux"
)

// realpreview serves the UI read-only against the real production DB, for
// visual verification only — no writes, no port shared with the real
// binary, throwaway process killed at the end of the check.
func main() {
	reader, err := store.OpenReader("build/livecheck.db")
	if err != nil {
		log.Fatal(err)
	}
	logger := logging.NewStdoutLogger("error")
	h := ui.New(reader, logger)

	r := mux.NewRouter()
	r.HandleFunc("/admin/ui/requests/{id}/guardrail-diff", h.GuardrailDiffHandler).Methods("GET")
	r.HandleFunc("/admin/ui/sessions", h.SessionsHandler).Methods("GET")
	r.HandleFunc("/admin/ui/sessions/tail", h.SessionsTailHandler).Methods("GET")
	r.HandleFunc("/admin/ui/session", h.SessionHandler).Methods("GET")
	r.HandleFunc("/admin/ui/overview", h.OverviewHandler).Methods("GET")
	r.HandleFunc("/admin/ui/overview/node", h.OverviewNodeHandler).Methods("GET")
	r.HandleFunc("/admin/ui/overview/node/close", h.OverviewNodeCloseHandler).Methods("GET")
	r.HandleFunc("/admin/ui/stats", h.StatsHandler).Methods("GET")
	r.HandleFunc("/admin/ui/models", h.ModelsHandler).Methods("GET")
	r.HandleFunc("/admin/ui/endpoints", h.EndpointsHandler).Methods("GET")
	r.HandleFunc("/admin/ui/config", h.ConfigHandler).Methods("GET")
	r.HandleFunc("/admin/ui/shell", h.ShellStateHandler).Methods("GET")
	r.HandleFunc("/admin/ui/overview/live", h.OverviewLiveHandler).Methods("GET")
	r.HandleFunc("/admin/ui/requests/{id}/json", h.RequestJSONHandler).Methods("GET")
	r.HandleFunc("/admin/ui/content/block/body", h.DiscoveryBlockBodyHandler).Methods("GET")
	r.HandleFunc("/admin/ui/content/repeated", h.DiscoveryHandler).Methods("GET")
	r.HandleFunc("/admin/ui/content/block", h.BlockRequestsHandler).Methods("GET")
	r.PathPrefix("/admin/ui/static/").HandlerFunc(h.StaticHandler).Methods("GET")

	// Any other path lands on a page rather than a bare 404.
	r.NotFoundHandler = http.RedirectHandler("/admin/ui/stats", http.StatusFound)

	log.Println("READ-ONLY preview: http://127.0.0.1:8097/admin/ui/stats")
	log.Fatal(http.ListenAndServe("127.0.0.1:8097", r))
}
