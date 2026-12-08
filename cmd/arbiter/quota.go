package main

import (
	"context"
	"sort"
	"time"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/internal/logging"
	"github.com/cnf/arbiter/internal/quota"
)

// newQuotaTracker builds the process-wide quota tracker (#90). Like the
// cooldown store it outlives reloads; configureQuota points it at the
// current config's sources.
func newQuotaTracker(logger logging.Logger) *quota.Tracker {
	return quota.NewTracker(func(provider string, err error) {
		logger.LogError(context.Background(), "warn", err,
			map[string]interface{}{"phase": "quota_poll", "provider": provider})
	})
}

// configureQuota (re)starts polling for every provider with a quota source.
// nil tracker is a no-op (tests that do not exercise quota pass nil).
func configureQuota(t *quota.Tracker, cfg *config.Config) {
	if t == nil {
		return
	}
	var sources []quota.Source
	for name, p := range cfg.Providers {
		if p.Quota == nil || p.Quota.CLIProxyAPI == nil {
			continue
		}
		cpa := p.Quota.CLIProxyAPI
		every := quota.DefaultPollEvery
		if cpa.PollEvery != "" {
			if d, err := time.ParseDuration(cpa.PollEvery); err == nil {
				every = d
			}
		}
		sources = append(sources, quota.Source{Provider: name, URL: cpa.URL, ManagementKey: cpa.ManagementKey, PollEvery: every})
	}
	sort.Slice(sources, func(i, j int) bool { return sources[i].Provider < sources[j].Provider })
	t.Configure(sources)
}
