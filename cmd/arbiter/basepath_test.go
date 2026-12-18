package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gorilla/mux"

	"github.com/cnf/arbiter/internal/config"
)

// basePathRouter is the real route table under admin.base_path "/arbiter",
// wrapped the way main wraps it.
func basePathRouter(t *testing.T) http.Handler {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "arbiter.yaml")
	if err := os.WriteFile(path, []byte(validConfigA), 0o600); err != nil {
		t.Fatal(err)
	}
	_, r := newTestRouterAt(t, path, "", "/arbiter")
	return r
}

func get(r http.Handler, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

// A proxy may strip the prefix or pass it through (#129): each admin, UI and
// API path answers the same either way.
func TestBasePathServedStrippedAndUnstripped(t *testing.T) {
	r := basePathRouter(t)
	for _, p := range []string{
		"/health",
		"/v1/models",
		"/models",
		"/admin/ui/config",
		"/admin/ui/static/app.css",
	} {
		plain, prefixed := get(r, p), get(r, "/arbiter"+p)
		if plain.Code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", p, plain.Code)
		}
		if prefixed.Code != plain.Code {
			t.Errorf("GET /arbiter%s = %d, want %d like the stripped path", p, prefixed.Code, plain.Code)
		}
		if prefixed.Body.String() != plain.Body.String() && !strings.HasPrefix(p, "/admin/ui/") {
			t.Errorf("GET /arbiter%s body differs from GET %s", p, p)
		}
	}
	// The UI page is rendered fresh each time (its clock may tick), so for it
	// check the prefixed request reached the page, not byte equality.
	if body := get(r, "/arbiter/admin/ui/config").Body.String(); !strings.Contains(body, `href="/arbiter/admin/ui/static/app.css`) {
		t.Errorf("GET /arbiter/admin/ui/config did not render the config page; body = %.300s", body)
	}

	// The bare prefix, with or without its slash, lands in the UI.
	for _, p := range []string{"/arbiter", "/arbiter/"} {
		rec := get(r, p)
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/arbiter/admin/ui/" {
			t.Errorf("GET %s = %d Location %q, want 302 to /arbiter/admin/ui/", p, rec.Code, rec.Header().Get("Location"))
		}
	}

	// POST routes take the same path through the strip.
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/arbiter/v1/messages", strings.NewReader("{")))
	if rec.Code == http.StatusNotFound {
		t.Errorf("POST /arbiter/v1/messages = 404, want it routed to the messages handler")
	}
}

// Only a whole leading segment is the prefix: "/arbiterx/..." is someone
// else's path and is served (or not found) unchanged.
func TestBasePathStripsOnlyAWholeSegment(t *testing.T) {
	r := basePathRouter(t)
	for _, p := range []string{"/arbiterx/health", "/x/arbiter/health"} {
		if rec := get(r, p); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404: it does not start with the /arbiter segment", p, rec.Code)
		}
	}
}

// An escaped path keeps its RawPath consistent with the stripped Path, so a
// handler reading either sees the same request.
func TestStripBasePathKeepsRawPathConsistent(t *testing.T) {
	var gotPath, gotRaw string
	h := stripBasePath("/arbiter", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		gotPath, gotRaw = r.URL.Path, r.URL.RawPath
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/arbiter/admin/ui/a%2Fb", nil))
	if gotPath != "/admin/ui/a/b" || gotRaw != "/admin/ui/a%2Fb" {
		t.Errorf("stripped Path/RawPath = %q/%q, want /admin/ui/a/b and /admin/ui/a%%2Fb", gotPath, gotRaw)
	}
}

// Every first segment of the real route table must be refused as a base
// path: stripping it would rewrite Arbiter's own requests. Walking the routes
// rather than listing them means a new top-level route fails here until
// config.basePathReserved knows it.
func TestBasePathReservesEveryRouteRoot(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "arbiter.yaml")
	if err := os.WriteFile(path, []byte(validConfigA), 0o600); err != nil {
		t.Fatal(err)
	}
	_, h := newTestRouter(t, path, "")
	r, ok := h.(*mux.Router)
	if !ok {
		t.Fatalf("newTestRouter with no base path returned %T, want the bare *mux.Router", h)
	}
	roots := map[string]bool{}
	if err := r.Walk(func(route *mux.Route, _ *mux.Router, _ []*mux.Route) error {
		tpl, err := route.GetPathTemplate()
		if err != nil {
			return nil
		}
		if seg := strings.SplitN(strings.TrimPrefix(tpl, "/"), "/", 2)[0]; seg != "" {
			roots[seg] = true
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(roots) == 0 {
		t.Fatal("walked no routes")
	}
	for seg := range roots {
		cfgPath := filepath.Join(dir, seg+".yaml")
		body := validConfigA + "admin:\n  base_path: \"/" + seg + "\"\n"
		if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := config.Load(cfgPath); err == nil {
			t.Errorf("base_path /%s accepted, but /%s is one of Arbiter's own routes", seg, seg)
		}
	}
}
