package ui

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/pkg/types"
)

func statsEvent(ts time.Time, model, billing string, status int, cost float64) store.Event {
	return store.Event{TraceID: "s", Ts: ts.UTC(), Format: "openai", Provider: "p", Model: model, RoutingRationale: "r",
		StatusCode: status, LatencyMs: 10, Billing: billing, TTFTMs: 1500,
		Usage: types.Usage{InputTokens: 100, CacheRead: 300, CostUSD: cost}}
}

func TestStatsPageShowsTheSelectedDay(t *testing.T) {
	y, m, d := time.Now().Date()
	at := func(ago int) time.Time { return time.Date(y, m, d-ago, 0, 0, 0, 1, time.Local) }
	h, _ := newSeededHandler(t,
		statsEvent(at(0), "today-model", "metered", 200, 1.25),
		statsEvent(at(2), "old-model", "subscription", 200, 3),
		statsEvent(at(2), "old-model", "metered", 500, 0))

	body := serve(t, h, "GET", "/admin/ui/stats", false).Body.String()
	for _, want := range []string{`href="/admin/ui/stats" class="on"`, "<b>$1.25</b>", "&#43;¤3.00 virtual", `class="st-virtual"`, `title="today-model"`, "today, so far", "today-model", "75.0%", "1.5s", "usually ¤3.00"} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if strings.Contains(body[strings.Index(body, "st-dayhead"):], "old-model") {
		t.Error("today's list has another day's model")
	}
	// Recording started two days ago, so three days show.
	if n := strings.Count(body, `class="st-col`); n != 3 {
		t.Errorf("%d columns, want 3", n)
	}
	if strings.Contains(body, "ZgotmplZ") {
		t.Error("html/template rejected a value")
	}

	day := at(2).Format("2006-01-02")
	body = serve(t, h, "GET", "/admin/ui/stats?metric=requests&days=7&day="+day, true).Body.String()
	for _, want := range []string{"old-model", "50.0%", `name="day" value="` + day + `"`, `max="` + at(0).Format("2006-01-02") + `"`, "st-by-requests", `class="st-model"`, "day=" + at(1).Format("2006-01-02") + "&amp;days=7&amp;metric=requests"} {
		if !strings.Contains(body, want) {
			t.Errorf("selected day missing %q", want)
		}
	}
	if strings.Contains(body, "<html") || strings.Contains(body[strings.Index(body, "st-dayhead"):], "today-model") {
		t.Error("the fragment has page chrome or another day's model")
	}
	if n := strings.Count(body, `class="st-col on`); n < 23 || n > 25 {
		t.Errorf("%d selected columns, want the day's hours", n)
	}
	if body := serve(t, h, "GET", "/admin/ui/stats?day="+at(1).Format("2006-01-02"), false).Body.String(); !strings.Contains(body, "No traffic on this day") {
		t.Error("an idle day does not say so")
	}
	// A day the range does not reach selects today.
	if body := serve(t, h, "GET", "/admin/ui/stats?day=2020-01-01", false).Body.String(); !strings.Contains(body, "today, so far") {
		t.Error("a day outside the range did not select today")
	}
}

func TestStatsPageStates(t *testing.T) {
	h, _ := newSeededHandler(t)
	if body := serve(t, h, "GET", "/admin/ui/stats", false).Body.String(); !strings.Contains(body, "Nothing recorded yet") {
		t.Error("an empty store does not say so")
	}
	for _, bad := range []string{"days=0", "days=8", "days=x", "metric=x", "day=x", "day=2026-02-30"} {
		if rec := serve(t, h, "GET", "/admin/ui/stats?"+bad, false); rec.Code != 400 {
			t.Errorf("%s: status %d, want 400", bad, rec.Code)
		}
	}
	if body := serve(t, newTestHandler(), "GET", "/admin/ui/stats", false).Body.String(); !strings.Contains(body, "storage.path") {
		t.Error("a disabled store is not explained")
	}
}

// The model list must cover the same local day as the chart, although rows are
// stored in UTC, and its costs must add up to the day's.
func TestStatsDayModelsMatchTheDay(t *testing.T) {
	loc := time.FixedZone("UTC+2", 2*3600)
	at := func(d, h int) time.Time { return time.Date(2026, 9, d, h, 30, 0, 0, loc) }
	classifier := statsEvent(at(20, 12), "judge", "metered", 200, 0.5)
	classifier.Kind = "classifier"
	h, _ := newSeededHandler(t,
		statsEvent(at(19, 23), "before", "metered", 200, 1),
		statsEvent(at(20, 0), "early", "metered", 200, 2), // the 19th in UTC
		statsEvent(at(20, 23), "late", "metered", 200, 4),
		classifier,
		statsEvent(at(21, 1), "after", "metered", 200, 8)) // the 20th in UTC
	view := statsView{Range: 7}
	if err := h.loadStats(context.Background(), &view, statsMetrics[0], "2026-09-20", at(21, 12)); err != nil {
		t.Fatal(err)
	}
	var names []string
	cost := 0.0
	for _, m := range view.Day.Models {
		names = append(names, m.Name)
		cost += m.CostUSD
	}
	if got := strings.Join(names, " "); got != "late early classifiers" {
		t.Errorf("models = %q", got)
	}
	if cost != 6.5 || view.Day.Facts[0].Value != "$6.50" {
		t.Errorf("models cost %v, the day says %s", cost, view.Day.Facts[0].Value)
	}
}

func TestStatsUsualLeavesOutTodayIdleAndSelected(t *testing.T) {
	day := func(n int64) store.DayStats { return store.DayStats{Measures: store.Measures{Requests: n}} }
	stats := []store.DayStats{day(10), day(20), day(0), day(900), day(30), day(1)}
	requests := func(d store.DayStats) float64 { return float64(d.Requests) }
	if got, ok := statsUsual(stats, 3, requests); !ok || got != 20 {
		t.Errorf("usual = %v %v, want 20", got, ok)
	}
	if _, ok := statsUsual(stats[:1], 0, requests); ok {
		t.Error("a usual day with nothing to compare to")
	}
}

func TestStatsModelsFoldTheTail(t *testing.T) {
	var rows []statsModel
	for i := 1; i <= 12; i++ {
		rows = append(rows, statsModel{Name: "m", ModelTotals: store.ModelTotals{Requests: int64(i)}})
	}
	got := rankStatsModels(rows, statsMetrics[1])
	if len(got) != statsModelRows+1 {
		t.Fatalf("%d rows", len(got))
	}
	if last := got[len(got)-1]; got[0].Requests != 12 || last.Name != "4 others" || last.Requests != 10 {
		t.Errorf("first %+v, last %+v", got[0], last)
	}
}

// A model has its family's colour, in its own shade, and everything gets one.
func TestStatsColours(t *testing.T) {
	tokens := func(n int64) store.ModelTotals { return store.ModelTotals{Tokens: n} }
	c := statsColours([]map[string]store.ModelTotals{
		{"claude-opus": tokens(50), "claude/claude-opus": tokens(1), "claude-haiku": tokens(60)},
		{"claude-opus": tokens(50), "~deepseek/deepseek-pro": tokens(5), "openrouter/auto": tokens(1)},
	})
	claude := familyOf("", "claude").Color
	if c["claude-opus"] != claude || c["claude/claude-opus"] != claude {
		t.Errorf("the largest claude model is not the family's colour: %v", c)
	}
	if c["claude-haiku"] == claude || c["claude-haiku"] == "" {
		t.Errorf("claude-haiku = %q, want a shade of its own", c["claude-haiku"])
	}
	if c["~deepseek/deepseek-pro"] != familyOf("", "deepseek").Color || c["openrouter/auto"] != statsRouters.Color {
		t.Errorf("colours = %v", c)
	}
	if got := statsShade("#204080", -0.5) + statsShade("#204080", 0.5); got != "#102040#90a0c0" {
		t.Errorf("shades = %s", got)
	}
}

// Families stay together and in the same order on every bar.
func TestStatsStack(t *testing.T) {
	n := func(n int64) store.ModelTotals { return store.ModelTotals{Requests: n} }
	names, legend := statsStack(statsMetrics[1], []map[string]store.ModelTotals{
		{"gpt-a": n(5), "claude-a": n(4), "claude-b": n(3), "idle": n(0)}}, map[string]string{"claude-a": "#1", "claude-b": "#2"})
	if got := strings.Join(names, " "); got != "claude-a claude-b gpt-a" {
		t.Errorf("order = %q", got)
	}
	if len(legend) != 2 || legend[0].Label != "claude" || legend[0].Title != "claude-a\nclaude-b" || len(legend[0].Colors) != 2 {
		t.Errorf("legend = %+v", legend)
	}
}

// Paid cost is coloured per model; virtual cost is one block on top of the bar,
// and the day's list says whose it was.
func TestStatsVirtualCostIsOneBlock(t *testing.T) {
	cost := statsMetrics[0]
	day := map[string]store.ModelTotals{
		"mixed": {CostUSD: 5, RealCostUSD: 1}, "paid": {CostUSD: 2, RealCostUSD: 2}, "sub": {CostUSD: 3}}
	view := statsView{Range: 7}
	byModel := []map[string]store.ModelTotals{day}
	colours := statsColours(byModel)
	view.chart(cost, statsTestSlots(1), byModel, colours, 0, time.Now())
	// Paid 3 and virtual 7: the scale is 6, and virtual stops at half of it.
	want := []statsBar{{statsModelClass, "33.3%", colours["paid"]}, {statsModelClass, "16.7%", colours["mixed"]}, {statsCutClass, "50.0%", ""}}
	if got := view.Columns[0].Bars; !slices.Equal(got, want) {
		t.Errorf("bars = %v, want %v", got, want)
	}
	for name, want := range map[string][]statsBar{
		"mixed": {{statsModelClass, "10.0%", colours["mixed"]}, {statsVirtualClass, "40.0%", colours["mixed"]}},
		"sub":   {{statsVirtualClass, "30.0%", colours["sub"]}},
	} {
		m := statsModel{Name: name, ModelTotals: day[name]}
		if m.colour(cost, colours, 10, 10, false); !slices.Equal(m.Bars, want) {
			t.Errorf("%s: %v, want %v", name, m.Bars, want)
		}
	}
}

func statsTestSlots(days int) []statsSlot {
	now := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	return statsSlots(statsDays(now, days, time.Time{}), false)
}

// Hours tile the days exactly, also when the clocks change.
func TestStatsSlotsHourly(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Brussels")
	if err != nil {
		t.Skip("no time zone database")
	}
	days := statsDays(time.Date(2026, 10, 26, 9, 0, 0, 0, loc), 2, time.Time{})
	slots := statsSlots(days, true)
	if len(slots) != 25+24 || !slots[25].First || slots[25].Day != 1 {
		t.Fatalf("%d slots", len(slots))
	}
	for i := 1; i < len(slots); i++ {
		if !slots[i].Since.Equal(slots[i-1].Until) {
			t.Errorf("gap before %v", slots[i].Since)
		}
	}
	if last := slots[len(slots)-1].Until; !last.Equal(days[1].Until) {
		t.Errorf("ends at %v", last)
	}
}

func TestStatsCacheView(t *testing.T) {
	now := time.Now()
	hit, miss := statsEvent(now, "cached", "metered", 200, 1), statsEvent(now, "uncached", "metered", 200, 1)
	miss.Usage = types.Usage{InputTokens: 1200}
	h, _ := newSeededHandler(t, hit, miss)
	body := serve(t, h, "GET", "/admin/ui/stats?metric=cache", false).Body.String()
	// 300 of 1600 prompt tokens, not the average of 75% and 0%.
	for _, want := range []string{"<b>18.8%</b>", `class="st-cache" style="height: 18.8%"`, `width: 75.0%"`, "100.0%"} {
		if !strings.Contains(body, want) {
			t.Errorf("cache view missing %q", want)
		}
	}
	if list := body[strings.Index(body, "<tbody>"):]; strings.Index(list, "uncached") > strings.Index(list, ">cached") {
		t.Error("models are not ranked by prompt tokens")
	}
}

// The trend compares equal stretches of time, and stays away when the earlier
// one was not recorded in full.
func TestStatsTrend(t *testing.T) {
	now := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	events := []store.Event{
		statsEvent(now.AddDate(0, 0, -14), "m", "metered", 200, 50), // the day before the earlier period
		statsEvent(now.AddDate(0, 0, -8), "m", "metered", 200, 2),
		statsEvent(now.AddDate(0, 0, -7).Add(time.Hour), "m", "metered", 200, 50), // later that day than now
		statsEvent(now.AddDate(0, 0, -1), "m", "metered", 200, 3),
		statsEvent(now.AddDate(0, 0, -1), "m", "subscription", 200, 9),
	}
	trend := func(events []store.Event) string {
		h, _ := newSeededHandler(t, events...)
		view := statsView{Range: 7}
		if err := h.loadStats(context.Background(), &view, statsMetrics[0], "", now); err != nil {
			t.Fatal(err)
		}
		return view.Cards[0].Trend
	}
	if got := trend(events); !strings.Contains(got, "50") || !strings.HasSuffix(got, "%") {
		t.Errorf("trend = %q, want +50%%", got)
	}
	view := statsView{Range: 7}
	uncached := statsEvent(now.AddDate(0, 0, -1), "m", "metered", 200, 0)
	uncached.Usage = types.Usage{InputTokens: 400}
	h, _ := newSeededHandler(t, append(events, uncached)...)
	if err := h.loadStats(context.Background(), &view, statsMetrics[3], "", now); err != nil || view.Cards[3].Trend != "-25.0 points" || view.Cards[3].Verdict != -1 {
		t.Errorf("cache trend = %q (%v), want 75%% to 50%% in points", view.Cards[3].Trend, err)
	}
	if got := trend(events[1:]); got != "" {
		t.Errorf("trend = %q without a full earlier period", got)
	}
}

func TestStatsScaleKeepsVirtualToHalf(t *testing.T) {
	bar := func(paid, virtual float64) store.ModelTotals {
		return store.ModelTotals{CostUSD: paid + virtual, RealCostUSD: paid}
	}
	for name, c := range map[string]struct {
		bars []store.ModelTotals
		want float64
	}{
		"nothing to cut":      {[]store.ModelTotals{bar(10, 0), bar(4, 3)}, 10},
		"virtual towers":      {[]store.ModelTotals{bar(5, 80), bar(1, 0)}, 10},
		"paid day sets scale": {[]store.ModelTotals{bar(60, 0), bar(1, 80)}, 60},
		"nothing paid":        {[]store.ModelTotals{bar(0, 80), bar(0, 20)}, 80},
	} {
		if got := statsScale(statsMetrics[0], c.bars); got != c.want {
			t.Errorf("%s: top = %v, want %v", name, got, c.want)
		}
	}
}

func TestStatsSpark(t *testing.T) {
	day := func(n int64) store.DayStats {
		return store.DayStats{Measures: store.Measures{Requests: n, Tokens: n, InputTokens: n}}
	}
	// Today, the last, is left out.
	if got := statsSpark(statsMetrics[1], []store.DayStats{day(10), day(5), day(0), day(99)}); got != "0.0,0.0 50.0,12.0 100.0,24.0" {
		t.Errorf("points = %q", got)
	}
	if got := statsSpark(statsMetrics[1], []store.DayStats{day(10), day(5)}); got != "" {
		t.Errorf("a line through one day: %q", got)
	}
}

// Virtual cost never outgrows the paid part under it, bar by bar, and leaves a
// stub where nothing was paid.
func TestStatsVirtualIsAtMostHalfOfABar(t *testing.T) {
	byModel := []map[string]store.ModelTotals{
		{"m": {CostUSD: 50, RealCostUSD: 50}}, // sets the scale
		{"m": {CostUSD: 90, RealCostUSD: 10}},
		{"m": {CostUSD: 15, RealCostUSD: 10}},
		{"m": {CostUSD: 80}},
	}
	view := statsView{Range: 30}
	colours := statsColours(byModel)
	view.chart(statsMetrics[0], statsTestSlots(4), byModel, colours, 0, time.Now())
	for i, want := range [][]statsBar{
		{{statsModelClass, "100%", colours["m"]}},
		{{statsModelClass, "20.0%", colours["m"]}, {statsCutClass, "20.0%", ""}},
		{{statsModelClass, "20.0%", colours["m"]}, {statsVirtualClass, "10.0%", ""}},
		{{statsCutClass, "8.0%", ""}},
	} {
		if got := view.Columns[i].Bars; !slices.Equal(got, want) {
			t.Errorf("bar %d = %v, want %v", i, got, want)
		}
	}
}

// A few expensive days are cut so the others stay readable; an expensive habit
// is not.
func TestStatsCostChartCutsExpensiveDays(t *testing.T) {
	chart := func(paid ...float64) statsView {
		var byModel []map[string]store.ModelTotals
		for _, p := range paid {
			byModel = append(byModel, map[string]store.ModelTotals{"m": {CostUSD: p, RealCostUSD: p}})
		}
		view := statsView{Range: 30}
		view.chart(statsMetrics[0], statsTestSlots(len(paid)), byModel, statsColours(byModel), 0, time.Now())
		return view
	}
	few := chart(66, 2, 2, 3, 2, 1)
	if few.Max != "$6.00" || !few.Columns[0].Tall || few.Columns[0].Bars[0].Size != "100%" || few.Columns[3].Tall || few.Columns[3].Bars[0].Size != "50.0%" {
		t.Errorf("top %s, bars %+v", few.Max, few.Columns)
	}
	if !strings.Contains(few.Columns[0].Label, "$66.00") {
		t.Errorf("the hover text hides the amount: %q", few.Columns[0].Label)
	}
	if many := chart(66, 60, 50, 2, 2, 1); many.Max != "$66.00" {
		t.Errorf("half the days are expensive, but the top is %s", many.Max)
	}
}

// One big subscription model must not flatten the paid ones in the day's list.
func TestStatsDayListCutsVirtualCost(t *testing.T) {
	cost := statsMetrics[0]
	bars := func(rows ...statsModel) [][]statsBar {
		scale, cut := statsListScale(cost, rows)
		var out [][]statsBar
		for _, m := range rows {
			m.colour(cost, nil, 100, scale, cut)
			out = append(out, m.Bars)
		}
		return out
	}
	row := func(paid, virtual float64) statsModel {
		return statsModel{ModelTotals: store.ModelTotals{CostUSD: paid + virtual, RealCostUSD: paid}}
	}
	got := bars(row(0, 90), row(4, 0), row(1, 5))
	want := [][]statsBar{{{statsCutClass, "8.0%", neutralColor}}, {{statsModelClass, "100%", neutralColor}}, {{statsModelClass, "25.0%", neutralColor}, {statsCutClass, "25.0%", neutralColor}}}
	if !slices.EqualFunc(got, want, slices.Equal[[]statsBar]) {
		t.Errorf("bars = %v, want %v", got, want)
	}
	// With nothing paid, the virtual costs are compared with each other.
	got = bars(row(0, 80), row(0, 20))
	want = [][]statsBar{{{statsVirtualClass, "100%", neutralColor}}, {{statsVirtualClass, "25.0%", neutralColor}}}
	if !slices.EqualFunc(got, want, slices.Equal[[]statsBar]) {
		t.Errorf("nothing paid: bars = %v, want %v", got, want)
	}
}

// Picking a day outside the range takes the shortest range that has it; a plain
// link keeps its range.
func TestStatsPickedDayWidensTheRange(t *testing.T) {
	now := time.Now()
	y, m, d := now.Date()
	day := func(ago int) string { return time.Date(y, m, d-ago, 0, 0, 0, 0, time.Local).Format("2006-01-02") }
	h, _ := newSeededHandler(t, statsEvent(now.AddDate(0, 0, -100), "m", "metered", 200, 1))
	for _, c := range []struct {
		query, days, day string
	}{
		{"days=7&widen=1&day=" + day(6), "7", day(6)},
		{"days=7&widen=1&day=" + day(7), "30", day(7)},
		{"days=7&widen=1&day=" + day(89), "90", day(89)},
		{"days=90&widen=1&day=" + day(1), "90", day(1)},
		{"days=7&day=" + day(20), "7", day(0)},
	} {
		body := serve(t, h, "GET", "/admin/ui/stats?"+c.query, true).Body.String()
		for _, want := range []string{`name="days" value="` + c.days + `"`, `name="day" value="` + c.day + `" min="` + day(89) + `"`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: missing %s", c.query, want)
			}
		}
	}
}
