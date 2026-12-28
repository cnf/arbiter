package config

import (
	"strings"
	"testing"
)

// embeddingsConfig declares an embedding model beside the chat models (#127).
const embeddingsConfig = `
version: "1.0"
providers:
  claude:
    type: "anthropic"
    endpoint: "https://api.anthropic.com"
    models: ["claude-3-haiku"]
  gpt4:
    type: "openai"
    endpoint: "https://api.openai.com/v1"
    models: ["gpt-4o"]
    embeddings: ["text-embedding-3-small"]
routers:
  - name: "primary"
    type: "simple"
    config:
      default_provider: "claude"
logging:
  level: "info"
`

func TestEmbeddingsListLoads(t *testing.T) {
	cfg := loadConfigOK(t, embeddingsConfig)
	p := cfg.Providers["gpt4"]
	if len(p.Embeddings) != 1 || p.Embeddings[0] != "text-embedding-3-small" {
		t.Fatalf("Embeddings = %v, want [text-embedding-3-small]", p.Embeddings)
	}
	// The chat list is untouched: every chat path reads Models alone, which
	// is what keeps an embedding model out of chat routing.
	if len(p.Models) != 1 || p.Models[0] != "gpt-4o" {
		t.Fatalf("Models = %v, want only the chat model", p.Models)
	}
}

// openai-chat is the documented name and openai the old one (#141): both load
// as the same provider, lists that need the type included, and moving from one
// to the other does not start a new config epoch.
func TestOpenAIChatIsTheOpenAIType(t *testing.T) {
	renamed := strings.ReplaceAll(embeddingsConfig, `type: "openai"`, `type: "openai-chat"`)
	if renamed == embeddingsConfig {
		t.Fatal("replacement did not apply")
	}
	was, now := loadConfigOK(t, embeddingsConfig), loadConfigOK(t, renamed)
	if got := now.Providers["gpt4"].Type; got != "openai" {
		t.Errorf("type openai-chat loaded as %q, want the internal openai", got)
	}
	if was.Epoch() != now.Epoch() {
		t.Error("renaming the type changed the config epoch")
	}
}

// A Responses provider is a full OpenAI one: chat, embeddings and decisions.
func TestOpenAIResponsesTypeLoads(t *testing.T) {
	cfg := loadConfigOK(t, strings.Replace(embeddingsConfig, `type: "openai"`, `type: "openai-responses"
    decisions: ["gpt-6-luna"]`, 1))
	if got := cfg.Providers["gpt4"].Type; got != "openai-responses" {
		t.Errorf("type = %q", got)
	}
}

func TestEmbeddingsRejectedOnAnthropicProvider(t *testing.T) {
	err := loadConfig(t, strings.Replace(embeddingsConfig,
		`models: ["claude-3-haiku"]`,
		`models: ["claude-3-haiku"]
    embeddings: ["voyage-3"]`, 1))
	if err == nil || !strings.Contains(err.Error(), `embeddings need type "openai-chat", "openai-responses" or "ollama"`) {
		t.Fatalf("Load: want embeddings-on-anthropic error, got %v", err)
	}
}

func TestEmbeddingsRejectsEmptyName(t *testing.T) {
	err := loadConfig(t, strings.Replace(embeddingsConfig,
		`embeddings: ["text-embedding-3-small"]`, `embeddings: [""]`, 1))
	if err == nil || !strings.Contains(err.Error(), "empty model name") {
		t.Fatalf("Load: want empty-name error, got %v", err)
	}
}

// An alias named like an embedding model would be unreachable once
// /v1/embeddings resolves declared names first, same as for chat models.
func TestAliasCollidingWithEmbeddingModelIsRejected(t *testing.T) {
	err := loadConfig(t, embeddingsConfig+`
aliases:
  text-embedding-3-small:
    type: "pinned"
    provider: "gpt4"
    model: "gpt-4o"
`)
	if err == nil || !strings.Contains(err.Error(), "collides with a model declared by provider") {
		t.Fatalf("Load: want alias/model collision error, got %v", err)
	}
}

// A catalog row may price an embedding model: it is declared, just not in
// models.
func TestCatalogRowForEmbeddingModelLoads(t *testing.T) {
	cfg := loadConfigOK(t, embeddingsConfig+`
model_catalog:
  - provider: "gpt4"
    model: "text-embedding-3-small"
    mode: "embedding"
    input_cost_per_mtok: 0.02
    output_cost_per_mtok: 0
`)
	if len(cfg.ModelCatalog) != 1 || cfg.ModelCatalog[0].Mode != ModeEmbedding {
		t.Fatalf("ModelCatalog = %+v, want the embedding row", cfg.ModelCatalog)
	}
}

// The check the catalog's mode exists for: a model the catalog knows is an
// embedder, filed under models where chat requests would reach it.
func TestCatalogEmbeddingRowForChatListedModelIsRejected(t *testing.T) {
	err := loadConfig(t, embeddingsConfig+`
model_catalog:
  - provider: "gpt4"
    model: "gpt-4o"
    mode: "embedding"
    input_cost_per_mtok: 1
`)
	if err == nil || !strings.Contains(err.Error(), "does not list it under embeddings") {
		t.Fatalf("Load: want misfiled-embedding error, got %v", err)
	}
}

// A model serving both (common on ollama) is listed in both, and passes.
func TestCatalogEmbeddingRowForModelInBothListsLoads(t *testing.T) {
	loadConfigOK(t, strings.Replace(embeddingsConfig,
		`embeddings: ["text-embedding-3-small"]`, `embeddings: ["text-embedding-3-small", "gpt-4o"]`, 1)+`
model_catalog:
  - provider: "gpt4"
    model: "gpt-4o"
    mode: "embedding"
    input_cost_per_mtok: 1
`)
}

func TestCatalogRejectsUnknownMode(t *testing.T) {
	err := loadConfig(t, embeddingsConfig+`
model_catalog:
  - provider: "gpt4"
    model: "gpt-4o"
    mode: "image_generation"
`)
	if err == nil || !strings.Contains(err.Error(), `unknown mode "image_generation"`) {
		t.Fatalf("Load: want unknown-mode error, got %v", err)
	}
}

// Generated catalog files get the mode check too: catching a misfiled model
// is what the generated mode is for. (Undeclared rows are still dropped.)
func TestCatalogFileEmbeddingRowForChatListedModelIsRejected(t *testing.T) {
	_, err := loadConfigWithFile(t, embeddingsConfig+`
model_catalog_file: "catalog.yaml"
`, `
model_catalog:
  - provider: "gpt4"
    model: "gpt-4o"
    mode: "embedding"
    input_cost_per_mtok: 1
  - provider: "gpt4"
    model: "text-embedding-3-small"
    mode: "embedding"
    input_cost_per_mtok: 0.02
`)
	if err == nil || !strings.Contains(err.Error(), "does not list it under embeddings") {
		t.Fatalf("Load: want misfiled-embedding error from the file row, got %v", err)
	}
}

// A file row for an embedding model is kept, not dropped as undeclared.
func TestCatalogFileKeepsEmbeddingRow(t *testing.T) {
	cfg, err := loadConfigWithFile(t, embeddingsConfig+`
model_catalog_file: "catalog.yaml"
`, `
model_catalog:
  - provider: "gpt4"
    model: "text-embedding-3-small"
    mode: "embedding"
    input_cost_per_mtok: 0.02
`)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.ModelCatalog) != 1 {
		t.Fatalf("ModelCatalog = %+v, want the embedding row kept", cfg.ModelCatalog)
	}
}

// A group may hold one embedding model on several providers, but never two
// embedding models: their vectors are not comparable (#127).
func TestEmbeddingGroupAliasRules(t *testing.T) {
	providers := strings.Replace(embeddingsConfig,
		`embeddings: ["text-embedding-3-small"]`,
		`embeddings: ["text-embedding-3-small", "text-embedding-3-large"]
  router:
    type: "openai"
    endpoint: "https://openrouter.ai/api/v1"
    embeddings: ["openai/text-embedding-3-small"]`, 1)

	loadConfigOK(t, providers+`
aliases:
  memory:
    type: "group"
    select: "ordered"
    members:
      - { provider: "gpt4", model: "text-embedding-3-small" }
      - { provider: "router", model: "openai/text-embedding-3-small" }
`)

	err := loadConfig(t, providers+`
aliases:
  memory:
    type: "group"
    members:
      - { provider: "gpt4", model: "text-embedding-3-small" }
      - { provider: "gpt4", model: "text-embedding-3-large" }
`)
	if err == nil || !strings.Contains(err.Error(), "mixes embeddings models") {
		t.Fatalf("two embedding models: err = %v", err)
	}

	err = loadConfig(t, providers+`
aliases:
  memory:
    type: "group"
    members:
      - { provider: "gpt4", model: "text-embedding-3-small" }
      - { provider: "gpt4", model: "gpt-4o" }
`)
	if err == nil || !strings.Contains(err.Error(), "with chat members") {
		t.Fatalf("embedding + chat: err = %v", err)
	}
}

// The rules look inside nested groups, whose members can receive the outer
// group's requests (#159).
func TestEmbeddingGroupRulesInsideNestedGroups(t *testing.T) {
	providers := strings.Replace(embeddingsConfig,
		`embeddings: ["text-embedding-3-small"]`,
		`embeddings: ["text-embedding-3-small", "text-embedding-3-large"]
    rerank: ["rerank-v3.5"]
  router:
    type: "openai"
    endpoint: "https://openrouter.ai/api/v1"
    models: ["openai/gpt-4o"]
    embeddings: ["openai/text-embedding-3-small"]`, 1) + `
aliases:
  small: { type: "pinned", provider: "gpt4", model: "text-embedding-3-small" }
  embedders:
    type: "group"
    members:
      - { provider: "small" }
      - { provider: "router", model: "openai/text-embedding-3-small" }
  middle: { type: "group", members: [{ provider: "embedders" }] }
  chat:
    type: "group"
    members:
      - { provider: "gpt4", model: "gpt-4o" }
      - { provider: "claude", model: "claude-3-haiku" }
`
	for _, tc := range []struct{ name, members, wantErr string }{
		{"same embedding model", `{ provider: "embedders" }, { provider: "small" }`, ""},
		{"only chat", `{ provider: "chat" }, { provider: "router", model: "openai/gpt-4o" }`, ""},
		{"own model replaces the inner ones", `{ provider: "small" }, { provider: "chat", model: "text-embedding-3-small" }`, ""},
		{"nested embeddings, chat beside", `{ provider: "embedders" }, { provider: "gpt4", model: "gpt-4o" }`, "with chat members"},
		{"embeddings beside nested chat", `{ provider: "small" }, { provider: "chat" }`, "with chat members"},
		{"two levels down", `{ provider: "middle" }, { provider: "chat" }`, "with chat members"},
		{"another embedding model", `{ provider: "embedders" }, { provider: "gpt4", model: "text-embedding-3-large" }`, "mixes embeddings models"},
		{"rerank", `{ provider: "embedders" }, { provider: "gpt4", model: "rerank-v3.5" }`, "group mixes"},
		{"cycle", `{ provider: "outer" }`, "cycle detected"},
		{"cycle through a nested group", `{ provider: "loop" }`, "cycle detected"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := loadConfig(t, providers+`  loop: { type: "group", members: [{ provider: "outer" }] }
  outer: { type: "group", members: [`+tc.members+`] }
`)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Load: err = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

// Decision models may not share a group with any other kind, nested or not
// (#162). One also listed for chat fits either kind of group.
func TestDecisionGroupAliasRules(t *testing.T) {
	providers := strings.Replace(embeddingsConfig,
		`models: ["gpt-4o"]`,
		`models: ["gpt-4o", "gpt-6-luna"]
    decisions: ["jev-1", "jev-2", "gpt-6-luna"]`, 1) + `
aliases:
  deciders: { type: "group", members: [{ provider: "gpt4", model: "jev-1" }, { provider: "gpt4", model: "jev-2" }] }
`
	const (
		dec, chat = `{ provider: "gpt4", model: "jev-1" }`, `{ provider: "gpt4", model: "gpt-4o" }`
		both      = `{ provider: "gpt4", model: "gpt-6-luna" }`
		embed     = `{ provider: "gpt4", model: "text-embedding-3-small" }`
		nested    = `{ provider: "deciders" }`
	)
	for _, tc := range []struct{ name, members, wantErr string }{
		{"only decisions, nested", nested + "," + dec, ""},
		{"both kinds beside decisions", both + "," + nested, ""},
		{"both kinds beside chat", both + "," + chat, ""},
		{"decision and chat", dec + "," + chat, "mixes the decision model"},
		{"nested decision and chat", chat + "," + nested, "mixes the decision model"},
		{"both kinds do not bridge", both + "," + chat + "," + dec, "mixes the decision model"},
		{"decision and a provider's default chat model", `{ provider: "claude" },` + dec, "mixes the decision model"},
		{"decision and embedding", dec + "," + embed, "mixes the decision model"},
		{"both kinds beside embedding", both + "," + embed, "with chat members"},
		{"embedding and a provider's default chat model", `{ provider: "claude" },` + embed, "with chat members"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := loadConfig(t, providers+`  g: { type: "group", members: [`+tc.members+`] }
`)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Load: err = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

// A pinned alias may target an embedding model.
func TestPinnedAliasOnEmbeddingModelLoads(t *testing.T) {
	loadConfigOK(t, embeddingsConfig+`
aliases:
  memory:
    type: "pinned"
    provider: "gpt4"
    model: "text-embedding-3-small"
`)
}

// A bare /embeddings route needs its first segment reserved, like the others.
func TestBasePathReservesEmbeddings(t *testing.T) {
	for _, seg := range []string{"embeddings", "rerank"} {
		if !basePathReserved[seg] {
			t.Errorf("%q must be a reserved base_path first segment", seg)
		}
	}
}

// rerank: is a list like embeddings: (#127): openai/ollama only, may be
// priced with a rerank-mode catalog row carrying cost_per_query, and a group
// may not mix it with embeddings or with another rerank model.
func TestRerankList(t *testing.T) {
	cfg := strings.Replace(embeddingsConfig,
		`embeddings: ["text-embedding-3-small"]`,
		`embeddings: ["text-embedding-3-small"]
    rerank: ["rerank-v3.5", "jina-reranker-v3"]`, 1)
	got := loadConfigOK(t, cfg+`
model_catalog:
  - provider: "gpt4"
    model: "rerank-v3.5"
    mode: "rerank"
    input_cost_per_mtok: 0
    output_cost_per_mtok: 0
    cost_per_query: 0.002
`)
	if got.ModelCatalog[0].CostPerQuery != 0.002 {
		t.Errorf("cost_per_query = %v", got.ModelCatalog[0].CostPerQuery)
	}

	if err := loadConfig(t, strings.Replace(embeddingsConfig, `models: ["claude-3-haiku"]`, `models: ["claude-3-haiku"]
    rerank: ["r"]`, 1)); err == nil || !strings.Contains(err.Error(), `rerank need type "openai-chat", "openai-responses" or "ollama"`) {
		t.Errorf("rerank on anthropic: err = %v", err)
	}

	if err := loadConfig(t, cfg+`
model_catalog:
  - provider: "gpt4"
    model: "gpt-4o"
    mode: "rerank"
`); err == nil || !strings.Contains(err.Error(), "does not list it under rerank") {
		t.Errorf("rerank row on a chat model: err = %v", err)
	}

	for name, members := range map[string]string{
		"two rerank models": `
      - { provider: "gpt4", model: "rerank-v3.5" }
      - { provider: "gpt4", model: "jina-reranker-v3" }`,
		"rerank and embedding": `
      - { provider: "gpt4", model: "rerank-v3.5" }
      - { provider: "gpt4", model: "text-embedding-3-small" }`,
	} {
		err := loadConfig(t, cfg+`
aliases:
  rr:
    type: "group"
    members:`+members+`
`)
		if err == nil || !strings.Contains(err.Error(), "group mixes") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}
