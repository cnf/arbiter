// The Stats page: one bar chart of usage per calendar day (per hour for the
// shortest range), and under it the
// selected day in detail, next to what is usual for the range. Overview answers
// where traffic goes in a window; this answers how it changes, and what made a
// day stand out.
package ui

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cnf/arbiter/internal/store"
)

// statsDayChoices are the ranges offered, statsDefaultDays the one opened on.
var statsDayChoices = []int{7, 30, 90}

const (
	statsDefaultDays = 30
	statsDateLayout  = "2006-01-02"
	statsAxisLabels  = 4
	// statsModelRows caps the day's model list; the rest is one summed row.
	statsModelRows = 8
	// statsHourlyDays is the longest range drawn with a bar per hour.
	statsHourlyDays = 7
)

const (
	statsModelClass   = "st-model" // drawn in the bar's own colour
	statsVirtualClass = "st-virtual"
	statsCutClass     = "st-virtual st-cut" // virtual cost, drawn shorter than it is
)

// statsMetric is one thing the chart can show. The day's model list is ranked
// by the same metric, so it explains the bar that was clicked.
type statsMetric struct {
	key, label string
	value      func(store.ModelTotals) float64 // all of it, the height of a bar
	// own is the part coloured per model. What is left is virtual cost, which
	// the chart shows as one block and the day's list splits by model.
	own    func(store.ModelTotals) float64
	format func(store.ModelTotals) string
	top    func(float64) string // formats the value at the top of the chart
	// rate marks a ratio: it does not add up over models, so a bar is one
	// colour. max fixes the top of its chart, 0 scales to the highest bar.
	rate  bool
	max   float64
	class string // colour of a rate's bars
	hint  string // what a rate measures
	// direction names the metric for store.DirectionOf: is more of it better?
	direction string
}

func (m statsMetric) ofDay(d store.DayStats) float64 { return m.value(statsDayTotals(d)) }

func statsDayTotals(d store.DayStats) store.ModelTotals {
	return store.ModelTotals{Requests: d.Requests, Tokens: d.Tokens, InputTokens: d.InputTokens,
		CacheReadTokens: d.CacheReadTokens, CostUSD: d.SpendUSD, RealCostUSD: d.RealSpendUSD}
}

func statsRequests(t store.ModelTotals) float64 { return float64(t.Requests) }
func statsTokens(t store.ModelTotals) float64   { return float64(t.Tokens) }
func fmtStatsCount(v float64) string            { return fmtTokens(int64(v)) }
func fmtStatsVirtual(v float64) string          { return fmtMoney2(virtualSign, v) }

func fmtStatsCache(t store.ModelTotals) string {
	if !t.Cacheable() {
		return "—"
	}
	return fmtPct(t.CacheHitRate())
}

// statsPerMTok is the list price per 1M tokens, as on Overview: what was paid
// would mostly say how much ran on a subscription.
func statsPerMTok(t store.ModelTotals) float64 {
	return store.Measures{CostUSD: t.CostUSD, Tokens: t.Tokens}.CostPer1MTokens()
}

func fmtStatsPerMTok(t store.ModelTotals) string {
	if t.Tokens == 0 {
		return "—"
	}
	return fmtUSD(statsPerMTok(t))
}

// statsMetrics are the choices, the first being the one opened on.
var statsMetrics = []statsMetric{
	{key: "cost", label: "Cost",
		value:  func(t store.ModelTotals) float64 { return t.CostUSD },
		own:    func(t store.ModelTotals) float64 { return t.RealCostUSD },
		format: func(t store.ModelTotals) string { return fmtCost2(t.CostUSD, t.RealCostUSD) },
		top:    fmtUSD2, direction: "real_cost_usd"},
	{key: "requests", label: "Requests", value: statsRequests, own: statsRequests,
		format: func(t store.ModelTotals) string { return fmtTokens(t.Requests) }, top: fmtStatsCount, direction: "requests"},
	{key: "tokens", label: "Tokens", value: statsTokens, own: statsTokens,
		format: func(t store.ModelTotals) string { return fmtTokens(t.Tokens) }, top: fmtStatsCount, direction: "tokens"},
	{key: "cache", label: "Cache hit", value: store.ModelTotals.CacheHitRate, own: store.ModelTotals.CacheHitRate,
		format: fmtStatsCache, top: fmtPct, rate: true, max: 1, class: "st-cache",
		hint: "share of prompt tokens served from cache", direction: "cache_hit_rate"},
	{key: "price", label: "Cost per 1M", value: statsPerMTok, own: statsPerMTok,
		format: fmtStatsPerMTok, top: fmtUSD, rate: true, class: "st-rate",
		hint: "list price per 1M tokens, cached ones included", direction: "cost_per_1m"},
}

type statsView struct {
	viewBase
	Range    int
	Ranges   []statsLink
	Cards    []statsCard
	Metric   string // the shown metric's label
	Key      string // its key, naming the column to highlight
	widen    bool   // take a longer range if the asked-for day needs it
	Rate     bool   // the metric is a share, see statsMetric
	Hourly   bool   // a bar is an hour, not a day
	Before   string // the period the cards compare with, "" when it was not recorded
	Zone     string // the time zone the days are cut in
	Max      string // what the top of the chart stands for
	Usual    string // height of the usual-day line, "" for none
	Families []statsFamily
	Legend   []statsLegend
	Columns  []statsColumn
	Ticks    []statsTick
	Day      statsDay
	Err      string
}

// statsLink is a choice that reloads the page's body with one thing changed.
type statsLink struct {
	Label, URL string
	On         bool
}

// statsCard is one metric over the whole range. It selects what the chart shows.
type statsCard struct {
	statsLink
	Value, Note string
	Trend, Was  string // change from the period before, and its value
	Verdict     int    // the change is better (1), worse (-1) or neither
	Spark       string // points of the trend line, "" when there is none
}

// statsSlot is the time one bar covers.
type statsSlot struct {
	store.Window
	Day   int  // index of the day it belongs to
	First bool // first of its day
}

// statsColumn is one bar of the chart. An hour links to its day.
type statsColumn struct {
	statsLink      // Label is the hover text
	DayStart  bool // draw a line before it: an hourly chart's day boundary
	Tall      bool // taller than the chart, so cut off
	Bars      []statsBar
}

// statsBar is one coloured part of a bar; Size is a percentage. Color is set for
// a part that belongs to one model.
type statsBar struct{ Class, Size, Color string }

// statsLegend is one colour. Title is the full model name.
type statsLegend struct{ Class, Label, Title string }

// statsTick is a date under the chart, placed at the centre of its day.
type statsTick struct{ Left, Label string }

// statsDay is the selected day.
type statsDay struct {
	Date, Weekday string
	Partial       bool   // today, still running
	Prev, Next    string // URLs, "" at the ends of the range
	Min, Max      string // the dates the picker offers
	Idle          bool
	Facts         []statsFact
	Models        []statsModel
}

// statsFact is one figure of the day, with its median over the range's other
// days.
type statsFact struct{ Label, Hint, Value, Usual string }

// statsModel is one row of the day's model list.
type statsModel struct {
	Name, Provider string
	Classifier     bool // cost only: the day's counts are client calls
	Errors         int64
	store.ModelTotals
	Share string     // its share of the day's metric
	Color string     // the model's colour in the chart
	Bars  []statsBar // the share, drawn; Size is a width
	Ratio string     // the last column: cost per 1M when that is shown, else cache hit
}

// StatsHandler handles GET /admin/ui/stats.
func (h *Handler) StatsHandler(w http.ResponseWriter, r *http.Request) {
	view := statsView{viewBase: h.base(r.Context(), "Stats"), Range: statsDefaultDays}
	view.Title = "stats"
	q := r.URL.Query()
	if raw := q.Get("days"); raw != "" {
		n, ok := parseStatsDays(raw)
		if !ok {
			h.fail(w, r, http.StatusBadRequest, "days must be 7, 30 or 90")
			return
		}
		view.Range = n
	}
	metric := statsMetrics[0]
	if raw := q.Get("metric"); raw != "" {
		i := slices.IndexFunc(statsMetrics, func(m statsMetric) bool { return m.key == raw })
		if i < 0 {
			h.fail(w, r, http.StatusBadRequest, "metric must be cost, requests, tokens, cache or price")
			return
		}
		metric = statsMetrics[i]
	}
	day := q.Get("day")
	if day != "" {
		if _, err := time.Parse(statsDateLayout, day); err != nil {
			h.fail(w, r, http.StatusBadRequest, "day must be a date, yyyy-mm-dd")
			return
		}
	}
	view.widen = q.Get("widen") == "1"
	if h.reader != nil {
		if err := h.loadStats(r.Context(), &view, metric, day, time.Now()); err != nil {
			h.logger.LogError(r.Context(), "warn", err, map[string]interface{}{"phase": "admin_ui_stats"})
			view.Err = "reading recorded usage failed: " + err.Error()
		}
	}
	h.render(w, r, "stats", "stats-body", view)
}

func parseStatsDays(raw string) (int, bool) {
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, false
	}
	for _, c := range statsDayChoices {
		if n == c {
			return n, true
		}
	}
	return 0, false
}

func statsURL(days int, metric, day string) string {
	v := url.Values{"days": {strconv.Itoa(days)}, "metric": {metric}, "day": {day}}
	return "/admin/ui/stats?" + v.Encode()
}

// statsRangeFor is the shortest range, no shorter than days, that reaches back to
// the given date.
func statsRangeFor(day string, days int, now time.Time) int {
	y, m, d := now.Date()
	for _, n := range statsDayChoices {
		if n >= days && time.Date(y, m, d-n+1, 0, 0, 0, 0, now.Location()).Format(statsDateLayout) <= day {
			return n
		}
	}
	return days
}

// loadStats fills the view. A day outside the range (the range was just made
// shorter) selects the newest one.
func (h *Handler) loadStats(ctx context.Context, view *statsView, metric statsMetric, day string, now time.Time) error {
	first, ok, err := h.reader.FirstRecorded(ctx)
	if err != nil || !ok {
		return err
	}
	if view.widen && day != "" {
		view.Range = statsRangeFor(day, view.Range, now)
	}
	windows := statsDays(now, view.Range, first)
	stats, err := h.reader.Daily(ctx, windows)
	if err != nil {
		return err
	}
	view.Hourly = view.Range <= statsHourlyDays
	slots := statsSlots(windows, view.Hourly)
	bounds := make([]store.Window, len(slots))
	for i, s := range slots {
		bounds[i] = s.Window
	}
	byModel, err := h.reader.DailyModels(ctx, bounds)
	if err != nil {
		return err
	}
	dates := make([]string, len(windows))
	for i, w := range windows {
		dates[i] = w.Since.Format(statsDateLayout)
	}
	sel := slices.Index(dates, day)
	if sel < 0 {
		sel = len(dates) - 1
	}

	view.Zone = now.Format("MST")
	view.Metric, view.Key, view.Rate = metric.label, metric.key, metric.rate
	for _, n := range statsDayChoices {
		view.Ranges = append(view.Ranges, statsLink{strconv.Itoa(n) + " days", statsURL(n, metric.key, dates[sel]), n == view.Range})
	}
	past, ok, err := h.statsBefore(ctx, view, now, first)
	if err != nil {
		return err
	}
	total := statsSum(byModel...)
	for _, m := range statsMetrics {
		c := statsCard{statsLink: statsLink{m.label, statsURL(view.Range, m.key, dates[sel]), m.key == metric.key},
			Value: m.format(total), Spark: statsSpark(m, stats)}
		if m.key == "cost" {
			c.Value = fmtUSD2(total.RealCostUSD)
			if v := total.CostUSD - total.RealCostUSD; v > 0 {
				c.Note = "+" + fmtStatsVirtual(v) + " virtual"
			}
		}
		if ok {
			c.compare(m, past, total)
		}
		view.Cards = append(view.Cards, c)
	}
	colours := statsColours(byModel)
	top := view.chart(metric, slots, byModel, colours, sel, now)
	// The line is the same whichever day is selected, so none is left out. For
	// cost it is what was paid: the virtual part of a bar may be cut.
	own := func(d store.DayStats) float64 { return metric.own(statsDayTotals(d)) }
	if u, ok := statsUsual(stats, -1, own); ok && u > 0 && !view.Hourly {
		view.Usual = pctWidth(u / top)
	}

	view.Day = statsDay{Date: dates[sel], Weekday: windows[sel].Since.Format("Monday"), Partial: sel == len(dates)-1,
		Idle: statsIdle(stats[sel]), Facts: statsFacts(stats, sel),
		Min: statsDays(now, slices.Max(statsDayChoices), first)[0].Since.Format(statsDateLayout), Max: now.Format(statsDateLayout)}
	if sel > 0 {
		view.Day.Prev = statsURL(view.Range, metric.key, dates[sel-1])
	}
	if sel < len(dates)-1 {
		view.Day.Next = statsURL(view.Range, metric.key, dates[sel+1])
	}
	view.Day.Models, err = h.statsModels(ctx, windows[sel], metric)
	dayTotal := metric.ofDay(stats[sel])
	scale, cut := dayTotal, false
	if metric.key == "cost" {
		scale, cut = statsListScale(metric, view.Day.Models)
	}
	if metric.rate {
		scale = metric.max
		for _, m := range view.Day.Models {
			scale = max(scale, metric.value(m.ModelTotals))
		}
	}
	for i := range view.Day.Models {
		view.Day.Models[i].colour(metric, colours, dayTotal, scale, cut)
	}
	return err
}

// statsDays cuts the last n calendar days, today included, in now's time zone,
// oldest first. Days before the first recorded one are left out: they would
// read as "no traffic" when nothing was being recorded.
func statsDays(now time.Time, n int, first time.Time) []store.Window {
	y, m, d := now.Date()
	var out []store.Window
	for i := n - 1; i >= 0; i-- {
		w := store.Window{
			Since: time.Date(y, m, d-i, 0, 0, 0, 0, now.Location()),
			Until: time.Date(y, m, d-i+1, 0, 0, 0, 0, now.Location()),
		}
		if i == 0 || w.Until.After(first) {
			out = append(out, w)
		}
	}
	return out
}

// statsSlots cuts the days into the chart's bars: one per day, or one per hour.
// Hours are counted from midnight, so a day has 23 or 25 when the clocks change.
func statsSlots(days []store.Window, hourly bool) []statsSlot {
	var out []statsSlot
	for i, d := range days {
		if !hourly {
			out = append(out, statsSlot{Window: d, Day: i, First: true})
			continue
		}
		for t := d.Since; t.Before(d.Until); t = t.Add(time.Hour) {
			out = append(out, statsSlot{Window: store.Window{Since: t, Until: t.Add(time.Hour)}, Day: i, First: t.Equal(d.Since)})
		}
	}
	return out
}

// statsSum adds up everything in the given slots.
func statsSum(byModel ...map[string]store.ModelTotals) store.ModelTotals {
	var sum store.ModelTotals
	for _, models := range byModel {
		for _, t := range models {
			sum.Add(t)
		}
	}
	return sum
}

// statsBefore adds up the same number of days before the range, up to the same
// time of day, since today is still running. False when that period was not
// recorded in full, as there is nothing to compare with then.
func (h *Handler) statsBefore(ctx context.Context, view *statsView, now, first time.Time) (store.ModelTotals, bool, error) {
	y, m, d := now.Date()
	before := store.Window{Since: time.Date(y, m, d-2*view.Range+1, 0, 0, 0, 0, now.Location()), Until: now.AddDate(0, 0, -view.Range)}
	if first.After(before.Since) {
		return store.ModelTotals{}, false, nil
	}
	past, err := h.reader.DailyModels(ctx, []store.Window{before})
	if err != nil {
		return store.ModelTotals{}, false, err
	}
	view.Before = before.Since.Format(statsDateLayout) + " to " + before.Until.Format(statsDateLayout+" 15:04")
	return statsSum(past...), true, nil
}

// compare fills in the change since the period before. Cost compares what was
// paid.
func (c *statsCard) compare(metric statsMetric, past, total store.ModelTotals) {
	was, is := metric.own(past), metric.own(total)
	if was == 0 {
		return
	}
	delta := store.NewDelta(was, is)
	c.Trend, c.Was = fmtDelta(delta, unitCount), "was "+metric.top(was)
	if metric.max == 1 {
		// In points: "-24%" of a percentage reads as the wrong number.
		c.Trend = fmt.Sprintf("%+.1f points", (is-was)*100)
	}
	c.Verdict = delta.Verdict(store.DirectionOf(metric.direction))
}

// Size of a card's trend line, in viewBox units.
const (
	statsSparkWidth  = 100.0
	statsSparkHeight = 24.0
)

// statsSpark draws the metric per finished day: today would always look like a
// drop. Amounts are drawn from zero; a rate from its lowest day, since its
// changes would not show otherwise, but over no less than a tenth of its value.
func statsSpark(metric statsMetric, stats []store.DayStats) string {
	var v []float64
	for _, d := range stats[:len(stats)-1] {
		// A rate has no value on a day with nothing to measure it on.
		if !metric.rate || d.Tokens > 0 {
			v = append(v, metric.own(statsDayTotals(d)))
		}
	}
	if len(v) < 2 || slices.Max(v) == 0 {
		return ""
	}
	low, high := 0.0, slices.Max(v)
	if metric.rate {
		low = min(slices.Min(v), high*0.9)
	}
	points := make([]string, len(v))
	for i, x := range v {
		points[i] = fmt.Sprintf("%.1f,%.1f", float64(i)/float64(len(v)-1)*statsSparkWidth,
			(1-(x-low)/(high-low))*statsSparkHeight)
	}
	return strings.Join(points, " ")
}

// statsIdle is a day on which nothing at all was recorded.
func statsIdle(d store.DayStats) bool { return d.Requests == 0 && d.SpendUSD == 0 }

// statsUsual is the median of a figure over the range's other days, leaving out
// today (still running) and idle days. False when no day is left.
func statsUsual(stats []store.DayStats, sel int, value func(store.DayStats) float64) (float64, bool) {
	var v []float64
	for i, d := range stats {
		if i != sel && i != len(stats)-1 && !statsIdle(d) {
			v = append(v, value(d))
		}
	}
	if len(v) == 0 {
		return 0, false
	}
	slices.Sort(v)
	return (v[(len(v)-1)/2] + v[len(v)/2]) / 2, true
}

// statsListScale is the cost a full-width bar in the day's list stands for, by
// the chart's rule for virtual cost, and whether that rule applies: with nothing
// paid there is nothing to make room for.
func statsListScale(metric statsMetric, rows []statsModel) (float64, bool) {
	paid := false
	totals := make([]store.ModelTotals, len(rows))
	for i, m := range rows {
		totals[i] = m.ModelTotals
		paid = paid || metric.own(m.ModelTotals) > 0
	}
	return statsScale(metric, totals), paid
}

// colour sets how the row is drawn: its own part in the model's chart colour,
// its virtual cost in a faint tint of it, cut like in the chart when cut is set.
// total is the whole day, scale what a full-width bar stands for.
func (m *statsModel) colour(metric statsMetric, colours map[string]string, total, scale float64, cut bool) {
	m.Ratio = fmtStatsCache(m.ModelTotals)
	m.Color = neutralColor // classifiers and the folded tail: no single model
	if c, ok := colours[m.Name]; ok && !m.Classifier {
		m.Color = c
	}
	all, own := metric.value(m.ModelTotals), metric.own(m.ModelTotals)
	if metric.rate {
		m.Share = metric.format(m.ModelTotals)
		if metric.key == "price" {
			m.Ratio = m.Share
		}
		if own > 0 {
			m.Bars = []statsBar{{statsModelClass, pctWidth(own / scale), m.Color}}
		}
		return
	}
	m.Share = "0%"
	if total <= 0 {
		return
	}
	m.Share = pctWidth(all / total)
	if own > 0 {
		m.Bars = append(m.Bars, statsBar{statsModelClass, pctWidth(own / scale), m.Color})
	}
	if virtual := all - own; virtual > 0 {
		bar := statsBar{statsVirtualClass, pctWidth(virtual / scale), m.Color}
		if drawn := statsVirtualHeight(virtual, own, scale); cut && drawn < virtual {
			bar = statsBar{statsCutClass, pctWidth(drawn / scale), m.Color}
			m.Share += " of the day's cost; the virtual part is cut off here"
		}
		m.Bars = append(m.Bars, bar)
	}
}

// statsShortModel drops a routing prefix: "~deepseek/deepseek-pro" is
// "deepseek-pro".
func statsShortModel(name string) string { return name[strings.LastIndex(name, "/")+1:] }

// statsVirtualStub is the least height, as a share of the chart, that virtual
// cost may use: room for the cut mark on a day with next to nothing paid.
const statsVirtualStub = 0.08

// statsVirtualHeight is how much of a bar's virtual cost is drawn: no more than
// what was paid, so it is at most half of the bar, or the stub if that is more.
func statsVirtualHeight(virtual, own, top float64) float64 {
	return min(virtual, max(own, statsVirtualStub*top))
}

// statsScale is the value at the top of the chart: the lowest one at which every
// bar fits, with its virtual cost cut by statsVirtualHeight.
func statsScale(metric statsMetric, totals []store.ModelTotals) float64 {
	if metric.max > 0 {
		return metric.max
	}
	highest, top := 0.0, 0.0
	for _, t := range totals {
		all, own := metric.value(t), metric.own(t)
		highest = max(highest, all)
		top = max(top, min(all, 2*own))
	}
	if top == 0 {
		return highest // nothing was paid, so there is nothing to flatten
	}
	return top
}

// statsTallDay is how many times the usual day a day's cost may be before its
// bar is cut.
const statsTallDay = 3

// statsCostLimit lowers the top of a daily cost chart when a few expensive days
// would flatten all the others. At most a third of the days is cut: if more are
// that expensive, they are not the exception.
func statsCostLimit(metric statsMetric, totals []store.ModelTotals, top float64) float64 {
	var drawn []float64
	for _, t := range totals {
		if v := min(metric.value(t), 2*metric.own(t)); v > 0 {
			drawn = append(drawn, v)
		}
	}
	if len(drawn) == 0 {
		return top
	}
	slices.Sort(drawn)
	usual, twoThirds := drawn[len(drawn)/2], drawn[(len(drawn)*2+2)/3-1]
	return min(top, max(statsTallDay*usual, twoThirds))
}

// chart lays out one column per slot, scaled by statsScale and split by model.
// It returns the value at the top of the chart.
func (view *statsView) chart(metric statsMetric, slots []statsSlot, byModel []map[string]store.ModelTotals, colours map[string]string, sel int, now time.Time) float64 {
	totals := make([]store.ModelTotals, len(slots))
	paid := false
	for i := range slots {
		totals[i] = statsSum(byModel[i])
		paid = paid || metric.own(totals[i]) > 0
	}
	top := statsScale(metric, totals)
	if metric.key == "cost" && !view.Hourly {
		top = statsCostLimit(metric, totals, top)
	}
	var models []string
	if metric.rate {
		view.Legend = append(view.Legend, statsLegend{metric.class, metric.hint, "all models together"})
	} else {
		models, view.Families = statsStack(metric, byModel, colours)
	}
	if top > 0 {
		view.Max = metric.top(top)
	}
	layout := statsDateLayout
	if view.Hourly {
		layout += " 15:04"
	}
	hasVirtual, hasCut := false, false
	for i, slot := range slots {
		c := statsColumn{DayStart: view.Hourly && slot.First && i > 0, statsLink: statsLink{
			Label: slot.Since.Format(layout) + ": " + metric.format(totals[i]),
			URL:   statsURL(view.Range, metric.key, slot.Since.Format(statsDateLayout)), On: slot.Day == sel}}
		switch {
		case slot.Since.After(now):
			c.Label = slot.Since.Format(layout) + ": still to come"
		case slot.Until.After(now):
			c.Label += " so far"
		}
		own := metric.own(totals[i])
		virtual := metric.value(totals[i]) - own
		drawn := virtual
		if paid {
			drawn = statsVirtualHeight(virtual, own, top)
		}
		// A bar taller than the chart is squeezed into it, so its colours keep
		// their proportions, and marked as cut.
		scale := top
		if height := own + drawn; height > top*1.0001 {
			scale, c.Tall = height, true
		}
		add := func(class, colour, name string, v float64, format func(float64) string) {
			c.Bars = append(c.Bars, statsBar{class, pctWidth(v / scale), colour})
			c.Label += "\n" + name + ": " + format(v)
		}
		if v := metric.value(totals[i]); metric.rate {
			if v > 0 {
				c.Bars = []statsBar{{metric.class, pctWidth(v / top), ""}}
			}
			view.Columns = append(view.Columns, c)
			continue
		}
		for _, name := range models {
			if v := metric.own(byModel[i][name]); v > 0 {
				add(statsModelClass, colours[name], statsShortModel(name), v, metric.top)
			}
		}
		if virtual > 0 {
			hasVirtual = true
			add(statsVirtualClass, "", "virtual", virtual, fmtStatsVirtual)
			if drawn < virtual {
				hasCut = true
				c.Bars[len(c.Bars)-1] = statsBar{statsCutClass, pctWidth(drawn / scale), ""}
				c.Label += " (cut off in the chart)"
			}
		}
		if c.Tall {
			hasCut = true
			c.Label += "\n(taller than the chart, cut off)"
		}
		view.Columns = append(view.Columns, c)
	}
	if hasVirtual {
		view.Legend = append(view.Legend, statsLegend{statsVirtualClass, "virtual", "list price of calls served under a subscription, all models"})
	}
	if hasCut {
		view.Legend = append(view.Legend, statsLegend{statsCutClass, "cut off", "very expensive days are cut, and virtual cost is drawn no taller than what was paid; hover over the bar for the amounts"})
	}
	view.ticks(slots)
	return top
}

// ticks labels every day of an hourly chart, and about statsAxisLabels days of a
// daily one, counted back from today so the newest is always labelled.
func (view *statsView) ticks(slots []statsSlot) {
	days := slots[len(slots)-1].Day + 1
	step := 1
	if !view.Hourly {
		step = max((days+statsAxisLabels-1)/statsAxisLabels, 1)
	}
	for day := days - 1; day >= 0; day -= step {
		from := slices.IndexFunc(slots, func(s statsSlot) bool { return s.Day == day })
		n := 0
		for from+n < len(slots) && slots[from+n].Day == day {
			n++
		}
		view.Ticks = append(view.Ticks, statsTick{pctWidth((float64(from) + float64(n)/2) / float64(len(slots))),
			slots[from].Since.Format(statsDateLayout)})
	}
}

// statsFacts are the selected day's figures. A figure the day has nothing to
// base on is "—".
func statsFacts(stats []store.DayStats, sel int) []statsFact {
	d := stats[sel]
	fact := func(label, hint, value string, of func(store.DayStats) float64, format func(float64) string) statsFact {
		f := statsFact{Label: label, Hint: hint, Value: value}
		if u, ok := statsUsual(stats, sel, of); ok && format(u) != "—" {
			f.Usual = format(u)
		}
		return f
	}
	cache, failed := "—", "—"
	if d.Cacheable() {
		cache = fmtPct(d.CacheHitRate())
	}
	if d.Requests > 0 {
		failed = fmtPct(d.ErrorRate())
	}
	return []statsFact{
		fact("Paid", "every call, classifiers included", fmtUSD2(d.RealSpendUSD),
			func(d store.DayStats) float64 { return d.RealSpendUSD }, fmtUSD2),
		fact("Virtual", "list price of calls served under a subscription", fmtMoney2(virtualSign, d.VirtualSpendUSD()),
			store.DayStats.VirtualSpendUSD, fmtStatsVirtual),
		fact("Requests", "client calls", fmtTokens(d.Requests),
			func(d store.DayStats) float64 { return float64(d.Requests) }, fmtStatsCount),
		fact("Tokens", fmtTokens(d.CacheReadTokens)+" cache read, "+fmtTokens(d.CacheWriteTokens)+" cache write, "+
			fmtTokens(d.InputTokens)+" uncached input, "+fmtTokens(d.OutputTokens)+" output", fmtTokens(d.Tokens),
			func(d store.DayStats) float64 { return float64(d.Tokens) }, fmtStatsCount),
		fact("Failed", fmtTokens(d.Errors)+" client calls; client hang-ups do not count", failed,
			func(d store.DayStats) float64 { return d.ErrorRate() }, fmtPct),
		fact("Cache hit", "share of prompt tokens served from cache", cache,
			func(d store.DayStats) float64 { return d.CacheHitRate() }, fmtPct),
		fact("First token", "median time to first token, streamed client calls", fmtDur(d.MedianTTFTMs),
			func(d store.DayStats) float64 { return float64(d.MedianTTFTMs) }, func(v float64) string { return fmtDur(int64(v)) }),
	}
}

// statsModels lists what served the day, largest share of the metric first.
// Classifier calls are one row, so the costs add up to the day's.
func (h *Handler) statsModels(ctx context.Context, day store.Window, metric statsMetric) ([]statsModel, error) {
	routes, err := h.reader.RoutesOn(ctx, day)
	if err != nil {
		return nil, err
	}
	var out []statsModel
	for _, t := range routes {
		out = append(out, statsModel{Name: t.Model, Provider: t.Provider, Classifier: t.Model == store.ClassifierModel,
			Errors: t.Errors, ModelTotals: t.ModelTotals})
	}
	return rankStatsModels(out, metric), nil
}

// rankStatsModels sorts by the metric and folds the tail into one row. A rate is
// ranked by the prompt tokens behind it: 0% of a few tokens is not news.
func rankStatsModels(rows []statsModel, metric statsMetric) []statsModel {
	weight := metric.value
	if metric.rate {
		weight = func(t store.ModelTotals) float64 { return float64(t.InputTokens + t.CacheReadTokens) }
	}
	slices.SortStableFunc(rows, func(a, b statsModel) int {
		switch va, vb := weight(a.ModelTotals), weight(b.ModelTotals); {
		case va > vb:
			return -1
		case va < vb:
			return 1
		}
		return int(b.Requests - a.Requests)
	})
	// Folding a single row would save nothing.
	if len(rows) > statsModelRows+1 {
		rest := statsModel{Name: strconv.Itoa(len(rows)-statsModelRows) + " others"}
		for _, m := range rows[statsModelRows:] {
			rest.Errors += m.Errors
			rest.Add(m.ModelTotals)
		}
		rows = append(rows[:statsModelRows:statsModelRows], rest)
	}
	return rows
}
