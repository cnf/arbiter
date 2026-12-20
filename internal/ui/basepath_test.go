package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/store"
)

// testBasePath is the subpath the tests below serve the UI under (#129).
const testBasePath = "/arbiter"

// rootAbsAttr matches an attribute whose value is a root-absolute path. In a
// page served under a subpath every one of them must start with the prefix,
// or the browser resolves it outside the proxy's mount.
var rootAbsAttr = regexp.MustCompile(`\s([a-z][a-z0-9:-]*)="(/[^"]*)"`)

// unprefixed lists the root-absolute attribute values in html that do not
// carry testBasePath.
func unprefixed(html string) []string {
	var out []string
	for _, m := range rootAbsAttr.FindAllStringSubmatch(html, -1) {
		if v := m[2]; v != testBasePath && !strings.HasPrefix(v, testBasePath+"/") {
			out = append(out, m[1]+`="`+v+`"`)
		}
	}
	return out
}

// Every template writes a URL through {{base}}: a literal root-absolute value,
// or a Go-built app path not preceded by {{base}}, would escape the subpath.
// A source scan rather than a render, so it covers branches no fixture
// reaches (the pinned-origin jump link, the node drawer's close button).
func TestTemplatesPrefixEveryURL(t *testing.T) {
	literal := regexp.MustCompile(`\s[a-z][a-z0-9:-]*="/`)
	built := regexp.MustCompile(`\s(href|src|action|hx-(?:get|post|put|patch|delete)|data-[a-z-]*(?:src|href|url))="(\{\{[^}]*\}\})`)
	files := mustGlob(t, "templates/*.html")
	files = append(files, mustGlob(t, "templates/partials/*.html")...)
	files = append(files, mustGlob(t, "templates/pages/*.html")...)
	if len(files) == 0 {
		t.Fatal("no templates were checked")
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if literal.MatchString(line) {
				t.Errorf("%s:%d writes a root-absolute URL without {{base}}: %s", f, i+1, strings.TrimSpace(line))
			}
			for _, m := range built.FindAllStringSubmatch(line, -1) {
				if m[2] != "{{base}}" {
					t.Errorf("%s:%d %s takes %s without a leading {{base}}", f, i+1, m[1], m[2])
				}
			}
		}
	}
}

// The scripts build two URLs of their own (shell.js's poll, discovery.js's
// workspace body fetch); both must read the prefix from the document's
// data-base rather than hardcode the root. Every "/admin/" in a script must
// therefore open a string literal that is concatenated onto something — the
// base — rather than stand at the start of a fetch() argument or inside an
// HTML attribute the script writes.
func TestScriptsHaveNoRootAbsoluteURLs(t *testing.T) {
	appended := regexp.MustCompile(`\+\s*["']$`)
	files := mustGlob(t, "static/*.js")
	if len(files) == 0 {
		t.Fatal("no scripts were checked")
	}
	for _, f := range files {
		if filepath.Base(f) == "htmx.min.js" {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var code strings.Builder
		for _, line := range strings.Split(string(b), "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "//") {
				code.WriteString(line + "\n")
			}
		}
		src := code.String()
		for off := 0; ; {
			i := strings.Index(src[off:], "/admin/")
			if i < 0 {
				break
			}
			at := off + i
			if !appended.MatchString(src[:at]) {
				line := strings.Count(src[:at], "\n") + 1
				t.Errorf("%s: non-comment line %d builds a root-absolute URL without the base", f, line)
			}
			off = at + 1
		}
	}
}

// Rendered with a base path, no page or fragment carries a root-absolute URL
// outside it. (The sessions live tail ships the same lane-row fragment as the
// page; it returns only pinned lanes, so it is covered through the page.) Seeded, so the Go-built URLs (load more/older,
// the lane nodes' open links, the discovery drill-down and state POST, the
// Overview's live source and node links) are actually emitted.
func TestRenderedPagesCarryBasePath(t *testing.T) {
	now := time.Now().UTC()
	events := discoverySeed()
	for i := 0; i < 6; i++ {
		events = append(events, store.Event{
			TraceID: fmt.Sprintf("bp-%d", i), SessionKey: "sess-bp", Kind: "client",
			Provider: "p", Model: "m", StatusCode: 200,
			Ts: now.Add(time.Duration(i-10) * time.Second), LatencyMs: 10,
		})
	}
	events = append(events, flowEventFor(now.Add(-time.Minute), "coding", "claude", "sonnet-5", 100, 10, 900, 1.0, 200))
	h, _ := newSeededHandler(t, events...)
	h.SetBasePath(testBasePath)

	hash := contentHashOf(t, h, "Always follow the user&#39;s instructions exactly")
	if hash == "" {
		t.Fatal("could not find the seeded block's hash on the ledger")
	}

	for _, c := range []struct {
		target string
		hx     bool
		// want is one prefixed URL the render must contain, so a page that
		// rendered nothing (or an error) cannot pass vacuously.
		want string
	}{
		{"/admin/ui/sessions?live_only=0", false, `data-open-href="/arbiter/admin/ui/session?`},
		{"/admin/ui/session?key=sess-bp&limit=2&offset=2", false, `hx-get="/arbiter/admin/ui/session?`},
		{"/admin/ui/session?key=sess-bp&limit=2&offset=2", true, `hx-get="/arbiter/admin/ui/session?`},
		{"/admin/ui/content/repeated?min_sessions=0&limit=1", false, `hx-get="/arbiter/admin/ui/content/repeated?`},
		{"/admin/ui/content/block?hash=" + hash, false, `hx-get="/arbiter/admin/ui/requests/`},
		{"/admin/ui/overview?since=1h", false, `data-live-src="/arbiter/admin/ui/overview/live?`},
		{"/admin/ui/config", false, `href="/arbiter/admin/ui/static/app.css`},
		{"/admin/ui/models", false, `action="/arbiter/admin/ui/models"`},
		// A 400 is rendered by Handler.fail, outside the template sets.
		{"/admin/ui/content/block?hash=nothex", false, `href="/arbiter/admin/ui/static/app.css"`},
	} {
		body := serve(t, h, "GET", c.target, c.hx).Body.String()
		if !strings.Contains(body, c.want) {
			t.Errorf("GET %s (hx=%v) does not contain %s; body = %s", c.target, c.hx, c.want, firstLine(body))
		}
		if bad := unprefixed(body); len(bad) > 0 {
			t.Errorf("GET %s (hx=%v) emits URLs outside %s: %v", c.target, c.hx, testBasePath, bad)
		}
	}
}
