package main

import (
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/internal/quota"
	"github.com/cnf/arbiter/internal/store"
)

// #133: a poll's snapshots become one sample row per subscription window.
// Metered credit (OpenRouter) and snapshots with no upstream observation (the
// CPA placeholder) are skipped: their ObservedAt would be the poll time, so
// every poll would look like a new sample.
func TestQuotaSamplesPerSubscriptionWindow(t *testing.T) {
	observed := time.Date(2026, 12, 8, 14, 0, 0, 0, time.UTC)
	polled := observed.Add(time.Minute)
	reset5h := observed.Add(3 * time.Hour)
	reset7d := observed.Add(6 * 24 * time.Hour)
	snaps := []quota.Snapshot{
		{
			Provider: "claude", Credential: "claude-main.json", Upstream: "claude",
			ObservedAt: observed, PolledAt: polled,
			Windows: []quota.Window{
				{Name: "5h", Utilization: 0.4, Status: "allowed", ResetAt: reset5h},
				{Name: "7d", Utilization: 0.2, Status: "allowed", ResetAt: reset7d},
			},
		},
		{Provider: "claude", Credential: "claude-idle.json", Upstream: "claude"}, // placeholder, no ObservedAt
		{
			Provider: "openrouter", Credential: "sk-or-v1-abc", Upstream: "openrouter",
			Metered: true, ObservedAt: polled, PolledAt: polled,
			Windows: []quota.Window{{Name: "daily", Utilization: 0.75}},
		},
	}
	got := quotaSamples(snaps)
	if len(got) != 2 {
		t.Fatalf("samples = %d, want 2 (the claude 5h + 7d windows): %+v", len(got), got)
	}
	byWindow := map[string]store.QuotaSample{}
	for _, s := range got {
		byWindow[s.Window] = s
	}
	w5 := byWindow["5h"]
	if w5.Provider != "claude" || w5.Credential != "claude-main.json" || w5.Utilization != 0.4 || w5.Status != "allowed" {
		t.Errorf("5h sample = %+v", w5)
	}
	if !w5.ObservedAt.Equal(observed) || !w5.PolledAt.Equal(polled) || !w5.ResetAt.Equal(reset5h) {
		t.Errorf("5h times = observed %v polled %v reset %v", w5.ObservedAt, w5.PolledAt, w5.ResetAt)
	}
	if byWindow["7d"].Utilization != 0.2 {
		t.Errorf("7d sample = %+v", byWindow["7d"])
	}
}

// #97: an OpenRouter quota block polls with the provider's own endpoint and
// inference key, so GET /key describes the key the traffic goes out with.
func TestQuotaSourcesOpenRouterUsesProviderKey(t *testing.T) {
	cfg := &config.Config{Providers: map[string]config.ProviderConfig{
		"openrouter": {Endpoint: "https://openrouter.ai/api/v1", Key: "inference",
			Quota: &config.QuotaConfig{OpenRouter: &config.OpenRouterQuota{PollEvery: "30s"}}},
		"claude": {Quota: &config.QuotaConfig{CLIProxyAPI: &config.CLIProxyAPIQuota{URL: "http://cpa", ManagementKey: "cpa"}}},
		"plain":  {},
	}}
	got := quotaSources(cfg)
	want := []quota.Source{
		{Provider: "claude", Kind: quota.SourceCLIProxyAPI, URL: "http://cpa", ManagementKey: "cpa", PollEvery: quota.DefaultPollEvery},
		{Provider: "openrouter", Kind: quota.SourceOpenRouter, URL: "https://openrouter.ai/api/v1", APIKey: "inference", PollEvery: 30 * time.Second},
	}
	if len(got) != len(want) {
		t.Fatalf("sources = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("source %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// The Admin key goes to OpenAI itself, never to the provider's endpoint,
// which may be a gateway.
func TestQuotaSourcesOpenAINeverUsesProviderEndpoint(t *testing.T) {
	got := quotaSources(&config.Config{Providers: map[string]config.ProviderConfig{
		"gateway": {Endpoint: "http://gateway/v1", Key: "inference",
			Quota: &config.QuotaConfig{OpenAI: &config.OpenAIQuota{AdminKey: "admin"}}},
	}})
	want := quota.Source{Provider: "gateway", Kind: quota.SourceOpenAI, URL: "https://api.openai.com/v1", ManagementKey: "admin", PollEvery: quota.DefaultPollEvery}
	if len(got) != 1 || got[0] != want {
		t.Errorf("sources = %+v, want [%+v]", got, want)
	}
}

func TestQuotaSourcesOpenCode(t *testing.T) {
	got := quotaSources(&config.Config{Providers: map[string]config.ProviderConfig{
		"go": {Endpoint: "http://gateway/v1", Key: "inference",
			Quota: &config.QuotaConfig{OpenCodeGo: &config.OpenCodeGoQuota{}}},
		"zen": {Endpoint: "http://gateway/v1", Key: "inference",
			Quota: &config.QuotaConfig{OpenCodeZen: &config.OpenCodeZenQuota{BillingKey: "billing"}}},
	}})
	want := []quota.Source{
		{Provider: "go", Kind: quota.SourceOpenCodeGo, URL: "https://opencode.ai", APIKey: "inference", PollEvery: quota.DefaultPollEvery},
		{Provider: "zen", Kind: quota.SourceOpenCodeZen, URL: "https://opencode.ai", ManagementKey: "billing", PollEvery: quota.DefaultPollEvery},
	}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("sources = %+v, want %+v", got, want)
	}
}

// Live windows are dated by the poll, so sampling them would write a row per
// poll.
func TestQuotaSamplesSkipLiveWindows(t *testing.T) {
	got := quotaSamples([]quota.Snapshot{{Provider: "go", Live: true, ObservedAt: time.Now(),
		Windows: []quota.Window{{Name: "5h", Utilization: 0.3}}}})
	if len(got) != 0 {
		t.Errorf("samples = %+v, want none", got)
	}
}
