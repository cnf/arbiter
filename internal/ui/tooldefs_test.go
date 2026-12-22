package ui

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/pkg/types"
)

// The transcript's session overview ends in a "tools offered" card: one row
// per tool of the newest turn, sized and shared, the same the context card's
// "tool definitions" category summarises.
func TestTranscriptOverviewShowsToolDefsCard(t *testing.T) {
	now := time.Now().UTC()
	key := "sess-tooldefs"
	small := `{"name":"small_tool","description":"s"}`
	big := `{"name":"big_tool","description":"` + strings.Repeat("a", 400) + `"}`
	events := []store.Event{
		{TraceID: "tr-1", SessionKey: key, Kind: "client", Provider: "claude", Model: "m",
			StatusCode: 200, Ts: now, LatencyMs: 10,
			Usage: types.Usage{InputTokens: 500},
			Content: &store.CapturedContent{Request: []store.Block{
				{MsgIndex: -1, Position: 0, Role: "tool_def", Kind: "tool_def", Body: []byte(small)},
				{MsgIndex: -1, Position: 1, Role: "tool_def", Kind: "tool_def", Body: []byte(big)},
				{MsgIndex: 0, Position: 0, Role: "user", Kind: "text", Body: []byte("hi")},
			}}},
	}
	h, _ := newSeededHandler(t, events...)
	h.SetConfig(&config.Config{Providers: map[string]config.ProviderConfig{"claude": {Type: "anthropic"}}})
	body := serve(t, h, "GET", "/admin/ui/session?key="+key, false).Body.String()

	// Scope to the overview inspector: a turn's own inspector also has a
	// "tools offered (N, bytes)" toggle, so a page-wide count would match both.
	ovStart := strings.Index(body, `class="inspector overview-inspector"`)
	if ovStart < 0 {
		t.Fatal("no overview inspector")
	}
	overview := body[ovStart:]
	if end := strings.Index(overview, `</main>`); end > 0 {
		overview = overview[:end]
	}
	start := strings.Index(overview, `<div class="label">tools offered</div>`)
	if start < 0 {
		t.Fatal("no tools offered card in the overview")
	}
	card := overview[start:]
	if end := strings.Index(card, `<div class="f-section">`); end > 0 {
		card = card[:end]
	}

	for _, want := range []string{
		`turn #1 · 2 tools · `,
		`>big_tool<`,
		`>small_tool<`,
		`ctxuse-num`,
	} {
		if !strings.Contains(card, want) {
			t.Errorf("tools card missing %q\n%s", want, card)
		}
	}
	// Shares: big is the whole total minus small's bytes. Just require the
	// share and byte columns are rendered as numbers for both rows, and that
	// the big one has the larger share.
	bigShare, smallShare := shareFor(t, card, "big_tool"), shareFor(t, card, "small_tool")
	if bigShare <= smallShare {
		t.Errorf("big_tool share (%v) should exceed small_tool's (%v)", bigShare, smallShare)
	}
	if n := strings.Count(card, "~"); n == 0 {
		t.Error("expected token estimates in the card (context breakdown present)")
	}
}

// shareFor pulls the last percentage column value out of one tool row.
func shareFor(t *testing.T, card, name string) string {
	t.Helper()
	i := strings.Index(card, ">"+name+"<")
	if i < 0 {
		t.Fatalf("row %q not found", name)
	}
	row := card[i:]
	if end := strings.Index(row, "</div>"); end > 0 {
		row = row[:end]
	}
	m := regexp.MustCompile(`[0-9]+\.[0-9]%`).FindAllString(row, -1)
	if len(m) == 0 {
		t.Fatalf("row %q has no percentage: %s", name, row)
	}
	return m[len(m)-1]
}

// No two context-card categories may share a colour that reads the same: the
// user reported system and tool definitions (lavender next to pink) and
// assistant and tool calls (green next to cyan) as indistinguishable. This
// resolves each category's colour the way the page does — through its
// `.ctxuse-<class>` rule to the token, then the token's value in each theme —
// and fails when any two land within 28 CIELAB units. Mutating either the
// palette or the rule (back to the old shared --note/--purple/--kind-title)
// goes red.
func TestContextCardCategoriesAreDistinct(t *testing.T) {
	css, err := assets.ReadFile("static/app.css")
	if err != nil {
		t.Fatalf("read embedded CSS: %v", err)
	}
	sheet := string(css)

	themeVars := func(sel string) map[string]string {
		at := strings.Index(sheet, sel+" {")
		if at < 0 {
			at = strings.Index(sheet, sel+" {")
		}
		if at < 0 {
			t.Fatalf("no %q block in app.css", sel)
		}
		block := sheet[at : at+strings.Index(sheet[at:], "}")]
		vars := map[string]string{}
		for _, m := range regexp.MustCompile(`(--[a-z-]+)\s*:\s*(#[0-9a-fA-F]{6})`).FindAllStringSubmatch(block, -1) {
			vars[m[1]] = m[2]
		}
		return vars
	}

	// Each category's colour comes from the rule the bar segment and key dot
	// actually carry.
	classes := []string{"system", "tool-definitions", "user", "assistant", "tool-calls", "tool-results", "other"}
	tokenFor := func(class string) string {
		rule := "." + "ctxuse-" + class + " { background: var("
		at := strings.Index(sheet, rule)
		if at < 0 {
			t.Fatalf("no .ctxuse-%s background rule", class)
		}
		rest := sheet[at+len(rule):]
		tok := rest[:strings.Index(rest, ")")]
		return tok
	}

	for _, theme := range []struct {
		name, sel string
	}{
		{"dark", ":root"},
		{"light", `html[data-theme="light"]`},
	} {
		vars := themeVars(theme.sel)
		pal := map[string]string{}
		toks := map[string]string{}
		for _, class := range classes {
			tok := tokenFor(class)
			hex, ok := vars[tok]
			if !ok {
				t.Fatalf("%s: token %s (for .ctxuse-%s) has no hex value", theme.name, tok, class)
			}
			pal[class] = hex
			toks[class] = tok
		}
		for i := 0; i < len(classes); i++ {
			for j := i + 1; j < len(classes); j++ {
				a, b := classes[i], classes[j]
				if d := labDistance(pal[a], pal[b]); d < 28 {
					t.Errorf("%s: categories %q (%s) and %q (%s) are only %.1f CIELAB apart (%s vs %s) — too similar to tell apart",
						theme.name, a, toks[a], b, toks[b], d, pal[a], pal[b])
				}
			}
		}
	}
}

func labDistance(a, b string) float64 {
	la, aa, ba := toLab(a)
	lb, ab, bb := toLab(b)
	return math.Sqrt((la-lb)*(la-lb) + (aa-ab)*(aa-ab) + (ba-bb)*(ba-bb))
}

// toLab converts an sRGB hex colour to CIE L*a*b* — a rough perceptual
// separation check, not colour management.
func toLab(hex string) (float64, float64, float64) {
	r, _ := strconv.ParseUint(hex[1:3], 16, 32)
	g, _ := strconv.ParseUint(hex[3:5], 16, 32)
	b, _ := strconv.ParseUint(hex[5:7], 16, 32)
	lin := func(c float64) float64 {
		if c <= 0.04045 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	rf, gf, bf := lin(float64(r)/255), lin(float64(g)/255), lin(float64(b)/255)
	x := (0.4124*rf + 0.3576*gf + 0.1805*bf) / 0.95047
	y := 0.2126*rf + 0.7152*gf + 0.0722*bf
	z := (0.0193*rf + 0.1192*gf + 0.9505*bf) / 1.08883
	f := func(t float64) float64 {
		if t > 0.008856 {
			return math.Cbrt(t)
		}
		return 7.787*t + 16.0/116.0
	}
	fx, fy, fz := f(x), f(y), f(z)
	return 116*fy - 16, 500 * (fx - fy), 200 * (fy - fz)
}
