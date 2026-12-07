package config

import (
	"strings"
	"testing"
)

const variantBase = `
version: "1.0"
providers:
  openrouter:
    type: "openai"
    endpoint: "https://openrouter.ai/api/v1"
    models: ["vendor/model"]
routers:
  - name: "primary"
    type: "simple"
    config:
      default_provider: "openrouter"
logging:
  level: "info"
`

// Alias members and catalog rows may name a declared model with upstream
// variant suffixes appended.
func TestVariantModelAcceptedInAliasesAndCatalog(t *testing.T) {
	loadConfigOK(t, variantBase+`
aliases:
  exacto-free:
    type: "pinned"
    provider: "openrouter"
    model: "vendor/model:exacto:free"
  pool:
    type: "group"
    select: "cheapest_input"
    members:
      - { provider: "openrouter", model: "vendor/model:nitro" }
      - { provider: "openrouter", model: "vendor/model:free" }
model_catalog:
  - provider: "openrouter"
    model: "vendor/model:floor"
    input_cost_per_mtok: 1.0
`)
}

// The base must still be declared: a suffix does not make any name valid.
func TestVariantOnUndeclaredModelRejected(t *testing.T) {
	err := loadConfig(t, variantBase+`
aliases:
  bad:
    type: "pinned"
    provider: "openrouter"
    model: "vendor/typo:free"
`)
	if err == nil || !strings.Contains(err.Error(), "not declared") {
		t.Fatalf("err = %v, want a not-declared error", err)
	}
}
