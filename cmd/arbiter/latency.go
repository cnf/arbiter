package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/internal/router"
	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/pkg/types"
)

// Measured latency for `select: fastest` (#137): the median per
// provider/model over router.LatencyWindow, or router.LatencyLongWindow for
// one with too few samples in it, re-read every router.LatencyRefresh. The pick only changes at a refresh, which keeps it
// from flapping between requests.

// measuredLatency is the process-wide table every alias resolver reads, so a
// config reload does not lose it. Empty until startLatencyRefresh fills it (and
// in tests), which makes `fastest` pick first-listed.
var measuredLatency = router.NewMeasuredLatency()

// startLatencyRefresh fills measured from the store now and then every
// router.LatencyRefresh until ctx ends. With no store, measured stays empty and
// `fastest` picks first-listed. A failed read keeps the previous table.
func startLatencyRefresh(ctx context.Context, reader *store.Reader, measured *router.MeasuredLatency) {
	if reader == nil {
		return
	}
	refreshLatency(ctx, reader, measured)
	go func() {
		t := time.NewTicker(router.LatencyRefresh)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				refreshLatency(ctx, reader, measured)
			}
		}
	}()
}

// refreshLatency re-reads each ranking's medians. They are independent: one
// that fails to read keeps its previous data and does not hold up the others.
func refreshLatency(ctx context.Context, reader *store.Reader, measured *router.MeasuredLatency) {
	for _, t := range []struct {
		what string
		read func(context.Context, store.Window) ([]store.LatencyMedian, error)
		set  func(map[[2]string]router.LatencySample)
	}{
		{"streamed requests", reader.TTFTMedians, measured.SetTTFT},
		{"calls that are not streamed", reader.WholeReplyMedians, measured.SetWholeReply},
	} {
		recent, err := t.read(ctx, store.WindowFrom(router.LatencyWindow))
		var long []store.LatencyMedian
		if err == nil {
			long, err = t.read(ctx, store.WindowFrom(router.LatencyLongWindow))
		}
		if err != nil {
			slog.Warn("reading measured latency failed; select: fastest keeps its previous data", "for", t.what, "error", err)
			continue
		}
		t.set(router.WithLongWindow(latencySamples(recent), latencySamples(long)))
	}
}

func latencySamples(rows []store.LatencyMedian) map[[2]string]router.LatencySample {
	samples := make(map[[2]string]router.LatencySample, len(rows))
	for _, r := range rows {
		samples[[2]string{r.Provider, r.Model}] = router.LatencySample{MedianMs: r.MedianMs, Samples: r.Samples, Failures: r.Failures}
	}
	return samples
}

// fastestGroups is the Models page's view of every `select: fastest` group
// (#137), built from whatever config is live when the page renders, against
// the same process-wide measurements and quota readings routing uses.
func fastestGroups(cfg *config.Config, quota router.QuotaLookup) []router.FastestGroup {
	// Resolution only checks that a provider exists, so names are enough.
	providers := make(map[string]types.ProviderConfig, len(cfg.Providers))
	for n := range cfg.Providers {
		providers[n] = types.ProviderConfig{Name: n}
	}
	resolver := buildAliasResolver(cfg.Aliases, providers, modelCostEntries(cfg.ModelCatalog))
	resolver.SetQuota(quota)
	return resolver.FastestGroups()
}
