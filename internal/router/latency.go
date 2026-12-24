package router

import (
	"sync/atomic"

	"github.com/cnf/arbiter/pkg/types"
)

// MinLatencySamples is how many measured requests a member needs before its
// median counts for `select: fastest` (#137). Below it the member is
// "unmeasured" and ranks ahead of measured members, so real traffic measures
// it; there are no probe requests.
const MinLatencySamples = 5

// LatencySample is one provider/model's measured median and the sample count
// behind it.
type LatencySample struct {
	MedianMs int64
	Samples  int64
}

// MeasuredLatency holds the latest measured medians in memory, because a
// group member is picked on every request and that must not query the store.
// The table is swapped whole by Set (from a periodic refresh), so a pick only
// changes at a refresh, which is what keeps `fastest` from flapping between
// requests. The zero value is usable and knows nothing.
type MeasuredLatency struct {
	table atomic.Pointer[map[string]LatencySample]
}

// NewMeasuredLatency returns an empty table.
func NewMeasuredLatency() *MeasuredLatency { return &MeasuredLatency{} }

// Set replaces the whole table. Keys are provider/model pairs.
func (m *MeasuredLatency) Set(samples map[[2]string]LatencySample) {
	t := make(map[string]LatencySample, len(samples))
	for k, v := range samples {
		t[catalogKey(k[0], k[1])] = v
	}
	m.table.Store(&t)
}

// Latency returns the measured median for provider/model, and false when
// there are fewer than MinLatencySamples behind it (or nothing at all).
func (m *MeasuredLatency) Latency(provider, model string) (int64, bool) {
	if m == nil {
		return 0, false
	}
	t := m.table.Load()
	if t == nil {
		return 0, false
	}
	s, ok := (*t)[catalogKey(provider, model)]
	if !ok || s.Samples < MinLatencySamples {
		return 0, false
	}
	return s.MedianMs, true
}

// latencySource is what `select: fastest` ranks on. A CostLatencyLookup that
// also implements it supplies measured latency; one that doesn't leaves
// `fastest` with nothing to rank on (first-listed wins).
type latencySource interface {
	Latency(provider, model string) (int64, bool)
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
}

func (c measuredCatalog) Lookup(provider, model string) (types.ModelCost, bool) {
	if c.catalog == nil {
		return types.ModelCost{}, false
	}
	return c.catalog.Lookup(provider, model)
}

func (c measuredCatalog) Latency(provider, model string) (int64, bool) {
	return c.measured.Latency(provider, model)
}

// fastestMember picks for `select: fastest`. Members without enough samples
// come first, in declared order, so each gets real traffic until it is
// measured (and again once its samples age out of the window) — unknown data
// never locks a member out. When every member is measured, the lowest median
// wins; ties go to the first listed. No catalog row is needed.
func fastestMember(members []AliasMember, lookup CostLatencyLookup) AliasMember {
	src, ok := lookup.(latencySource)
	if !ok {
		return members[0]
	}
	best := -1
	var bestMs int64
	for i, m := range members {
		ms, measured := src.Latency(m.Provider, m.Model)
		if !measured {
			return members[i]
		}
		if best == -1 || ms < bestMs {
			best, bestMs = i, ms
		}
	}
	return members[best]
}
