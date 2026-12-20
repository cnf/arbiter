package ui

import (
	"strings"
	"testing"
)

// #125: light mode resets to dark on every page load or refresh. The toggle
// must persist the choice, and the page must re-apply it in <head>, before
// the stylesheet, so a reload does not flash dark first.
func TestThemeChoicePersistsAcrossLoads(t *testing.T) {
	h := newTestHandler()
	page := serve(t, h, "GET", "/admin/ui/models", false).Body.String()

	head, _, ok := strings.Cut(page, "</head>")
	if !ok {
		t.Fatal("page has no </head>")
	}
	restore := strings.Index(head, `localStorage.getItem("arbiter.theme")`)
	if restore < 0 {
		t.Fatal("head does not restore the stored theme")
	}
	if css := strings.Index(head, "/admin/ui/static/app.css"); css < 0 || restore > css {
		t.Error("stored theme is applied after the stylesheet loads; a reload would flash dark")
	}
	if !strings.Contains(page, `localStorage.setItem("arbiter.theme", next)`) {
		t.Error("theme toggle does not persist the choice")
	}
}
