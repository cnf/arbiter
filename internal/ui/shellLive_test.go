package ui

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/cnf/arbiter/internal/config"
)

// The page carries the shell generation it was rendered at, so shell.js can
// poll from it (#113).
func shellGenOf(t *testing.T, page string) string {
	t.Helper()
	m := regexp.MustCompile(`id="shell-banner" data-shell-gen="(\d+)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("page has no #shell-banner with a generation")
	}
	return m[1]
}

// #113: a config rejected after the page loaded reaches the page without a
// reload, and an unchanged shell costs a bodiless 204.
func TestShellStateFollowsRejectedConfig(t *testing.T) {
	h := newTestHandler()
	h.SetConfig(&config.Config{})

	gen := shellGenOf(t, serve(t, h, "GET", "/admin/ui/config", false).Body.String())

	rec := serve(t, h, "GET", "/admin/ui/shell?gen="+gen, false)
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("unchanged shell = %d %q, want a bodiless 204", rec.Code, rec.Body.String())
	}

	h.SetRejected(NewRejectedConfig("arbiter.yaml", nil, "bad key", 7))
	rec = serve(t, h, "GET", "/admin/ui/shell?gen="+gen, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("after a rejected reload = %d, want 200", rec.Code)
	}
	var got shellStateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !strings.Contains(got.Banner, "the last config change was rejected (line 7)") {
		t.Errorf("banner missing from the shell poll: %q", got.Banner)
	}
	if got.Gen == 0 || got.Stats["models"] != "0" {
		t.Errorf("gen=%d stats=%v, want a new generation and the models stat", got.Gen, got.Stats)
	}

	// The banner the poll returns is the same markup a fresh page renders.
	page := serve(t, h, "GET", "/admin/ui/config", false).Body.String()
	if !strings.Contains(page, got.Banner) {
		t.Errorf("polled banner and page banner differ:\npoll %q", got.Banner)
	}

	// A successful reload clears it on the next poll.
	h.SetRejected(nil)
	rec = serve(t, h, "GET", "/admin/ui/shell?gen="+strconv.FormatUint(got.Gen, 10), false)
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode after clear: %v (%d)", err, rec.Code)
	}
	if got.Banner != "" {
		t.Errorf("banner should be gone after a successful reload: %q", got.Banner)
	}
}

// The Models stat is refreshable by key, like the Sessions one.
func TestNavStatsCarryKeys(t *testing.T) {
	h := newTestHandler()
	page := serve(t, h, "GET", "/admin/ui/models", false).Body.String()
	for _, key := range []string{"sessions", "models"} {
		if !strings.Contains(page, `data-nav-stat="`+key+`"`) {
			t.Errorf("nav stat %q has no data-nav-stat key", key)
		}
	}
	if !strings.Contains(page, "/admin/ui/static/shell.js?v=") {
		t.Error("layout does not load shell.js")
	}
}
