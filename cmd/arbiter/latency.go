package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/cnf/arbiter/internal/router"
	"github.com/cnf/arbiter/internal/store"
)

// Measured latency for `select: fastest` (#137): the median time to first
// token per provider/model over latencyWindow, re-read every
// latencyRefresh. The pick only changes at a refresh, which keeps it from
// flapping between requests.
const (
	latencyWindow  = 24 * time.Hour
	latencyRefresh = 5 * time.Minute
)

// measuredLatency is the process-wide table every alias resolver reads, so a
// config reload does not lose it. Empty until startLatencyRefresh fills it (and
// in tests), which makes `fastest` pick first-listed.
var measuredLatency = router.NewMeasuredLatency()

// startLatencyRefresh fills measured from the store now and then every
// latencyRefresh until ctx ends. With no store, measured stays empty and
// `fastest` picks first-listed. A failed read keeps the previous table.
func startLatencyRefresh(ctx context.Context, reader *store.Reader, measured *router.MeasuredLatency) {
	if reader == nil {
		return
	}
	refreshLatency(ctx, reader, measured)
	go func() {
		t := time.NewTicker(latencyRefresh)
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

func refreshLatency(ctx context.Context, reader *store.Reader, measured *router.MeasuredLatency) {
	rows, err := reader.TTFTMedians(ctx, store.WindowFrom(latencyWindow))
	if err != nil {
		slog.Warn("reading measured latency failed; select: fastest keeps its previous data", "error", err)
		return
	}
	measured.Set(latencySamples(rows))

	rows, err = reader.ClassifierLatencyMedians(ctx, store.WindowFrom(latencyWindow))
	if err != nil {
		slog.Warn("reading measured classifier latency failed; select: fastest keeps its previous data for classifiers", "error", err)
		return
	}
	measured.SetClassifier(latencySamples(rows))
}

func latencySamples(rows []store.LatencyMedian) map[[2]string]router.LatencySample {
	samples := make(map[[2]string]router.LatencySample, len(rows))
	for _, r := range rows {
		samples[[2]string{r.Provider, r.Model}] = router.LatencySample{MedianMs: r.MedianMs, Samples: r.Samples}
	}
	return samples
}
