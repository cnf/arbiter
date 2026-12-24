package main

import (
	"context"
	"sort"
	"time"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/internal/logging"
	"github.com/cnf/arbiter/internal/quota"
	"github.com/cnf/arbiter/internal/store"
)

// newQuotaTracker builds the process-wide quota tracker (#90). Like the
// cooldown store it outlives reloads; configureQuota points it at the
// current config's sources.
//
// When sampler is non-nil every successful poll's subscription windows are
// recorded as samples (#133), so the Overview can show how fast a window fills.
// nil (no store, or tests) simply keeps no history.
func newQuotaTracker(logger logging.Logger, sampler store.QuotaSampler) *quota.Tracker {
	t := quota.NewTracker(func(provider string, err error) {
		logger.LogError(context.Background(), "warn", err,
			map[string]interface{}{"phase": "quota_poll", "provider": provider})
	})
	if sampler != nil {
		t.SetSampleRecorder(func(snaps []quota.Snapshot) {
			samples := quotaSamples(snaps)
			if len(samples) == 0 {
				return
			}
			if _, err := sampler.SaveQuotaSamples(context.Background(), samples); err != nil {
				logger.LogError(context.Background(), "warn", err,
					map[string]interface{}{"phase": "quota_samples"})
			}
		})
	}
	return t
}

// quotaSampler returns the writer as a QuotaSampler when it is one: a store
// configured means samples are kept, the no-op writer means none are.
func quotaSampler(w store.Writer) store.QuotaSampler {
	if qs, ok := w.(store.QuotaSampler); ok {
		return qs
	}
	return nil
}

// quotaSamples turns a poll's snapshots into store rows, one per subscription
// window. Metered credit and live windows (OpenCode Go) are skipped on
// purpose: they are read live each poll and their ObservedAt is the poll time, so every poll would look like
// a new sample and the history would be the poll log rather than the window's
// fill. A snapshot without an upstream observation (the CPA placeholder, or a
// metered reading) has nothing to date a sample by.
func quotaSamples(snaps []quota.Snapshot) []store.QuotaSample {
	var out []store.QuotaSample
	for _, s := range snaps {
		if s.Metered || s.Live || s.ObservedAt.IsZero() {
			continue
		}
		for _, w := range s.Windows {
			out = append(out, store.QuotaSample{
				Provider:    s.Provider,
				Credential:  s.Credential,
				Upstream:    s.Upstream,
				Window:      w.Name,
				Utilization: w.Utilization,
				Status:      w.Status,
				ResetAt:     w.ResetAt,
				ObservedAt:  s.ObservedAt,
				PolledAt:    s.PolledAt,
			})
		}
	}
	return out
}

// pollEvery parses a validated poll_every, defaulting when unset.
func pollEvery(s string) time.Duration {
	if d, err := time.ParseDuration(s); err == nil && s != "" {
		return d
	}
	return quota.DefaultPollEvery
}

// configureQuota (re)starts polling for every provider with a quota source.
// nil tracker is a no-op (tests that do not exercise quota pass nil).
func configureQuota(t *quota.Tracker, cfg *config.Config) {
	if t == nil {
		return
	}
	t.Configure(quotaSources(cfg))
}

// quotaSources is the polled source per provider with a quota block, sorted.
func quotaSources(cfg *config.Config) []quota.Source {
	var sources []quota.Source
	for name, p := range cfg.Providers {
		if p.Quota == nil {
			continue
		}
		switch {
		case p.Quota.CLIProxyAPI != nil:
			cpa := p.Quota.CLIProxyAPI
			sources = append(sources, quota.Source{Provider: name, Kind: quota.SourceCLIProxyAPI, URL: cpa.URL, ManagementKey: cpa.ManagementKey, PollEvery: pollEvery(cpa.PollEvery)})
		case p.Quota.OpenRouter != nil:
			or := p.Quota.OpenRouter
			// The provider's own endpoint and key: GET /key describes the key
			// the traffic actually goes out with.
			sources = append(sources, quota.Source{Provider: name, Kind: quota.SourceOpenRouter, URL: p.Endpoint, APIKey: p.Key, PollEvery: pollEvery(or.PollEvery)})
		case p.Quota.OpenAI != nil:
			oa := p.Quota.OpenAI
			// Always OpenAI itself, never p.Endpoint: that may be a gateway,
			// which must not receive the organization's Admin key.
			sources = append(sources, quota.Source{Provider: name, Kind: quota.SourceOpenAI, URL: quota.OpenAIBaseURL, ManagementKey: oa.AdminKey, PollEvery: pollEvery(oa.PollEvery)})
		case p.Quota.OpenCodeGo != nil:
			sources = append(sources, quota.Source{Provider: name, Kind: quota.SourceOpenCodeGo, URL: quota.OpenCodeBaseURL, APIKey: p.Key, PollEvery: pollEvery(p.Quota.OpenCodeGo.PollEvery)})
		case p.Quota.OpenCodeZen != nil:
			zen := p.Quota.OpenCodeZen
			sources = append(sources, quota.Source{Provider: name, Kind: quota.SourceOpenCodeZen, URL: quota.OpenCodeBaseURL, ManagementKey: zen.BillingKey, PollEvery: pollEvery(zen.PollEvery)})
		}
	}
	sort.Slice(sources, func(i, j int) bool { return sources[i].Provider < sources[j].Provider })
	return sources
}
