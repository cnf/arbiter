package main

import (
	"testing"

	"github.com/cnf/arbiter/internal/config"
)

// #91: /models advertises a force alias's declared context_window so the
// client shows the right size; an alias that declares none stays unknown.
func TestModelsAdvertiseAliasContextWindow(t *testing.T) {
	cfg := &config.Config{Aliases: map[string]config.AliasConfig{
		"auto-1m":  {Force: map[string][]string{}, ContextWindow: 1_000_000},
		"auto":     {Force: map[string][]string{}},
		"auto-fit": {Force: map[string][]string{}, ContextWindow: 1_000_000, ContextWindowMode: config.ContextWindowFit},
	}}
	got := map[string]*int{}
	for _, m := range configuredModels(cfg) {
		got[m.ID] = m.MaxInputTokens
	}
	if w := got["auto-1m"]; w == nil || *w != 1_000_000 {
		t.Errorf("auto-1m max_input_tokens = %v, want 1000000", w)
	}
	// Fit mode (#98) still advertises the window: that is its whole point.
	if w := got["auto-fit"]; w == nil || *w != 1_000_000 {
		t.Errorf("auto-fit max_input_tokens = %v, want 1000000", w)
	}
	if w, ok := got["auto"]; !ok || w != nil {
		t.Errorf("auto max_input_tokens = %v (present %v), want listed with no window", w, ok)
	}
}

func TestModelsOmitInternalAliases(t *testing.T) {
	cfg := &config.Config{Aliases: map[string]config.AliasConfig{
		"public": {Type: "pinned", Provider: "p", Model: "m"},
		"hidden": {Type: "pinned", Provider: "p", Model: "m", Internal: true},
	}}
	models := configuredModels(cfg)
	if len(models) != 1 || models[0].ID != "public" {
		t.Errorf("models = %+v, want only public", models)
	}
	// The flag must also reach the resolver, which refuses direct use.
	r := buildAliasResolver(cfg.Aliases, nil, nil)
	if r.HasPublic("hidden") || !r.Has("hidden") || !r.HasPublic("public") {
		t.Error("resolver does not carry the internal flag")
	}
}

// /models lists embedding models marked mode "embedding" (#127); a model in
// both lists is listed once, as chat.
func TestModelsListEmbeddingModels(t *testing.T) {
	cfg := &config.Config{Providers: map[string]config.ProviderConfig{
		"local": {Type: "ollama", Models: []string{"qwen3", "both"}, Embeddings: []string{"nomic-embed", "both"}},
	}}
	got := map[string][]string{}
	for _, m := range configuredModels(cfg) {
		got[m.ID] = append(got[m.ID], m.Mode)
	}
	if len(got["nomic-embed"]) != 1 || got["nomic-embed"][0] != config.ModeEmbedding {
		t.Errorf("nomic-embed = %v, want one embedding row", got["nomic-embed"])
	}
	if len(got["both"]) != 1 || got["both"][0] != "" {
		t.Errorf("both = %v, want one chat row", got["both"])
	}
	if got["qwen3"][0] != "" {
		t.Errorf("qwen3 mode = %q", got["qwen3"][0])
	}
}

func TestModelsListRerankModels(t *testing.T) {
	cfg := &config.Config{Providers: map[string]config.ProviderConfig{
		"jina": {Type: "openai", Embeddings: []string{"jina-embeddings-v3"}, Rerank: []string{"jina-reranker-v3"}},
	}}
	got := map[string]string{}
	for _, m := range configuredModels(cfg) {
		got[m.ID] = m.Mode
	}
	if got["jina-reranker-v3"] != config.ModeRerank || got["jina-embeddings-v3"] != config.ModeEmbedding {
		t.Errorf("modes = %v", got)
	}
}
