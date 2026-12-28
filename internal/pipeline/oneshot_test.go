package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/router"
	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// fakeEmbedder records each call and fails the providers in errs.
type fakeEmbedder struct {
	calls []string // "provider/model", in call order
	errs  map[string]error
	usage types.EmbeddingsUsage
	model string // reply's model; "" echoes the routed one
}

func (f *fakeEmbedder) Relay(_ context.Context, _ *types.Endpoint, route types.Route, _ *types.RelayRequest) (*types.RelayResponse, []byte, error) {
	f.calls = append(f.calls, route.Provider+"/"+route.Model)
	if err, ok := f.errs[route.Provider]; ok {
		return nil, nil, err
	}
	model := f.model
	if model == "" {
		model = route.Model
	}
	resp := &types.RelayResponse{Model: model, Usage: f.usage}
	raw, _ := json.Marshal(map[string]interface{}{"object": "list", "data": []interface{}{map[string]interface{}{"embedding": []float64{0.5}}}, "model": model, "usage": f.usage})
	return resp, raw, nil
}

// embedProviders: two providers serve the same embedding model under
// different names (OpenRouter-style prefix), a third serves a different one,
// and "chatonly" serves no embeddings.
func embedProviders() map[string]types.ProviderConfig {
	return map[string]types.ProviderConfig{
		"a-openai":   {Name: "a-openai", Type: "openai", Models: []string{"gpt-x"}, Embeddings: []string{"text-embedding-3-small"}},
		"b-router":   {Name: "b-router", Type: "openai", Embeddings: []string{"openai/text-embedding-3-small", "openai/text-embedding-3-large"}},
		"c-local":    {Name: "c-local", Type: "ollama", Models: []string{"qwen3"}, Embeddings: []string{"nomic-embed"}},
		"d-chatonly": {Name: "d-chatonly", Type: "openai", Models: []string{"gpt-y"}},
	}
}

func newEmbedPipeline(t *testing.T, r router.Router, aliases map[string]router.Alias, fallbacks []string) (*Pipeline, *fakeEmbedder, *capturingWriter) {
	t.Helper()
	providers := embedProviders()
	var resolver *router.AliasResolver
	if aliases != nil {
		resolver = router.NewAliasResolver(aliases, providers, nil, nil)
	}
	if r == nil {
		r = &fakeRouter{}
	}
	catalog := router.NewStaticCatalog([]types.ModelCost{
		{Provider: "a-openai", Model: "text-embedding-3-small", InputCostPerMTok: 0.02},
		{Provider: "b-router", Model: "openai/text-embedding-3-small", InputCostPerMTok: 0.03},
	})
	w := &capturingWriter{}
	p := NewPipeline(nil, nil, nil, nil, r, &fakeUpstream{}, providers, fallbacks, nil, nil, fakeLogger{}, 0, resolver, w, catalog, nil, nil)
	fe := &fakeEmbedder{usage: types.EmbeddingsUsage{PromptTokens: 1000, TotalTokens: 1000}}
	p.SetEmbeddingsClient(fe)
	return p, fe, w
}

func embedBody(model string) []byte {
	return []byte(`{"model":"` + model + `","input":["remember this"]}`)
}

// A literal embedding model routes to the first provider listing it, and the
// row records it as an embeddings request priced input-only from the catalog.
func TestEmbeddingsLiteralModelRoutesAndRecords(t *testing.T) {
	p, fe, w := newEmbedPipeline(t, nil, nil, nil)
	out, err := p.ExecuteEmbeddings(context.Background(), embedBody("text-embedding-3-small"), "t1")
	if err != nil {
		t.Fatalf("ExecuteEmbeddings: %v", err)
	}
	if len(fe.calls) != 1 || fe.calls[0] != "a-openai/text-embedding-3-small" {
		t.Fatalf("calls = %v", fe.calls)
	}
	if !strings.Contains(string(out), `"embedding":[0.5]`) {
		t.Errorf("reply not returned: %s", out)
	}
	ev, ok := w.last()
	if !ok {
		t.Fatal("no event recorded")
	}
	if ev.Format != types.FormatEmbeddings || ev.RequestKind != types.RequestKindEmbedding || ev.Kind != "client" {
		t.Errorf("format/kind = %q/%q/%q", ev.Format, ev.RequestKind, ev.Kind)
	}
	if ev.StatusCode != 200 || ev.Usage.InputTokens != 1000 || ev.Usage.OutputTokens != 0 {
		t.Errorf("status/usage = %d %+v", ev.StatusCode, ev.Usage)
	}
	if ev.ItemCount != 1 {
		t.Errorf("ItemCount = %d, want 1 (one input)", ev.ItemCount)
	}
	// 1000 tokens * $0.02/MTok
	if ev.Usage.CostUSD < 0.0000199 || ev.Usage.CostUSD > 0.0000201 {
		t.Errorf("CostUSD = %v, want 0.00002", ev.Usage.CostUSD)
	}
	if ev.SessionKey != "" || ev.UserTurn != 0 || ev.Content != nil {
		t.Errorf("no session, turn or content expected: %+v", ev)
	}
}

// On failure the request moves to the SAME model on another provider (name
// matched without its provider prefix) and never to a different model.
func TestEmbeddingsFallbackKeepsTheModel(t *testing.T) {
	p, fe, w := newEmbedPipeline(t, nil, nil, []string{"c-local"})
	fe.errs = map[string]error{"a-openai": arbitererrors.NewUpstreamError("a-openai", 503, "down", nil)}
	if _, err := p.ExecuteEmbeddings(context.Background(), embedBody("text-embedding-3-small"), "t1"); err != nil {
		t.Fatalf("ExecuteEmbeddings: %v", err)
	}
	want := []string{"a-openai/text-embedding-3-small", "b-router/openai/text-embedding-3-small"}
	if strings.Join(fe.calls, ",") != strings.Join(want, ",") {
		t.Fatalf("calls = %v, want %v (fallback_providers c-local never tried)", fe.calls, want)
	}
	ev, _ := w.last()
	if ev.Provider != "b-router" || ev.Model != "openai/text-embedding-3-small" || ev.RouteSource != "fallback" {
		t.Errorf("recorded %s/%s source %q", ev.Provider, ev.Model, ev.RouteSource)
	}
}

// With no provider left that serves the same model, the error goes back to
// the client rather than to another model.
func TestEmbeddingsNoSameModelFallbackFails(t *testing.T) {
	p, fe, w := newEmbedPipeline(t, nil, nil, []string{"a-openai"})
	fe.errs = map[string]error{"c-local": arbitererrors.NewUpstreamError("c-local", 503, "down", nil)}
	_, err := p.ExecuteEmbeddings(context.Background(), embedBody("nomic-embed"), "t1")
	if err == nil {
		t.Fatal("want the upstream error")
	}
	if len(fe.calls) != 1 {
		t.Fatalf("calls = %v, want only the routed provider", fe.calls)
	}
	ev, _ := w.last()
	if ev.StatusCode != 503 || ev.Provider != "c-local" || ev.Format != types.FormatEmbeddings {
		t.Errorf("failed row = %+v", ev)
	}
}

// A chat model and an unknown name are 400s with a message that says which.
func TestEmbeddingsRejectsChatAndUnknownModels(t *testing.T) {
	p, fe, w := newEmbedPipeline(t, nil, nil, nil)
	for model, want := range map[string]string{
		"gpt-x":    "is a chat model",
		"qwen3":    "is a chat model",
		"gpt-y":    "is a chat model",
		"no-such":  "not a configured embedding model or alias",
		"nomic-ok": "not a configured embedding model or alias",
	} {
		_, err := p.ExecuteEmbeddings(context.Background(), embedBody(model), "t")
		var ue *arbitererrors.UnknownModelError
		if !errors.As(err, &ue) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want UnknownModelError containing %q", model, err, want)
		}
	}
	if len(fe.calls) != 0 {
		t.Errorf("nothing should be sent upstream: %v", fe.calls)
	}
	if ev, ok := w.last(); !ok || ev.StatusCode != 400 || ev.RequestKind != types.RequestKindEmbedding {
		t.Errorf("refusal not recorded as a 400 embeddings row: %+v", ev)
	} else if ev.ItemCount != 1 {
		t.Errorf("refusal row ItemCount = %d, want 1: a failed call still says what it carried", ev.ItemCount)
	}
}

func TestEmbeddingsRejectsEmptyInput(t *testing.T) {
	p, _, _ := newEmbedPipeline(t, nil, nil, nil)
	_, err := p.ExecuteEmbeddings(context.Background(), []byte(`{"model":"nomic-embed","input":[]}`), "t")
	if arbitererrors.StatusFor(err) != 400 {
		t.Fatalf("err = %v, want a 400", err)
	}
}

// A pinned alias onto an embedding model works; its fallbacks are the same
// model elsewhere, not the alias's group siblings.
func TestEmbeddingsAliasRoute(t *testing.T) {
	aliases := map[string]router.Alias{
		"memory-embed": {Name: "memory-embed", Type: "pinned", Provider: "b-router", Model: "openai/text-embedding-3-small"},
		"chatty":       {Name: "chatty", Type: "pinned", Provider: "a-openai", Model: "gpt-x"},
	}
	p, fe, w := newEmbedPipeline(t, nil, aliases, nil)
	fe.errs = map[string]error{"b-router": arbitererrors.NewUpstreamError("b-router", 429, "slow down", nil)}
	if _, err := p.ExecuteEmbeddings(context.Background(), embedBody("memory-embed"), "t1"); err != nil {
		t.Fatalf("ExecuteEmbeddings: %v", err)
	}
	if strings.Join(fe.calls, ",") != "b-router/openai/text-embedding-3-small,a-openai/text-embedding-3-small" {
		t.Fatalf("calls = %v", fe.calls)
	}
	if ev, _ := w.last(); ev.AliasUsed != "memory-embed" {
		t.Errorf("alias not recorded: %+v", ev)
	}

	_, err := p.ExecuteEmbeddings(context.Background(), embedBody("chatty"), "t2")
	if err == nil || !strings.Contains(err.Error(), "cannot serve /v1/embeddings") {
		t.Fatalf("alias onto a chat model: err = %v", err)
	}
}

// Chat requests must not reach an alias whose target only embeds.
func TestChatRefusesEmbeddingOnlyAlias(t *testing.T) {
	aliases := map[string]router.Alias{
		"memory-embed": {Name: "memory-embed", Type: "pinned", Provider: "b-router", Model: "openai/text-embedding-3-small"},
	}
	p, _, _ := newEmbedPipeline(t, nil, aliases, nil)
	p.normalizer = fakeNormalizer{model: "memory-embed"}
	p.denormalizer = fakeDenormalizer{}
	_, err := p.Execute(context.Background(), []byte("hello there, chat"), "openai", "t", "")
	var ue *arbitererrors.UnknownModelError
	if !errors.As(err, &ue) || !strings.Contains(err.Error(), "use it with /v1/embeddings") {
		t.Fatalf("err = %v, want refusal", err)
	}
}

// Nor one whose target only answers decision calls (#162).
func TestChatRefusesDecisionOnlyAlias(t *testing.T) {
	aliases := map[string]router.Alias{
		"decider": {Name: "decider", Type: "pinned", Provider: "a-openai", Model: "jev"},
	}
	p, _, _ := newEmbedPipeline(t, nil, aliases, nil)
	cfg := p.providers["a-openai"]
	cfg.Decisions = []string{"jev"}
	p.providers["a-openai"] = cfg
	p.normalizer = fakeNormalizer{model: "decider"}
	p.denormalizer = fakeDenormalizer{}
	_, err := p.Execute(context.Background(), []byte("hello there, chat"), "openai", "t", "")
	var ue *arbitererrors.UnknownModelError
	if !errors.As(err, &ue) || !strings.Contains(err.Error(), "is a decision model") {
		t.Fatalf("err = %v, want refusal", err)
	}
}

// With no model, the router decides on request_kind "embedding": a rule
// matching it routes; a rule that matches but names a chat model is skipped.
func TestEmbeddingsRouterRule(t *testing.T) {
	providers := embedProviders()
	rules := []router.PolicyRule{
		{When: router.PolicyCondition{}, Provider: "d-chatonly"}, // matches everything, chat target: skipped
		{When: router.PolicyCondition{RequestKind: types.RequestKindEmbedding}, Provider: "c-local"},
	}
	pr := router.NewPolicyRouter("p", rules, providers, nil, nil, nil)
	p, fe, w := newEmbedPipeline(t, pr, nil, nil)
	if _, err := p.ExecuteEmbeddings(context.Background(), []byte(`{"input":"x"}`), "t1"); err != nil {
		t.Fatalf("ExecuteEmbeddings: %v", err)
	}
	if len(fe.calls) != 1 || fe.calls[0] != "c-local/nomic-embed" {
		t.Fatalf("calls = %v, want the provider's first embedding model", fe.calls)
	}
	if ev, _ := w.last(); ev.RouteSource != "rule" {
		t.Errorf("route source = %q", ev.RouteSource)
	}
}

// A simple router lands on its default provider's embeddings, or refuses
// when that provider has none.
func TestEmbeddingsSimpleRouter(t *testing.T) {
	providers := embedProviders()
	p, fe, _ := newEmbedPipeline(t, router.NewSimpleRouter("s", "c-local", "", providers), nil, nil)
	if _, err := p.ExecuteEmbeddings(context.Background(), []byte(`{"input":"x"}`), "t1"); err != nil {
		t.Fatalf("ExecuteEmbeddings: %v", err)
	}
	if fe.calls[0] != "c-local/nomic-embed" {
		t.Fatalf("calls = %v", fe.calls)
	}

	p2, _, _ := newEmbedPipeline(t, router.NewSimpleRouter("s", "d-chatonly", "", providers), nil, nil)
	_, err := p2.ExecuteEmbeddings(context.Background(), []byte(`{"input":"x"}`), "t2")
	if err == nil || !strings.Contains(err.Error(), "add a rule matching request_kind") {
		t.Fatalf("err = %v", err)
	}
}

// A 429 cools the provider for later requests too, and the next request
// skips it straight to the same model elsewhere.
func TestEmbeddingsCooldownShared(t *testing.T) {
	p, fe, _ := newEmbedPipeline(t, nil, nil, nil)
	e := arbitererrors.NewUpstreamError("a-openai", 429, "rate limited", nil)
	e.RetryAfter = time.Minute
	fe.errs = map[string]error{"a-openai": e}
	if _, err := p.ExecuteEmbeddings(context.Background(), embedBody("text-embedding-3-small"), "t1"); err != nil {
		t.Fatal(err)
	}
	fe.calls = nil
	fe.errs = nil
	if _, err := p.ExecuteEmbeddings(context.Background(), embedBody("text-embedding-3-small"), "t2"); err != nil {
		t.Fatal(err)
	}
	if len(fe.calls) != 1 || !strings.HasPrefix(fe.calls[0], "b-router/") {
		t.Fatalf("calls = %v, want the cooling provider skipped", fe.calls)
	}
}

func TestEmbeddingsWithoutClientIsRefused(t *testing.T) {
	p, _, _ := newEmbedPipeline(t, nil, nil, nil)
	p.SetEmbeddingsClient(nil)
	if _, err := p.ExecuteEmbeddings(context.Background(), embedBody("nomic-embed"), "t"); err == nil {
		t.Fatal("want an error")
	}
}

// rerankProviders: Cohere bills per query, a router serves the same model
// under a prefixed name, Jina serves a different model.
func rerankProviders() map[string]types.ProviderConfig {
	return map[string]types.ProviderConfig{
		"a-cohere":  {Name: "a-cohere", Type: "openai", Rerank: []string{"rerank-v3.5"}},
		"b-router":  {Name: "b-router", Type: "openai", Rerank: []string{"cohere/rerank-v3.5"}},
		"c-jina":    {Name: "c-jina", Type: "openai", Rerank: []string{"jina-reranker-v3"}, Embeddings: []string{"jina-embeddings-v3"}},
		"d-chatter": {Name: "d-chatter", Type: "openai", Models: []string{"gpt-y"}},
	}
}

type fakeReranker struct {
	calls []string
	errs  map[string]error
	units int
	usage types.EmbeddingsUsage
}

func (f *fakeReranker) Relay(_ context.Context, e *types.Endpoint, route types.Route, _ *types.RelayRequest) (*types.RelayResponse, []byte, error) {
	f.calls = append(f.calls, e.Format+":"+route.Provider+"/"+route.Model)
	if err, ok := f.errs[route.Provider]; ok {
		return nil, nil, err
	}
	return &types.RelayResponse{Model: route.Model, Usage: f.usage, SearchUnits: f.units}, []byte(`{"results":[{"index":0,"relevance_score":0.7}]}`), nil
}

func newRerankPipeline(t *testing.T, r router.Router) (*Pipeline, *fakeReranker, *capturingWriter) {
	t.Helper()
	providers := rerankProviders()
	if r == nil {
		r = &fakeRouter{}
	}
	catalog := router.NewStaticCatalog([]types.ModelCost{
		{Provider: "a-cohere", Model: "rerank-v3.5", CostPerQuery: 0.002},
		{Provider: "c-jina", Model: "jina-reranker-v3", InputCostPerMTok: 0.02},
	})
	w := &capturingWriter{}
	p := NewPipeline(nil, nil, nil, nil, r, &fakeUpstream{}, providers, []string{"c-jina"}, nil, nil, fakeLogger{}, 0, nil, w, catalog, nil, nil)
	fr := &fakeReranker{}
	p.SetEmbeddingsClient(fr)
	return p, fr, w
}

func rerankBody(model string) []byte {
	return []byte(`{"model":"` + model + `","query":"which is relevant","documents":["a","b","c"]}`)
}

// A per-query model is priced cost_per_query x billed search units, the row
// is a rerank row, and the reply goes back unchanged.
func TestRerankPricedPerQuery(t *testing.T) {
	p, fr, w := newRerankPipeline(t, nil)
	fr.units = 3
	out, err := p.ExecuteOneShot(context.Background(), types.EndpointRerank, rerankBody("rerank-v3.5"), "t1")
	if err != nil {
		t.Fatalf("ExecuteOneShot: %v", err)
	}
	if !strings.Contains(string(out), "relevance_score") {
		t.Errorf("reply = %s", out)
	}
	ev, _ := w.last()
	if ev.Format != types.FormatRerank || ev.RequestKind != types.RequestKindRerank || ev.Provider != "a-cohere" {
		t.Errorf("row = %+v", ev)
	}
	if ev.ItemCount != 3 {
		t.Errorf("ItemCount = %d, want 3 (documents)", ev.ItemCount)
	}
	if ev.Usage.CostUSD < 0.00599 || ev.Usage.CostUSD > 0.00601 {
		t.Errorf("CostUSD = %v, want 3 x 0.002", ev.Usage.CostUSD)
	}

	// No search units reported: one query.
	fr.units = 0
	if _, err := p.ExecuteOneShot(context.Background(), types.EndpointRerank, rerankBody("rerank-v3.5"), "t2"); err != nil {
		t.Fatal(err)
	}
	if ev, _ := w.last(); ev.Usage.CostUSD < 0.00199 || ev.Usage.CostUSD > 0.00201 {
		t.Errorf("CostUSD = %v, want 0.002", ev.Usage.CostUSD)
	}
}

// A per-token model is priced on tokens only, and a provider-reported cost
// is kept as is.
func TestRerankPricedPerToken(t *testing.T) {
	p, fr, w := newRerankPipeline(t, nil)
	fr.usage = types.EmbeddingsUsage{TotalTokens: 1000}
	if _, err := p.ExecuteOneShot(context.Background(), types.EndpointRerank, rerankBody("jina-reranker-v3"), "t1"); err != nil {
		t.Fatal(err)
	}
	if ev, _ := w.last(); ev.Usage.InputTokens != 1000 || ev.Usage.CostUSD < 0.0000199 || ev.Usage.CostUSD > 0.0000201 {
		t.Errorf("usage = %+v", ev.Usage)
	}
	fr.usage = types.EmbeddingsUsage{TotalTokens: 1000, Cost: 0.5}
	fr.units = 2
	if _, err := p.ExecuteOneShot(context.Background(), types.EndpointRerank, rerankBody("rerank-v3.5"), "t2"); err != nil {
		t.Fatal(err)
	}
	if ev, _ := w.last(); ev.Usage.CostUSD != 0.5 {
		t.Errorf("reported cost not kept: %v", ev.Usage.CostUSD)
	}
}

// Same model only on fallback (scores on another model's scale would change
// what a client threshold means); fallback_providers is not used.
func TestRerankFallbackKeepsTheModel(t *testing.T) {
	p, fr, _ := newRerankPipeline(t, nil)
	fr.errs = map[string]error{"a-cohere": arbitererrors.NewUpstreamError("a-cohere", 503, "down", nil)}
	if _, err := p.ExecuteOneShot(context.Background(), types.EndpointRerank, rerankBody("rerank-v3.5"), "t1"); err != nil {
		t.Fatal(err)
	}
	want := "rerank:a-cohere/rerank-v3.5,rerank:b-router/cohere/rerank-v3.5"
	if strings.Join(fr.calls, ",") != want {
		t.Fatalf("calls = %v, want %s", fr.calls, want)
	}
}

// Each endpoint takes only its own models.
func TestRerankRefusesOtherModels(t *testing.T) {
	p, fr, _ := newRerankPipeline(t, nil)
	for model, want := range map[string]string{
		"gpt-y":              "is a chat model",
		"jina-embeddings-v3": "is not a rerank model",
		"nope":               "not a configured rerank model or alias",
	} {
		_, err := p.ExecuteOneShot(context.Background(), types.EndpointRerank, rerankBody(model), "t")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", model, err, want)
		}
	}
	_, err := p.ExecuteEmbeddings(context.Background(), []byte(`{"model":"jina-reranker-v3","input":"x"}`), "t")
	if err == nil || !strings.Contains(err.Error(), "is not an embedding model") {
		t.Errorf("rerank model on embeddings: err = %v", err)
	}
	if len(fr.calls) != 0 {
		t.Errorf("calls = %v", fr.calls)
	}
}

// With no model, rules pick rerank traffic by request_kind and skip targets
// of the wrong kind.
func TestRerankRouterRule(t *testing.T) {
	rules := []router.PolicyRule{
		{When: router.PolicyCondition{}, Provider: "d-chatter"},
		{When: router.PolicyCondition{RequestKind: types.RequestKindEmbedding}, Provider: "c-jina"},
		{When: router.PolicyCondition{RequestKind: types.RequestKindRerank}, Provider: "c-jina"},
	}
	p, fr, _ := newRerankPipeline(t, router.NewPolicyRouter("p", rules, rerankProviders(), nil, nil, nil))
	if _, err := p.ExecuteOneShot(context.Background(), types.EndpointRerank, []byte(`{"query":"q","documents":["a"]}`), "t"); err != nil {
		t.Fatal(err)
	}
	if len(fr.calls) != 1 || fr.calls[0] != "rerank:c-jina/jina-reranker-v3" {
		t.Fatalf("calls = %v", fr.calls)
	}
}
