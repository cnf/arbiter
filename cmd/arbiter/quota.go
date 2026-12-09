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
			sources = append(sources, quota.Source{Provider: name, Kind: quota.SourceOpenRouter, URL: p.Endpoint, APIKey: p.Key, ManagementKey: or.ManagementKey, PollEvery: pollEvery(or.PollEvery)})
		}
	}
	sort.Slice(sources, func(i, j int) bool { return sources[i].Provider < sources[j].Provider })
	return sources
}
