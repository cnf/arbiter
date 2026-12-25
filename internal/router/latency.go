package router

import (
	"sort"
	"sync/atomic"
	"time"

	"github.com/cnf/arbiter/pkg/types"
)

// MinLatencySamples is how many measured requests a member needs before its
// median counts for `select: fastest` (#137). Below it the member is
// "unmeasured" and ranks ahead of measured members, so real traffic measures
// it; there are no probe requests.
const MinLatencySamples = 5

// MinLatencyFailures is how many failed calls, with no successful one, make
// a member "failing" (#138): it then ranks after the measured members instead
// of ahead of them, so a member that always fails is no longer tried first on
// every request. Once its failures age out of the window it is "unmeasured"
// again and tried first, so nothing is locked out for good.
const MinLatencyFailures = 3

// LatencyWindow is how far back the medians reach, and LatencyRefresh how
// often they are re-read from the store; the pick only changes at a refresh.
// LatencyLongWindow is used for a member with too few samples in
// LatencyWindow (#146), see WithLongWindow.
const (
	LatencyWindow     = 24 * time.Hour
	LatencyLongWindow = 7 * 24 * time.Hour
	LatencyRefresh    = 5 * time.Minute
)

// LatencySample is one provider/model's measured median and the sample count
// behind it.
type LatencySample struct {
	MedianMs int64
	Samples  int64
	Failures int64
	// Long: the median and samples reach back LatencyLongWindow. Failures
	// always cover LatencyWindow only.
	Long bool
}

// WithLongWindow fills in the members of recent (LatencyWindow) that have too
// few samples with their samples from long (LatencyLongWindow), per member.
// Without it a group with a handful of requests a day never ranks: one
// member's samples expire while the next is being measured (#146).
//
// Failing is judged on the recent window alone, so a member that worked last
// week but only fails today still ranks last, and is tried again within a day.
func WithLongWindow(recent, long map[[2]string]LatencySample) map[[2]string]LatencySample {
	out := make(map[[2]string]LatencySample, len(recent)+len(long))
	for k, s := range recent {
		out[k] = s
	}
	for k, l := range long {
		if s := out[k]; s.State() == Unmeasured && l.Samples > s.Samples {
			out[k] = LatencySample{MedianMs: l.MedianMs, Samples: l.Samples, Failures: s.Failures, Long: true}
		}
	}
	return out
}

// LatencyState is where a member stands for `select: fastest`.
type LatencyState int

const (
	// Unmeasured: too few samples and not failing; tried first.
	Unmeasured LatencyState = iota
	// Measured: enough samples; ranked by median.
	Measured
	// Failing: no successful call and at least MinLatencyFailures failures;
	// ranked after the measured members.
	Failing
)

// State classifies a sample.
func (s LatencySample) State() LatencyState {
	switch {
	case s.Samples >= MinLatencySamples:
		return Measured
	case s.Samples == 0 && s.Failures >= MinLatencyFailures:
		return Failing
	default:
		return Unmeasured
	}
}

// MeasuredLatency holds the latest measured medians in memory, because a
// group member is picked on every request and that must not query the store.
// The table is swapped whole by Set (from a periodic refresh), so a pick only
// changes at a refresh, which is what keeps `fastest` from flapping between
// requests. The zero value is usable and knows nothing.
//
// Each kind of call has its own table, because their figures are not
// comparable: see callKind.
type MeasuredLatency struct {
	tables [callKinds]atomic.Pointer[map[string]LatencySample]
}

// callKind is how a call reaches a `fastest` group, which decides what its
// members are ranked on.
type callKind int

const (
	// streamedCall: a streamed client request, on time to first token.
	streamedCall callKind = iota
	// nonStreamedCall: any other client request, on its time at the provider
	// (#146). It has no time to first token.
	nonStreamedCall
	// classifierCall: a classifier's own call, on total latency (#137).
	classifierCall

	callKinds
)

// NewMeasuredLatency returns an empty table.
func NewMeasuredLatency() *MeasuredLatency { return &MeasuredLatency{} }

// Set replaces the whole table for streamed client requests. Keys are
// provider/model pairs.
func (m *MeasuredLatency) Set(samples map[[2]string]LatencySample) {
	m.tables[streamedCall].Store(keyed(samples))
}

// SetNonStreamed replaces the whole table for non-streamed client requests.
func (m *MeasuredLatency) SetNonStreamed(samples map[[2]string]LatencySample) {
	m.tables[nonStreamedCall].Store(keyed(samples))
}

// SetClassifier replaces the whole classifier table.
func (m *MeasuredLatency) SetClassifier(samples map[[2]string]LatencySample) {
	m.tables[classifierCall].Store(keyed(samples))
}

func keyed(samples map[[2]string]LatencySample) *map[string]LatencySample {
	t := make(map[string]LatencySample, len(samples))
	for k, v := range samples {
		t[catalogKey(k[0], k[1])] = v
	}
	return &t
}

// latencySource is what `select: fastest` ranks on. A CostLatencyLookup that
// also implements it supplies measured latency; one that doesn't leaves
// `fastest` with nothing to rank on (first-listed wins).
type latencySource interface {
	Latency(provider, model string) LatencySample
}

// WithMeasuredLatency pairs a catalog (may be nil) with measured latencies,
// for the alias resolver: cost strategies keep reading the catalog, `fastest`
// reads the measurements.
func WithMeasuredLatency(catalog CostLatencyLookup, measured *MeasuredLatency) CostLatencyLookup {
	return measuredCatalog{catalog: catalog, measured: measured}
}

type measuredCatalog struct {
	catalog  CostLatencyLookup
	measured *MeasuredLatency
	kind     callKind // the table `fastest` ranks on
}

// forCall returns the lookup a call of this kind resolves through: the same
// catalog, with `fastest` reading that kind's measurements. A lookup without
// measurements is returned as is.
func forCall(lookup CostLatencyLookup, kind callKind) CostLatencyLookup {
	if mc, ok := lookup.(measuredCatalog); ok {
		mc.kind = kind
		return mc
	}
	return lookup
}

func (c measuredCatalog) Lookup(provider, model string) (types.ModelCost, bool) {
	if c.catalog == nil {
		return types.ModelCost{}, false
	}
	return c.catalog.Lookup(provider, model)
}

func (c measuredCatalog) Latency(provider, model string) LatencySample {
	return c.measured.sample(provider, model, c.kind)
}

// fastestMember picks for `select: fastest`. Members without enough samples
// come first, in declared order, so each gets real traffic until it is
// measured (and again once its samples age out of the window) — unknown data
// never locks a member out. When every member is measured, the lowest median
// wins; ties go to the first listed. No catalog row is needed.
//
// A failing member (no success, MinLatencyFailures failures, #138) ranks
// after every measured member; when all members are failing, the first
// listed is picked.
func fastestMember(members []AliasMember, lookup CostLatencyLookup) AliasMember {
	src, ok := lookup.(latencySource)
	if !ok {
		return members[0]
	}
	best, firstFailing := -1, -1
	var bestMs int64
	for i, m := range members {
		s := src.Latency(m.Provider, m.Model)
		switch s.State() {
		case Unmeasured:
			return members[i]
		case Failing:
			if firstFailing == -1 {
				firstFailing = i
			}
		case Measured:
			if best == -1 || s.MedianMs < bestMs {
				best, bestMs = i, s.MedianMs
			}
		}
	}
	if best == -1 {
		best = firstFailing
	}
	return members[best]
}

// memberLatency measures a group member that names another alias as what
// that alias resolves to. Measurements are recorded under concrete
// provider/model pairs, so without this an alias member would never count as
// measured, would always rank first, and would keep its siblings from ever
// being picked.
type memberLatency struct {
	r      *AliasResolver
	lookup CostLatencyLookup
	depth  int
}

func (m memberLatency) Lookup(provider, model string) (types.ModelCost, bool) {
	if m.lookup == nil {
		return types.ModelCost{}, false
	}
	return m.lookup.Lookup(provider, model)
}

func (m memberLatency) Latency(provider, model string) LatencySample {
	src, ok := m.lookup.(latencySource)
	if !ok {
		return LatencySample{}
	}
	if _, isAlias := m.r.aliases[provider]; isAlias {
		p, inner, _, err := m.r.resolve(provider, m.depth+1, m.lookup)
		if err != nil {
			return LatencySample{}
		}
		if model == "" {
			model = inner
		}
		provider = p
	}
	return src.Latency(provider, model)
}

// sample returns the entry for provider/model among calls of this kind; the
// zero sample (Unmeasured) when there is none.
func (m *MeasuredLatency) sample(provider, model string, kind callKind) LatencySample {
	if m == nil {
		return LatencySample{}
	}
	t := m.tables[kind].Load()
	if t == nil {
		return LatencySample{}
	}
	return (*t)[catalogKey(provider, model)]
}

// FastestGroup is one `select: fastest` group as it ranks now, for the
// Models page (#137).
type FastestGroup struct {
	Name    string
	Members []FastestMember
	// Pick, NonStreamedPick and ClassifierPick index Members: what a streamed
	// client request, a non-streamed one and a classifier would get now.
	Pick, NonStreamedPick, ClassifierPick int
}

// FastestMember is one member and the measurements it ranks on. Provider
// and Model are what it resolves to (an alias member's target); Alias is
// the alias name when it names one.
type FastestMember struct {
	Alias       string
	Provider    string
	Model       string
	Client      LatencySample // streamed client requests
	NonStreamed LatencySample // the other client requests (#146)
	Classifier  LatencySample
}

// FastestGroups lists every `select: fastest` group by name, with each
// member's measurements and the current picks. Empty when there are none.
func (r *AliasResolver) FastestGroups() []FastestGroup {
	mc, _ := r.catalog.(measuredCatalog)
	var out []FastestGroup
	for name, a := range r.aliases {
		if a.Type != "group" || a.Select != "fastest" || len(a.Members) == 0 {
			continue
		}
		g := FastestGroup{Name: name}
		for _, m := range a.Members {
			fm := FastestMember{Provider: m.Provider, Model: m.Model}
			if _, isAlias := r.aliases[m.Provider]; isAlias {
				fm.Alias = m.Provider
				if p, inner, _, err := r.resolve(m.Provider, 1, r.catalog); err == nil {
					fm.Provider = p
					if fm.Model == "" {
						fm.Model = inner
					}
				}
			}
			fm.Client = mc.measured.sample(fm.Provider, fm.Model, streamedCall)
			fm.NonStreamed = mc.measured.sample(fm.Provider, fm.Model, nonStreamedCall)
			fm.Classifier = mc.measured.sample(fm.Provider, fm.Model, classifierCall)
			g.Members = append(g.Members, fm)
		}
		pick := func(kind callKind) int {
			return indexOf(a.Members, fastestMember(a.Members, memberLatency{r: r, lookup: forCall(r.catalog, kind)}))
		}
		g.Pick, g.NonStreamedPick, g.ClassifierPick = pick(streamedCall), pick(nonStreamedCall), pick(classifierCall)
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func indexOf(members []AliasMember, m AliasMember) int {
	for i, x := range members {
		if x == m {
			return i
		}
	}
	return 0
}
