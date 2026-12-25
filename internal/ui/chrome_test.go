package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/config"
)

// Config is the last entry in the bar and a plain link; reload is on the
// config page only, and no page has a footer.
func TestConfigIsLastInTopBar(t *testing.T) {
	h := newTestHandler()
	h.SetBasePath(testBasePath)
	h.SetConfig(&config.Config{})
	for _, c := range []struct {
		target   string
		onConfig bool
	}{
		{"/admin/ui/config", true},
		{"/admin/ui/models", false},
	} {
		page := serve(t, h, "GET", c.target, false).Body.String()
		header, body, ok := strings.Cut(page, "</header>")
		if !ok {
			t.Fatalf("%s has no header", c.target)
		}
		last := header[strings.LastIndex(header, "<a "):]
		if !strings.Contains(last, `href="/arbiter/admin/ui/config"`) {
			t.Errorf("%s: the last entry in the bar is not Config: %s", c.target, last)
		}
		if got := strings.Contains(last, `class="on"`); got != c.onConfig {
			t.Errorf("%s: Config marked current = %v, want %v", c.target, got, c.onConfig)
		}
		if strings.Contains(header, "/admin/reload") {
			t.Errorf("%s: the bar still carries reload", c.target)
		}
		if got := strings.Contains(body, `hx-post="/arbiter/admin/reload"`); got != c.onConfig {
			t.Errorf("%s: page has reload = %v, want %v", c.target, got, c.onConfig)
		}
		if strings.Contains(page, "<footer") {
			t.Errorf("%s still has a footer", c.target)
		}
	}
}

// The Config stat says when the live config was loaded, and turns into an
// error while the last change is rejected.
func TestConfigStat(t *testing.T) {
	h := newTestHandler()
	if got := h.configStat(time.Now()); got.Stat != "—" || got.Err {
		t.Errorf("before any load = %+v, want a dash", got)
	}

	h.SetConfig(&config.Config{})
	at := time.Date(2026, 12, 25, 14, 32, 5, 0, time.UTC)
	h.loaded.Store(&configLoad{Epoch: "1b7f47df", At: at})
	if got := h.configStat(at.Add(time.Hour)); got.Stat != "14:32" || got.Unit != "loaded" ||
		got.Title != "epoch 1b7f47df, loaded 2026-12-25 14:32:05 UTC" {
		t.Errorf("loaded today = %+v", got)
	}
	if got := h.configStat(at.Add(24 * time.Hour)); got.Stat != "2026-12-25" {
		t.Errorf("loaded yesterday = %q, want the date", got.Stat)
	}

	h.SetRejected(NewRejectedConfig("arbiter.yaml", nil, "bad key", 7))
	if got := h.configStat(at); !got.Err || got.Stat != "error" || got.Unit != "line 7" ||
		!strings.Contains(got.Title, "bad key") {
		t.Errorf("rejected = %+v", got)
	}
	page := serve(t, h, "GET", "/admin/ui/models", false).Body.String()
	if !strings.Contains(page, `<span class="stat errval" title="last change rejected: bad key">error`) {
		t.Error("the bar does not show the rejected config as an error")
	}

	h.SetRejected(nil)
	if got := h.configStat(at); got.Err {
		t.Errorf("after a good reload = %+v, want no error", got)
	}
}

// The theme toggle is an icon with no text, so it needs an accessible name.
func TestThemeToggleIsIconOnly(t *testing.T) {
	page := serve(t, newTestHandler(), "GET", "/admin/ui/models", false).Body.String()
	_, rest, ok := strings.Cut(page, `id="themeToggle"`)
	if !ok {
		t.Fatal("no theme toggle")
	}
	btn, _, _ := strings.Cut(rest, "</button>")
	if !strings.Contains(btn, `aria-label="`) {
		t.Error("the icon-only toggle has no accessible name")
	}
	if _, body, _ := strings.Cut(btn, ">"); strings.Contains(body, "<span") {
		t.Errorf("the toggle still carries a text label: %s", body)
	}
}
