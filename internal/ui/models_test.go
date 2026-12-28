package ui

import (
	"os"
	"regexp"
	"strconv"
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
	for _, want := range []string{"200k", "64k", "text, image", "2.0s", "¤0.25"} {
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
	// Without a catalog row, only a metered model ranks last (#155).
	if !strings.Contains(idle, "counts as free in cheapest groups") || strings.Contains(idle, "ranks last") {
		t.Errorf("uncatalogued subscription model should be described as free:\n%s", idle)
	}

	variant := rowFor(t, body, "vendor/model")
	if !strings.Contains(variant, "500ms") {
		t.Errorf("suffixed traffic not folded into its base model:\n%s", variant)
	}
	if !strings.Contains(variant, "ranks last in cheapest groups") {
		t.Errorf("uncatalogued metered model should be described as ranking last:\n%s", variant)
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

// Under a subscription the list price is not paid, so both price columns say
// "¤ / ¤", the virtual cost sign, and why (#160). The same catalog row on a
// metered provider shows it.
func TestModelsPageSubscriptionPrices(t *testing.T) {
	const why = "covered by the plan"
	prices := []string{"$3 / $15", "$0.3 / —"}
	row := func(billing string) string {
		cfg := modelsTestConfig()
		p := cfg.Providers["claude"]
		p.Billing = billing
		cfg.Providers["claude"] = p
		h := newTestHandler()
		h.SetConfig(cfg)
		return rowFor(t, serve(t, h, "GET", "/admin/ui/models", false).Body.String(), "claude-sonnet-5")
	}

	plan := row("subscription")
	if n := strings.Count(plan, why+`; the list price is only used for virtual cost">¤ / ¤</td>`); n != 2 {
		t.Errorf("%d price cells show ¤ and explain the plan, want 2:\n%s", n, plan)
	}
	for _, want := range []string{"200k", "64k", "text, image"} {
		if !strings.Contains(plan, want) {
			t.Errorf("subscription row lost %q:\n%s", want, plan)
		}
	}
	metered := row("")
	if strings.Contains(metered, why) || strings.Contains(metered, "¤") {
		t.Errorf("metered row says it is covered by a plan:\n%s", metered)
	}
	for _, price := range prices {
		if strings.Contains(plan, price) {
			t.Errorf("subscription row shows the list price %q:\n%s", price, plan)
		}
		if !strings.Contains(metered, price) {
			t.Errorf("metered row lacks %q:\n%s", price, metered)
		}
	}
}

// Columns line up from card to card only while every row of every table fills
// the same set of columns, the fastest groups card included.
func TestModelsPageTablesShareColumns(t *testing.T) {
	now := time.Now().UTC()
	h, _ := newSeededHandler(t, store.Event{TraceID: "a", Ts: now, Format: "anthropic", Provider: "claude", Model: "claude-sonnet-5",
		RoutingRationale: "r", StatusCode: 200, LatencyMs: 2000})
	h.SetConfig(modelsTestConfig())
	h.SetFastest(func(*config.Config) []router.FastestGroup {
		some := router.LatencySample{MedianMs: 700, Samples: 9}
		return []router.FastestGroup{
			{Name: "streams", Members: []router.FastestMember{{Provider: "claude", Model: "claude-sonnet-5", TTFT: some}}},
			{Name: "whole", Members: []router.FastestMember{{Provider: "claude", Model: "claude-sonnet-5", WholeReply: some}}},
		}
	})
	body := serve(t, h, "GET", "/admin/ui/models", false).Body.String()

	tables := regexp.MustCompile(`(?s)<table class="models-table models-list">.*?</table>`).FindAllString(body, -1)
	if len(tables) != 3 || strings.Count(body, "<table") != 3 {
		t.Fatalf("%d of %d tables share the columns, want all 3", len(tables), strings.Count(body, "<table"))
	}
	cell := regexp.MustCompile(`<t[hd][ >][^>]*`)
	span := regexp.MustCompile(`colspan="(\d+)"`)
	for _, table := range tables {
		cols := strings.Count(table, "<col>")
		if cols != 14 {
			t.Errorf("table has %d columns, want 14", cols)
		}
		for _, tr := range regexp.MustCompile(`(?s)<tr.*?</tr>`).FindAllString(table, -1) {
			filled := 0
			for _, c := range cell.FindAllString(tr, -1) {
				n := 1
				if m := span.FindStringSubmatch(c); m != nil {
					n, _ = strconv.Atoi(m[1])
				}
				filled += n
			}
			if filled != cols {
				t.Errorf("row fills %d of %d columns:\n%s", filled, cols, tr)
			}
		}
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
	start := strings.Index(body, `<h2>`+provider+`</h2>`)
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

// The fastest-groups card has one row per member, with a TTFT and a latency
// column, each with its own pick. A column the group has no use for is blank:
// reported live as rows stuck at "measuring 0/5" for calls that never come.
func TestModelsFastestColumns(t *testing.T) {
	cfg := modelsTestConfig()
	cfg.Aliases = map[string]config.AliasConfig{
		"chat":      {Type: "group", Select: "fastest"},
		"decisions": {Type: "group", Select: "fastest"},
		"judge":     {Type: "group", Select: "fastest", Internal: true},
		"both":      {Type: "group", Select: "fastest"},
	}
	cfg.Classifiers = []config.ClassifierConfig{
		{Name: "d", Type: "decisions", Config: map[string]interface{}{"alias": "decisions"}},
		{Name: "j", Type: "llm", Config: map[string]interface{}{"alias": "judge"}},
		{Name: "b", Type: "llm", Config: map[string]interface{}{"alias": "both"}},
	}
	some := router.LatencySample{MedianMs: 700, Samples: 9}
	failed := router.LatencySample{Failures: 1}
	const blank, empty, full = "-", "measuring 0/5", "700ms · 9"
	for _, c := range []struct {
		name, group  string
		ttft, whole  router.LatencySample
		wantT, wantL string
	}{
		{"no data", "chat", router.LatencySample{}, router.LatencySample{}, empty, empty},
		{"streamed only", "chat", some, router.LatencySample{}, full, blank},
		{"never streams", "chat", router.LatencySample{}, some, blank, full},
		{"both kinds", "chat", some, some, full, full},
		{"failures are data", "chat", router.LatencySample{}, failed, blank, empty},
		// gpt-6-luna is both a chat and a decision model.
		{"decisions, member also streams", "decisions", some, some, blank, full},
		{"decisions, no data", "decisions", router.LatencySample{}, router.LatencySample{}, blank, empty},
		{"only a classifier, member also streams", "judge", some, router.LatencySample{}, blank, empty},
		{"llm classifier and clients", "both", some, router.LatencySample{}, full, empty},
	} {
		m := router.FastestMember{Provider: "claude", Model: "claude-sonnet-5", TTFT: c.ttft, WholeReply: c.whole}
		row := fastestViews([]router.FastestGroup{{Name: c.group, Members: []router.FastestMember{m}}}, cfg)[0].Members[0]
		text := func(cell *latencyCell) string {
			if cell == nil {
				return blank
			}
			return cell.Text()
		}
		if text(row.TTFT) != c.wantT || text(row.Latency) != c.wantL {
			t.Errorf("%s: TTFT %q, latency %q; want %q, %q", c.name, text(row.TTFT), text(row.Latency), c.wantT, c.wantL)
		}
	}

	h := newTestHandler()
	h.SetConfig(cfg)
	h.SetFastest(func(*config.Config) []router.FastestGroup {
		members := []router.FastestMember{
			{Provider: "claude", Model: "claude-sonnet-5",
				TTFT:       router.LatencySample{MedianMs: 820, Samples: 37},
				WholeReply: router.LatencySample{MedianMs: 1200, Samples: 6}},
			{Alias: "fast-alias", Provider: "openrouter", Model: "vendor/model",
				TTFT:       router.LatencySample{MedianMs: 300, Samples: 12},
				WholeReply: router.LatencySample{MedianMs: 1900, Samples: 9}},
		}
		return []router.FastestGroup{
			{Name: "chat", Members: members, TTFTPick: 1, WholeReplyPick: 0},
			{Name: "decisions", Members: members[:1]},
		}
	})
	body := serve(t, h, "GET", "/admin/ui/models", false).Body.String()
	card := body[strings.Index(body, "models-fastest"):]
	card = card[:strings.Index(card, "</table>")]
	var got []string
	for _, tr := range regexp.MustCompile(`(?s)<tr>(.*?)</tr>`).FindAllStringSubmatch(card, -1)[1:] {
		var cells []string
		for _, td := range regexp.MustCompile(`(?s)<td[^>]*>(.*?)</td>`).FindAllStringSubmatch(tr[1], -1) {
			cells = append(cells, strings.TrimSpace(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(td[1], "")))
		}
		got = append(got, strings.Join(cells, " | "))
	}
	want := []string{
		"chat | claude/claude-sonnet-5 | 820ms · 37 | 1.2s · 6 pick",
		" | openrouter/vendor/model via fast-alias | 300ms · 12 pick | 1.9s · 9",
		"decisions | claude/claude-sonnet-5 | — | 1.2s · 6 pick",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A model only a classifier uses reads "no requests" no more (#138): its row
// carries its classifier calls as their own tag, while the client columns stay
// client-only. Reported live as jev-latest showing no traffic with 40 calls.
func TestModelsShowsClassifierCalls(t *testing.T) {
	now := time.Now().UTC()
	ev := func(model string, status int, latency int64) store.Event {
		return store.Event{TraceID: "c", Ts: now, Format: "openai", Kind: "classifier", Provider: "openrouter", Model: model,
			RoutingRationale: "r", StatusCode: status, LatencyMs: latency}
	}
	h, _ := newSeededHandler(t,
		ev("vendor/model", 200, 200), ev("vendor/model", 200, 300), ev("vendor/model", 503, 100),
		// A client request on another model: its row keeps its client figures
		// and gets no classifier tag.
		store.Event{TraceID: "a", Ts: now, Format: "anthropic", Provider: "claude", Model: "claude-sonnet-5",
			RoutingRationale: "r", StatusCode: 200, LatencyMs: 2000},
	)
	h.SetConfig(modelsTestConfig())
	body := serve(t, h, "GET", "/admin/ui/models", false).Body.String()

	row := rowFor(t, body, "vendor/model")
	if !strings.Contains(row, "3 classifier calls · 1 failed · avg 200ms") {
		t.Errorf("classifier-only row lacks its classifier tag:\n%s", row)
	}
	if !strings.Contains(row, "no client requests in this window") || strings.Contains(row, `class="idle"`) {
		t.Errorf("classifier-only row must say no CLIENT requests and not be greyed as idle:\n%s", row)
	}
	if sonnet := rowFor(t, body, "claude-sonnet-5"); strings.Contains(sonnet, "classifier call") {
		t.Errorf("client row got a classifier tag:\n%s", sonnet)
	}
	if idle := rowFor(t, body, "claude-idle"); !strings.Contains(idle, "no requests in this window") {
		t.Errorf("an untouched model must still read no requests:\n%s", idle)
	}
}

// A member that only failed reads "failing · n errors" (#138), not
// "measuring 0/5", so it is clear why it is not picked.
func TestModelsFastestFailingCell(t *testing.T) {
	cfg := modelsTestConfig()
	cfg.Aliases = map[string]config.AliasConfig{"chat": {Type: "group", Select: "fastest"}}
	h := newTestHandler()
	h.SetConfig(cfg)
	h.SetFastest(func(*config.Config) []router.FastestGroup {
		return []router.FastestGroup{{Name: "chat", Members: []router.FastestMember{
			{Provider: "claude", Model: "claude-sonnet-5", TTFT: router.LatencySample{Failures: 4}},
			{Provider: "openrouter", Model: "vendor/model", TTFT: router.LatencySample{Failures: 2}},
		}, TTFTPick: 1}}
	})
	body := serve(t, h, "GET", "/admin/ui/models", false).Body.String()
	if !regexp.MustCompile(`class="num models-failing"[^>]*>failing · 4 errors<`).MatchString(body) {
		t.Error("failing member does not read \"failing · 4 errors\" with the failing class")
	}
	if !strings.Contains(body, "measuring 0/5") {
		t.Error("a member with too few failures must still read measuring")
	}
}

// A member left out for its quota says so on its own row, with the window in
// the tooltip (#157); the others do not.
func TestModelsFastestOverQuota(t *testing.T) {
	h := newTestHandler()
	h.SetConfig(modelsTestConfig())
	h.SetFastest(func(*config.Config) []router.FastestGroup {
		return []router.FastestGroup{{Name: "chat", Members: []router.FastestMember{
			{Provider: "claude", Model: "claude-sonnet-5", OverQuota: "claude/claude-sonnet-5 5h 93% used"},
			{Provider: "openrouter", Model: "vendor/model"},
		}, TTFTPick: 1, WholeReplyPick: 1}}
	})
	body := serve(t, h, "GET", "/admin/ui/models", false).Body.String()
	if !regexp.MustCompile(`claude/claude-sonnet-5 <span class="models-overquota" title="claude/claude-sonnet-5 5h 93% used:[^"]*">over quota limit</span></td>`).MatchString(body) {
		t.Error("the member over its quota is not marked on its row")
	}
	if n := strings.Count(body, "models-overquota"); n != 1 {
		t.Errorf("%d members marked, want 1", n)
	}
}

// Every .models-table row is tinted under the pointer, as on the session
// overview's list cards, and the error colour survives the hover.
func TestModelsTableRowHover(t *testing.T) {
	css, err := assets.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	s := string(css)
	hover := strings.Index(s, ".models-table tbody tr:hover td {")
	bad := strings.Index(s, ".models-table tbody tr:hover td.bad { color: var(--err); }")
	base := strings.Index(s, ".models-table td.bad {")
	if hover < 0 || bad < 0 {
		t.Fatal("models-table row hover rules missing")
	}
	if hover < base || bad < hover {
		t.Error("hover rules must follow the td colour rules, with the error colour re-asserted last")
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

// A median that needed the 7-day window says so (#146).
func TestLatencyCellLongWindow(t *testing.T) {
	if got := newLatencyCell(router.LatencySample{MedianMs: 700, Samples: 9, Long: true}).Text(); got != "700ms · 9 in 7d" {
		t.Errorf("got %q", got)
	}
}

// A latest alias the catalog knows a newer model for gets a line saying what
// to do about it; one that is up to date gets none.
func TestModelsPageNewerModelNotice(t *testing.T) {
	cfg := func(models ...string) *config.Config {
		c := modelsTestConfig()
		p := c.Providers["claude"]
		p.Models = models
		c.Providers["claude"] = p
		// As config.Load leaves a type: latest alias.
		c.Aliases["opus"] = config.AliasConfig{Type: "pinned", Provider: "claude", Model: models[0], Match: "claude-opus-*"}
		c.ModelCatalog = []config.ModelCatalogEntry{
			{Provider: "claude", Model: "claude-opus-5-5", ReleaseDate: "2026-09-22"},
			{Provider: "claude", Model: "claude-opus-5-6", ReleaseDate: "2026-12-21"},
		}
		return c
	}
	h, _ := newSeededHandler(t)

	h.SetConfig(cfg("claude-opus-5-5", "claude-opus-5-6"))
	body := serve(t, h, "GET", "/admin/ui/models", false).Body.String()
	for _, want := range []string{"alias <b>opus</b> uses claude / claude-opus-5-5", "<b>claude-opus-5-6</b> (2026-12-21)", "move it above claude-opus-5-5"} {
		if !strings.Contains(body, want) {
			t.Errorf("notice lacks %q", want)
		}
	}

	h.SetConfig(cfg("claude-opus-5-6", "claude-opus-5-5"))
	if body := serve(t, h, "GET", "/admin/ui/models", false).Body.String(); strings.Contains(body, "models-newer") {
		t.Error("an alias on the newest model has a notice")
	}
}

// A newer model the provider does not list gets "add", not "move". Loaded from
// files, since only config.Load keeps catalog rows for undeclared models.
func TestModelsPageNewerModelNotListed(t *testing.T) {
	catalog := t.TempDir() + "/catalog.yaml"
	if err := os.WriteFile(catalog, []byte(`model_catalog:
  - { provider: claude, model: claude-opus-5-5, release_date: 2026-09-22 }
  - { provider: claude, model: claude-opus-5-6, release_date: 2026-12-21 }
`), 0o600); err != nil {
		t.Fatal(err)
	}
	h, _ := newSeededHandler(t)
	h.SetConfig(loadFlowConfig(t, `
version: "1.0"
providers:
  claude: { type: anthropic, endpoint: "https://example.com", models: ["claude-opus-5-5"] }
aliases:
  opus: { type: latest, provider: claude, match: "claude-opus-*" }
routers:
  - { name: main, type: simple, config: { default_provider: claude } }
model_catalog_file: "`+catalog+`"
`))
	body := serve(t, h, "GET", "/admin/ui/models", false).Body.String()
	if want := "<b>claude-opus-5-6</b> (2026-12-21) is newer: add it above claude-opus-5-5"; !strings.Contains(body, want) {
		t.Errorf("notice lacks %q", want)
	}
}
