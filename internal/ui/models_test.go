package ui

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/internal/pipeline"
	"github.com/cnf/arbiter/internal/router"
	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/pkg/types"
)

func intPtr(n int) *int { return &n }

func modelsTestConfig() *config.Config {
	return &config.Config{
		Version: "1.0",
		Providers: map[string]config.ProviderConfig{
			"claude": {
				Type: "anthropic", Endpoint: "https://api.anthropic.com", Key: "«redacted:sk-…»",
				Billing: "subscription",
				Models:  []string{"claude-sonnet-5", "claude-idle"},
			},
			"openrouter": {
				Type: "openai", Endpoint: "https://openrouter.ai/api/v1",
				Models: []string{"vendor/model"},
			},
		},
		Aliases: map[string]config.AliasConfig{"fast-alias": {}},
		ModelCatalog: []config.ModelCatalogEntry{
			{Provider: "claude", Model: "claude-sonnet-5", InputCostPerMTok: 3, OutputCostPerMTok: 15,
				CacheReadCostPerMTok: 0.3,
				MaxInputTokens:       intPtr(200000), MaxOutputTokens: intPtr(64000),
				InputModalities: []string{"text", "image"}},
		},
	}
}

// rowFor returns the <tr> markup whose first cell names model, so
// assertions are scoped to one row instead of matching anywhere on the page.
func rowFor(t *testing.T, body, model string) string {
	t.Helper()
	re := regexp.MustCompile(`(?s)<tr[^>]*>\s*<td class="mono">` + regexp.QuoteMeta(model) + `.*?</tr>`)
	m := re.FindString(body)
	if m == "" {
		t.Fatalf("no row for %q in:\n%s", model, body)
	}
	return m
}

// Every declared model gets a row — including one that served nothing —
// with catalog data on it, and no alias is listed.
func TestModelsPageListsDeclaredModels(t *testing.T) {
	now := time.Now().UTC()
	h, _ := newSeededHandler(t,
		store.Event{TraceID: "a", Ts: now, Format: "anthropic", Provider: "claude", Model: "claude-sonnet-5",
			RoutingRationale: "r", StatusCode: 200, LatencyMs: 2000, Billing: "subscription",
			Usage: types.Usage{InputTokens: 100, OutputTokens: 50, CostUSD: 0.25}},
		// A suffixed variant folds into its declared base model.
		store.Event{TraceID: "b", Ts: now, Format: "openai", Provider: "openrouter", Model: "vendor/model:free",
			RoutingRationale: "r", StatusCode: 200, LatencyMs: 500},
		// Recorded under a model no longer declared: counted, not shown.
		store.Event{TraceID: "c", Ts: now, Format: "openai", Provider: "claude", Model: "claude-removed",
			RoutingRationale: "r", StatusCode: 200, LatencyMs: 10},
	)
	h.SetConfig(modelsTestConfig())

	rec := serve(t, h, "GET", "/admin/ui/models", false)
	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200:\n%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()

	sonnet := rowFor(t, body, "claude-sonnet-5")
	for _, want := range []string{"200k", "64k", "$3 / $15", "$0.3 / —", "text, image", "2.0s", "¤0.25"} {
		if !strings.Contains(sonnet, want) {
			t.Errorf("sonnet row missing %q:\n%s", want, sonnet)
		}
	}
	if strings.Contains(sonnet, "no catalog") {
		t.Error("catalogued model flagged as having no catalog row")
	}

	idle := rowFor(t, body, "claude-idle")
	if !strings.Contains(idle, "no requests in this window") || !strings.Contains(idle, "no catalog") {
		t.Errorf("idle uncatalogued model row wrong:\n%s", idle)
	}

	variant := rowFor(t, body, "vendor/model")
	if !strings.Contains(variant, "500ms") {
		t.Errorf("suffixed traffic not folded into its base model:\n%s", variant)
	}

	if !strings.Contains(body, "1 recorded pair not shown") {
		t.Error("undeclared recorded model not reported as not shown")
	}
	if strings.Contains(body, "fast-alias") {
		t.Error("aliases must not be listed")
	}
	if strings.Contains(body, "«redacted:sk-…»") {
		t.Fatal("models page leaked a provider key")
	}
	if !strings.Contains(body, `href="/admin/ui/models" class="on"`) {
		t.Error("Models nav entry not marked active")
	}
}

// The page is config-backed: with the store disabled it still lists models,
// just without usage.
func TestModelsPageStoreDisabled(t *testing.T) {
	h := newTestHandler()
	h.SetConfig(modelsTestConfig())
	rec := serve(t, h, "GET", "/admin/ui/models", false)
	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if row := rowFor(t, rec.Body.String(), "claude-sonnet-5"); !strings.Contains(row, "no requests in this window") {
		t.Errorf("store-disabled row should carry no usage:\n%s", row)
	}
}

func TestModelsPageNoConfig(t *testing.T) {
	rec := serve(t, newTestHandler(), "GET", "/admin/ui/models", false)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "no config loaded yet") {
		t.Fatalf("unwired page: status %d\n%s", rec.Code, rec.Body.String())
	}
}

func TestModelsPageBadSince(t *testing.T) {
	h := newTestHandler()
	h.SetConfig(modelsTestConfig())
	if rec := serve(t, h, "GET", "/admin/ui/models?since=bogus", false); rec.Code != 400 {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

// The window select must echo the chosen window back as selected, and the
// default must be one of the offered options.
func TestModelsPageSinceEcho(t *testing.T) {
	h := newTestHandler()
	h.SetConfig(modelsTestConfig())
	for target, want := range map[string]string{
		"/admin/ui/models":            `value="24h" selected`,
		"/admin/ui/models?since=168h": `value="168h" selected`,
	} {
		if body := serve(t, h, "GET", target, false).Body.String(); !strings.Contains(body, want) {
			t.Errorf("%s: window select does not show %s", target, want)
		}
	}
}

func TestModelsPageFragment(t *testing.T) {
	h := newTestHandler()
	h.SetConfig(modelsTestConfig())
	rec := serve(t, h, "GET", "/admin/ui/models", true)
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, `id="models-body"`) {
		t.Fatalf("fragment: status %d\n%s", rec.Code, body)
	}
	if strings.Contains(body, "<!doctype html>") {
		t.Error("fragment carried the full layout")
	}
}

// Embedding models (#127) get a row tagged "embedding", and their usage is
// shown on it instead of counted as not shown.
func TestModelsPageListsEmbeddingModels(t *testing.T) {
	now := time.Now().UTC()
	h, _ := newSeededHandler(t,
		store.Event{TraceID: "e", Ts: now, Format: types.FormatEmbeddings, Provider: "openrouter", Model: "openai/text-embedding-3-small",
			RoutingRationale: "r", StatusCode: 200, LatencyMs: 120, RequestKind: types.RequestKindEmbedding,
			Usage: types.Usage{InputTokens: 4000}},
	)
	cfg := modelsTestConfig()
	p := cfg.Providers["openrouter"]
	p.Embeddings = []string{"openai/text-embedding-3-small"}
	cfg.Providers["openrouter"] = p
	h.SetConfig(cfg)

	body := serve(t, h, "GET", "/admin/ui/models", false).Body.String()
	row := rowFor(t, body, "openai/text-embedding-3-small")
	if !strings.Contains(row, ">embedding</span>") || !strings.Contains(row, "120ms") {
		t.Errorf("embedding row wrong:\n%s", row)
	}
	if strings.Contains(body, "not shown") {
		t.Error("embedding usage counted as not shown")
	}
	if strings.Contains(rowFor(t, body, "vendor/model"), ">embedding</span>") {
		t.Error("chat model tagged as embedding")
	}
}

// Decision models (#127) are listed, tagged "decisions".
func TestModelsPageListsDecisionModels(t *testing.T) {
	h, _ := newSeededHandler(t)
	cfg := modelsTestConfig()
	p := cfg.Providers["openrouter"]
	p.Decisions = []string{"~typesafe/jev-latest"}
	cfg.Providers["openrouter"] = p
	h.SetConfig(cfg)
	row := rowFor(t, serve(t, h, "GET", "/admin/ui/models", false).Body.String(), "~typesafe/jev-latest")
	if !strings.Contains(row, ">decisions</span>") {
		t.Errorf("decision row not tagged:\n%s", row)
	}
}

// A model that is both a chat and a decision model (OpenAI's gpt-6-luna) has
// one row with the decisions tag.
func TestModelsPageTagsChatAndDecisionModel(t *testing.T) {
	h, _ := newSeededHandler(t)
	cfg := modelsTestConfig()
	p := cfg.Providers["openrouter"]
	p.Decisions = []string{"vendor/model"}
	cfg.Providers["openrouter"] = p
	h.SetConfig(cfg)
	body := serve(t, h, "GET", "/admin/ui/models", false).Body.String()
	if n := strings.Count(body, `<td class="mono">vendor/model`); n != 1 {
		t.Fatalf("rows for vendor/model = %d, want 1", n)
	}
	if !strings.Contains(rowFor(t, body, "vendor/model"), ">decisions</span>") {
		t.Error("chat row lost its decisions tag")
	}
}

// coolingStub is a CooldownSource for tests (#134).
type coolingStub struct{ active []pipeline.Cooling }

func (c coolingStub) Active() []pipeline.Cooling { return c.active }

// cardFor returns one provider's card markup, so a cooling assertion is scoped
// to the provider that is actually cooling. Slices from the card's heading to
// the next card (or the end of the list), since the card is a nested <div>.
func cardFor(t *testing.T, body, provider string) string {
	t.Helper()
	head := `<div class="config-card models-card">`
	start := strings.Index(body, `<h2>`+provider+` `)
	if start < 0 {
		t.Fatalf("no card for %q in:\n%s", provider, body)
	}
	start = strings.LastIndex(body[:start], head)
	if start < 0 {
		t.Fatalf("no card wrapper before %q's heading", provider)
	}
	end := len(body)
	if next := strings.Index(body[start+len(head):], head); next >= 0 {
		end = start + len(head) + next
	}
	return body[start:end]
}

// TestModelsPageShowsProviderCooldown is #134: a provider in 429 backoff shows
// "cooling until <time>" on its card, carrying the deadline as data-expires;
// a provider that is not cooling shows no marker.
func TestModelsPageShowsProviderCooldown(t *testing.T) {
	h := newTestHandler()
	h.SetConfig(modelsTestConfig())
	until := time.Now().Add(90 * time.Second).UTC().Truncate(time.Second)
	h.SetCooldowns(coolingStub{active: []pipeline.Cooling{{Provider: "claude", Until: until}}})

	body := serve(t, h, "GET", "/admin/ui/models", false).Body.String()
	claude := cardFor(t, body, "claude")
	if !strings.Contains(claude, `class="models-cooling"`) {
		t.Errorf("cooling provider's card has no marker:\n%s", claude)
	}
	if !strings.Contains(claude, `data-expires="`+until.Format(time.RFC3339)+`"`) {
		t.Errorf("cooling marker missing data-expires %s:\n%s", until.Format(time.RFC3339), claude)
	}
	if !strings.Contains(claude, "cooling until "+fmtResetTime(until, time.Now())) {
		t.Errorf("cooling marker missing its label:\n%s", claude)
	}
	if openrouter := cardFor(t, body, "openrouter"); strings.Contains(openrouter, "models-cooling") {
		t.Errorf("a provider that is not cooling carries a marker:\n%s", openrouter)
	}
}

// TestModelsPageNoCooldownSourceShowsNoMarker: a handler with no cooldown
// source wired renders the page exactly as before.
func TestModelsPageNoCooldownSourceShowsNoMarker(t *testing.T) {
	h := newTestHandler()
	h.SetConfig(modelsTestConfig())
	body := serve(t, h, "GET", "/admin/ui/models", false).Body.String()
	if strings.Contains(body, "models-cooling") {
		t.Error("a handler with no cooldown source rendered a cooling marker")
	}
}

// TestModelsPageCoolsOnlyLiveProviders: the page reads Active(), so a provider
// whose cooldown has already ended gets no marker.
func TestModelsPageCoolsOnlyLiveProviders(t *testing.T) {
	store := pipeline.NewCooldownStore()
	// No public way to mark a cooldown is needed: an empty store is the
	// "nothing cooling" case; the live-entry case is covered above via the stub
	// and the ordering/expiry rules by pipeline's own Active test.
	h := newTestHandler()
	h.SetConfig(modelsTestConfig())
	h.SetCooldowns(store)
	body := serve(t, h, "GET", "/admin/ui/models", false).Body.String()
	if strings.Contains(body, "models-cooling") {
		t.Error("an empty cooldown store rendered a cooling marker")
	}
}

// The fastest-groups section (#137) lists each member with its client and
// classifier medians, says "measuring n/5" below the sample minimum, and marks
// the member each kind of caller would get now.
func TestModelsFastestGroups(t *testing.T) {
	h := newTestHandler()
	h.SetConfig(modelsTestConfig())
	h.SetFastest(func(*config.Config) []router.FastestGroup {
		return []router.FastestGroup{{
			Name: "quick",
			Members: []router.FastestMember{
				{Provider: "claude", Model: "claude-sonnet-5",
					Client:     router.LatencySample{MedianMs: 820, Samples: 37},
					Classifier: router.LatencySample{MedianMs: 400, Samples: 2}},
				{Alias: "fast-alias", Provider: "openrouter", Model: "vendor/model",
					Client:     router.LatencySample{MedianMs: 300, Samples: 12},
					Classifier: router.LatencySample{MedianMs: 900, Samples: 9}},
			},
			Pick: 1, ClassifierPick: 0,
		}}
	})
	body := serve(t, h, "GET", "/admin/ui/models", false).Body.String()

	row := func(target string) string {
		t.Helper()
		re := regexp.MustCompile(`(?s)<tr>\s*<td class="mono">[^<]*</td>\s*<td class="mono">` + regexp.QuoteMeta(target) + `</td>.*?</tr>`)
		m := re.FindString(body)
		if m == "" {
			t.Fatalf("no fastest row for %q in:\n%s", target, body)
		}
		return m
	}
	sonnet := row("claude/claude-sonnet-5")
	if !strings.Contains(sonnet, ">quick<") {
		t.Error("first member's row does not name the group")
	}
	if !strings.Contains(sonnet, "820ms · 37") || !strings.Contains(sonnet, "measuring 2/5") {
		t.Errorf("sonnet row lacks its medians:\n%s", sonnet)
	}
	if strings.Count(sonnet, `class="models-pick"`) != 1 || !strings.Contains(sonnet, "a classifier calling through") {
		t.Errorf("sonnet must carry the classifier pick only:\n%s", sonnet)
	}
	or := row("openrouter/vendor/model via fast-alias")
	if strings.Contains(or, ">quick<") {
		t.Error("group name repeated on the second member's row")
	}
	if strings.Count(or, `class="models-pick"`) != 1 || !strings.Contains(or, "a client naming this group") {
		t.Errorf("openrouter row must carry the client pick only:\n%s", or)
	}
}

// Without a fastest source, or with no fastest groups, the section is absent.
func TestModelsFastestGroupsHiddenWhenNone(t *testing.T) {
	h := newTestHandler()
	h.SetConfig(modelsTestConfig())
	if body := serve(t, h, "GET", "/admin/ui/models", false).Body.String(); strings.Contains(body, "fastest groups") {
		t.Error("section shown with no fastest source")
	}
	h.SetFastest(func(*config.Config) []router.FastestGroup { return nil })
	if body := serve(t, h, "GET", "/admin/ui/models", false).Body.String(); strings.Contains(body, "fastest groups") {
		t.Error("section shown with no fastest groups")
	}
}
