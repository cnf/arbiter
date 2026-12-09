package main

import (
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/internal/quota"
)

// #97: an OpenRouter quota block polls with the provider's own endpoint and
// inference key, so GET /key describes the key the traffic goes out with.
func TestQuotaSourcesOpenRouterUsesProviderKey(t *testing.T) {
	cfg := &config.Config{Providers: map[string]config.ProviderConfig{
		"openrouter": {Endpoint: "https://openrouter.ai/api/v1", Key: "inference",
			Quota: &config.QuotaConfig{OpenRouter: &config.OpenRouterQuota{ManagementKey: "mgmt", PollEvery: "30s"}}},
		"claude": {Quota: &config.QuotaConfig{CLIProxyAPI: &config.CLIProxyAPIQuota{URL: "http://cpa", ManagementKey: "cpa"}}},
		"plain":  {},
	}}
	got := quotaSources(cfg)
	want := []quota.Source{
		{Provider: "claude", Kind: quota.SourceCLIProxyAPI, URL: "http://cpa", ManagementKey: "cpa", PollEvery: quota.DefaultPollEvery},
		{Provider: "openrouter", Kind: quota.SourceOpenRouter, URL: "https://openrouter.ai/api/v1", APIKey: "inference", ManagementKey: "mgmt", PollEvery: 30 * time.Second},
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
