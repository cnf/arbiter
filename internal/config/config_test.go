package config

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestLoadAcceptsOllamaProvider(t *testing.T) {
	path := t.TempDir() + "/arbiter.yaml"
	contents := `
version: "1.0"
providers:
  local:
    type: "ollama"
    endpoint: "http://localhost:11434/v1"
    models: ["llama2"]
routers:
  - name: "primary"
    type: "simple"
    config:
      default_provider: "local"
logging:
  level: "info"
`
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Providers["local"].Type != "ollama" {
		t.Fatalf("provider type = %q, want ollama", cfg.Providers["local"].Type)
	}
}

func TestLoadExpandsEnvironmentVariables(t *testing.T) {
	path := t.TempDir() + "/arbiter.yaml"
	contents := `
version: "1.0"
providers:
  provider:
    type: "openai"
    endpoint: "http://localhost:1234/v1"
    key: "${ARBITER_TEST_KEY}"
    models: ["test-model"]
routers:
  - name: "primary"
    type: "simple"
    config:
      default_provider: "provider"
logging:
  level: "info"
`
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := os.Setenv("ARBITER_TEST_KEY", "secret-value"); err != nil {
		t.Fatalf("set env: %v", err)
	}
	t.Cleanup(func() { _ = os.Unsetenv("ARBITER_TEST_KEY") })

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.Providers["provider"].Key; got != "secret-value" {
		t.Fatalf("provider key = %q, want secret-value", got)
	}
}

func TestLoadRejectsUnknownFields(t *testing.T) {
	path := t.TempDir() + "/arbiter.yaml"
	contents := `
version: "1.0"
providers:
  provider:
    type: "openai"
    endpoint: "http://localhost:1234/v1"
    api_key: "typo-should-be-key"
    models: ["test-model"]
routers:
  - name: "primary"
    type: "simple"
    config:
      default_provider: "provider"
logging:
  level: "info"
`
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	if _, err := Load(path); err == nil {
		t.Fatal("Load: want error for unknown field \"api_key\", got nil")
	}
}

func TestLoadStripsTrailingSlashFromEndpoint(t *testing.T) {
	path := t.TempDir() + "/arbiter.yaml"
	contents := `
version: "1.0"
providers:
  provider:
    type: "openai"
    endpoint: "http://localhost:1234/v1/"
    key: "test-key"
    models: ["test-model"]
routers:
  - name: "primary"
    type: "simple"
    config:
      default_provider: "provider"
logging:
  level: "info"
`
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.Providers["provider"].Endpoint; got != "http://localhost:1234/v1" {
		t.Fatalf("provider endpoint = %q, want trailing slash stripped", got)
	}
}

func TestLoadSessionAffinityAndCacheTTL(t *testing.T) {
	path := t.TempDir() + "/arbiter.yaml"
	contents := `
version: "1.0"
providers:
  provider:
    type: "openai"
    endpoint: "http://localhost:1234/v1"
    models: ["test-model"]
    cache_ttl: "30s"
    send_session_id: true
routers:
  - name: "primary"
    type: "simple"
    config:
      default_provider: "provider"
session_affinity:
  header: "X-Custom-Session"
  default_ttl: "10m"
logging:
  level: "info"
`
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.SessionAffinity.Header != "X-Custom-Session" {
		t.Fatalf("session header = %q, want X-Custom-Session", cfg.SessionAffinity.Header)
	}
	if cfg.SessionAffinity.DefaultTTL != "10m" {
		t.Fatalf("default_ttl = %q, want 10m", cfg.SessionAffinity.DefaultTTL)
	}
	if cfg.Providers["provider"].CacheTTL != "30s" {
		t.Fatalf("cache_ttl = %q, want 30s", cfg.Providers["provider"].CacheTTL)
	}
	if !cfg.Providers["provider"].SendSessionID {
		t.Fatal("send_session_id = false, want true")
	}
}

func TestLoadRejectsInvalidCacheTTL(t *testing.T) {
	path := t.TempDir() + "/arbiter.yaml"
	contents := `
version: "1.0"
providers:
  provider:
    type: "openai"
    endpoint: "http://localhost:1234/v1"
    models: ["test-model"]
    cache_ttl: "not-a-duration"
routers:
  - name: "primary"
    type: "simple"
    config:
      default_provider: "provider"
logging:
  level: "info"
`
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	if _, err := Load(path); err == nil {
		t.Fatal("Load: want error for invalid cache_ttl, got nil")
	}
}

func TestLoadRejectsInvalidSessionAffinityTTL(t *testing.T) {
	path := t.TempDir() + "/arbiter.yaml"
	contents := `
version: "1.0"
providers:
  provider:
    type: "openai"
    endpoint: "http://localhost:1234/v1"
    models: ["test-model"]
routers:
  - name: "primary"
    type: "simple"
    config:
      default_provider: "provider"
session_affinity:
  default_ttl: "5 minutes"
logging:
  level: "info"
`
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	if _, err := Load(path); err == nil {
		t.Fatal("Load: want error for invalid session_affinity.default_ttl, got nil")
	}
}

func TestLoadRoutingMaxRetryWait(t *testing.T) {
	for value, wantErr := range map[string]bool{`"30s"`: false, `"0"`: false, `"soon"`: true, `"-1s"`: true} {
		path := t.TempDir() + "/arbiter.yaml"
		contents := `
version: "1.0"
providers:
  provider:
    type: "openai"
    endpoint: "http://localhost:1234/v1"
    models: ["test-model"]
routers:
  - name: "primary"
    type: "simple"
    config:
      default_provider: "provider"
routing:
  max_retry_wait: ` + value + `
`
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}
		if _, err := Load(path); (err != nil) != wantErr {
			t.Errorf("max_retry_wait %s: err = %v, want error %v", value, err, wantErr)
		}
	}
}

// TestSessionAffinityNoPinAcceptsAnAliasDeclaredKind proves no_pin validates
// against request_kind values an alias declares, not just ones a classifier
// declares — either source makes a kind real.
func TestSessionAffinityNoPinAcceptsAnAliasDeclaredKind(t *testing.T) {
	cfg := loadConfigOK(t, baseConfig+`
aliases:
  subagent-worker:
    force: {}
    request_kind: "subagent"
session_affinity:
  no_pin: ["subagent"]
`)
	if len(cfg.SessionAffinity.NoPin) != 1 || cfg.SessionAffinity.NoPin[0] != "subagent" {
		t.Fatalf("no_pin = %v, want [subagent]", cfg.SessionAffinity.NoPin)
	}
}

// TestSessionAffinityNoPinAcceptsAClassifierDeclaredKind proves the other
// source: a heuristic classifier's match.request_kind (how "title" is
// declared in the shipped config) also counts as a known kind.
func TestSessionAffinityNoPinAcceptsAClassifierDeclaredKind(t *testing.T) {
	cfg := loadConfigOK(t, baseConfig+`
classifiers:
  - name: "title-detector"
    type: "heuristic"
    config:
      match:
        - mode: "prefix"
          pattern: "Generate a title"
      request_kind: "title"
      decisive: true
session_affinity:
  no_pin: ["title"]
`)
	if len(cfg.SessionAffinity.NoPin) != 1 || cfg.SessionAffinity.NoPin[0] != "title" {
		t.Fatalf("no_pin = %v, want [title]", cfg.SessionAffinity.NoPin)
	}
}

// TestSessionAffinityNoPinRejectsUnknownKind is the point of validating at
// all: a typo here would otherwise silently do nothing, invisible at
// runtime.
func TestSessionAffinityNoPinRejectsUnknownKind(t *testing.T) {
	err := loadConfig(t, baseConfig+`
session_affinity:
  no_pin: ["titel"]
`)
	if err == nil || !strings.Contains(err.Error(), "unknown request_kind") {
		t.Fatalf("want an unknown-request_kind error, got %v", err)
	}
}

// TestSessionAffinityNoPinRejectsEmptyEntry proves an empty string in the
// list is rejected rather than silently matching ordinary client traffic
// (which has no request_kind at all).
func TestSessionAffinityNoPinRejectsEmptyEntry(t *testing.T) {
	err := loadConfig(t, baseConfig+`
session_affinity:
  no_pin: [""]
`)
	if err == nil || !strings.Contains(err.Error(), "no_pin entries must not be empty") {
		t.Fatalf("want an empty-entry error, got %v", err)
	}
}

// TestSessionAffinityNoPinDefaultsEmpty proves the shipped default is no
// behaviour change: with no no_pin configured at all, every kind still pins.
func TestSessionAffinityNoPinDefaultsEmpty(t *testing.T) {
	cfg := loadConfigOK(t, baseConfig)
	if len(cfg.SessionAffinity.NoPin) != 0 {
		t.Fatalf("no_pin default = %v, want empty", cfg.SessionAffinity.NoPin)
	}
}

func TestLoadRejectsUnknownBilling(t *testing.T) {
	path := t.TempDir() + "/arbiter.yaml"
	contents := `
providers:
  provider:
    type: "openai"
    endpoint: "http://localhost:1234/v1"
    models: ["test-model"]
    billing: "flatrate"
routers:
  - name: "primary"
    type: "simple"
    config:
      default_provider: "provider"
logging:
  level: "info"
`
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "unknown billing") {
		t.Fatalf("Load: want unknown billing error, got %v", err)
	}
}

// admin.base_path is written into every URL the UI renders (#129), so a value
// that would change how a browser resolves those URLs is refused at load.
func TestAdminBasePathValidation(t *testing.T) {
	base := `
providers:
  provider:
    type: "anthropic"
    endpoint: "http://localhost:8317"
    models: ["test-model"]
routers:
  - name: "primary"
    type: "simple"
    config:
      default_provider: "provider"
admin:
  base_path: %q
`
	load := func(p string) error {
		path := t.TempDir() + "/arbiter.yaml"
		if err := os.WriteFile(path, []byte(fmt.Sprintf(base, p)), 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}
		_, err := Load(path)
		return err
	}
	for _, ok := range []string{"", "/arbiter", "/tools/arbiter", "/a.b_c~d-1"} {
		if err := load(ok); err != nil {
			t.Errorf("base_path %q rejected: %v", ok, err)
		}
	}
	for _, bad := range []string{"arbiter", "/", "/arbiter/", "//evil.example", "/a//b", "/a/../b", "/./a", "/a b", "/a?x", "/a#x", "/a%2F", "https://host/a", `/a"b`, "/admin", "/v1/arbiter", "/health"} {
		if err := load(bad); err == nil {
			t.Errorf("base_path %q accepted, want a config error", bad)
		} else if !strings.Contains(err.Error(), "base_path") {
			t.Errorf("base_path %q: error does not name the key: %v", bad, err)
		}
	}
}

func TestQuotaConfigValidatesAndRedacts(t *testing.T) {
	base := `
providers:
  provider:
    type: "anthropic"
    endpoint: "http://localhost:8317"
    models: ["test-model"]
    quota:
%s
routers:
  - name: "primary"
    type: "simple"
    config:
      default_provider: "provider"
logging:
  level: "info"
`
	load := func(quota string) (*Config, error) {
		path := t.TempDir() + "/arbiter.yaml"
		if err := os.WriteFile(path, []byte(fmt.Sprintf(base, quota)), 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}
		return Load(path)
	}
	for name, bad := range map[string]string{
		"no source":     "      {}",
		"no url":        "      cliproxyapi: {management_key: k}",
		"poll too fast": "      cliproxyapi: {url: \"http://cpa\", poll_every: 1s}",
	} {
		if _, err := load(bad); err == nil {
			t.Errorf("%s: want a config error", name)
		}
	}
	cfg, err := load("      cliproxyapi: {url: \"http://cpa\", management_key: secret-value, poll_every: 30s}")
	if err != nil {
		t.Fatalf("valid quota config rejected: %v", err)
	}
	if got := cfg.Redacted().Providers["provider"].Quota.CLIProxyAPI; got.ManagementKey != "" || got.URL != "http://cpa" {
		t.Errorf("redacted quota = %+v, want key blanked and url kept", got)
	}
	if cfg.Providers["provider"].Quota.CLIProxyAPI.ManagementKey != "secret-value" {
		t.Error("Redacted mutated the live config's management key")
	}

	// #97: the OpenRouter source.
	for name, bad := range map[string]string{
		"two sources":   "      cliproxyapi: {url: \"http://cpa\"}\n      openrouter: {}",
		"poll too fast": "      openrouter: {poll_every: 1s}",
	} {
		if _, err := load(bad); err == nil {
			t.Errorf("openrouter %s: want a config error", name)
		}
	}
	if _, err := load("      openrouter: {}"); err != nil {
		t.Errorf("bare openrouter source rejected: %v", err)
	}
	if _, err := load("      openrouter: {management_key: x}"); err == nil {
		t.Error("openrouter source has no management_key; want an unknown-field error")
	}
	cfg, err = load("      openrouter: {poll_every: 30s}")
	if err != nil {
		t.Fatalf("openrouter source rejected: %v", err)
	}
	if got := cfg.Redacted().Providers["provider"].Quota.OpenRouter; got == nil || got.PollEvery != "30s" {
		t.Errorf("redacted openrouter quota = %+v, want it kept", got)
	}

	// The OpenAI source: a separate Admin key, required and redacted.
	for name, bad := range map[string]string{
		"no admin key":  "      openai: {}",
		"two sources":   "      openai: {admin_key: k}\n      openrouter: {}",
		"poll too fast": "      openai: {admin_key: k, poll_every: 1s}",
	} {
		if _, err := load(bad); err == nil {
			t.Errorf("openai %s: want a config error", name)
		}
	}
	cfg, err = load("      openai: {admin_key: secret-value, poll_every: 30s}")
	if err != nil {
		t.Fatalf("openai source rejected: %v", err)
	}
	if got := cfg.Redacted().Providers["provider"].Quota.OpenAI; got == nil || got.AdminKey != "" || got.PollEvery != "30s" {
		t.Errorf("redacted openai quota = %+v, want key blanked and poll_every kept", got)
	}
	if cfg.Providers["provider"].Quota.OpenAI.AdminKey != "secret-value" {
		t.Error("Redacted mutated the live config's admin key")
	}

	// The OpenCode sources: Go uses the provider's key, the balance its own.
	for name, bad := range map[string]string{
		"no billing key":   "      opencode_zen: {}",
		"both":             "      opencode_go: {}\n      opencode_zen: {billing_key: k}",
		"go poll too fast": "      opencode_go: {poll_every: 1s}",
		"go takes no key":  "      opencode_go: {billing_key: k}",
	} {
		if _, err := load(bad); err == nil {
			t.Errorf("opencode %s: want a config error", name)
		}
	}
	cfg, err = load("      opencode_go: {poll_every: 30s}")
	if err != nil {
		t.Fatalf("opencode_go source rejected: %v", err)
	}
	if got := cfg.Redacted().Providers["provider"].Quota.OpenCodeGo; got == nil || got.PollEvery != "30s" {
		t.Errorf("redacted opencode_go quota = %+v, want it kept", got)
	}
	cfg, err = load("      opencode_zen: {billing_key: secret-value}")
	if err != nil {
		t.Fatalf("opencode_zen source rejected: %v", err)
	}
	if got := cfg.Redacted().Providers["provider"].Quota.OpenCodeZen; got == nil || got.BillingKey != "" {
		t.Errorf("redacted opencode_zen quota = %+v, want key blanked", got)
	}
	if cfg.Providers["provider"].Quota.OpenCodeZen.BillingKey != "secret-value" {
		t.Error("Redacted mutated the live config's billing key")
	}
}
