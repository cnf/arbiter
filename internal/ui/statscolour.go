package ui

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/cnf/arbiter/internal/store"
)

// statsRouters colours models that pick another model themselves, such as
// openrouter/auto. They have no vendor, and on Overview they are "other"; here
// they can be most of a day.
var statsRouters = modelFamily{ID: "router", Label: "auto-routed", Color: "#ff6700"}

// statsFamilyOf is Overview's family of a model, so both pages use the same
// colours, plus the routers.
func statsFamilyOf(model string) modelFamily {
	f := familyOf("", model)
	if f.ID == otherFamily.ID && (strings.HasPrefix(model, "openrouter/") || strings.Contains(model, "auto")) {
		return statsRouters
	}
	return f
}

// statsShades tell a family's models apart: how far each moves from the family's
// colour, towards black (negative) or white.
var statsShades = []float64{0, -0.35, 0.45, -0.55, 0.7}

// statsShade is a "#rrggbb" colour moved towards black or white.
func statsShade(hex string, by float64) string {
	rgb, err := strconv.ParseUint(strings.TrimPrefix(hex, "#"), 16, 32)
	if err != nil {
		return hex
	}
	target := 0.0
	if by > 0 {
		target = 255
	}
	mix := func(shift uint) int {
		v := float64(rgb >> shift & 0xff)
		return int(v + (target-v)*max(by, -by) + 0.5)
	}
	return fmt.Sprintf("#%02x%02x%02x", mix(16), mix(8), mix(0))
}

// statsColours gives every model of the range its colour: that of its family, in
// a shade by its rank there. The rank is by tokens whatever the chart shows, so
// a model looks the same in every view. A routing prefix does not make another
// model: claude/claude-opus and claude-opus share a colour.
func statsColours(byModel []map[string]store.ModelTotals) map[string]string {
	key := func(name string) string {
		if f := statsFamilyOf(name).ID; f == statsRouters.ID || f == otherFamily.ID {
			return name
		}
		return statsShortModel(name)
	}
	tokens := map[string]int64{}
	names := map[string][]string{}
	for _, day := range byModel {
		for name, t := range day {
			k := key(name)
			tokens[k] += t.Tokens
			if !slices.Contains(names[k], name) {
				names[k] = append(names[k], name)
			}
		}
	}
	keys := make([]string, 0, len(names))
	for k := range names {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int {
		return cmp.Or(cmp.Compare(tokens[b], tokens[a]), cmp.Compare(a, b))
	})
	rank := map[string]int{}
	out := map[string]string{}
	for _, k := range keys {
		f := statsFamilyOf(names[k][0])
		colour := statsShade(f.Color, statsShades[rank[f.ID]%len(statsShades)])
		rank[f.ID]++
		for _, name := range names[k] {
			out[name] = colour
		}
	}
	return out
}

// statsFamily is one family in the legend, with the colours of its models.
type statsFamily struct {
	Label, Title string // Title lists the models
	Colors       []string
}

// statsStack orders the models that show in a chart of the metric, bottom up:
// families together, largest first, and the same in every bar.
func statsStack(metric statsMetric, byModel []map[string]store.ModelTotals, colours map[string]string) ([]string, []statsFamily) {
	models, families := map[string]float64{}, map[string]float64{}
	for _, day := range byModel {
		for name, t := range day {
			if v := metric.own(t); v > 0 {
				models[name] += v
				families[statsFamilyOf(name).ID] += v
			}
		}
	}
	names := make([]string, 0, len(models))
	for name := range models {
		names = append(names, name)
	}
	slices.SortFunc(names, func(a, b string) int {
		fa, fb := statsFamilyOf(a).ID, statsFamilyOf(b).ID
		return cmp.Or(cmp.Compare(families[fb], families[fa]), cmp.Compare(fa, fb),
			cmp.Compare(models[b], models[a]), cmp.Compare(a, b))
	})
	var legend []statsFamily
	last := ""
	for _, name := range names {
		f := statsFamilyOf(name)
		if f.ID != last {
			legend, last = append(legend, statsFamily{Label: f.Label, Title: name}), f.ID
		} else {
			legend[len(legend)-1].Title += "\n" + name
		}
		l := &legend[len(legend)-1]
		if !slices.Contains(l.Colors, colours[name]) {
			l.Colors = append(l.Colors, colours[name])
		}
	}
	return names, legend
}
