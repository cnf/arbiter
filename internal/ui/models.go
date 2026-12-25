// The Models page: every model declared under a provider, with what the
// catalog says about it (context window, prices) beside what the event store
// recorded for it over a window.
//
// It is keyed on the config, not on the store: a declared model that has
// served nothing still gets its row, which is the point of the page — "what
// have I configured", not "what has been called". Aliases are not listed;
// they resolve to these models at request time.
package ui

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/internal/pipeline"
	"github.com/cnf/arbiter/internal/router"
	"github.com/cnf/arbiter/internal/store"
	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// modelsView is the page's data.
type modelsView struct {
	viewBase
	NoConfig  bool
	SinceRaw  string
	Providers []modelsProvider
	// Total is the use of the budget for all providers together (#14).
	Total []modelsMeter
	// Unmatched counts recorded provider/model pairs in the window that no
	// longer match a declared model (removed from the config, or a failed
	// request recorded under the alias the client named). Said rather than
	// silently dropped, so the totals here are not mistaken for the store's.
	Unmatched int
	// StatsErr is set when the usage query failed: the config half of the
	// page still renders.
	StatsErr string
	// Fastest is every `select: fastest` group and how it ranks now (#137).
	Fastest []fastestGroupView
}

// fastestGroupView is one `select: fastest` group on the Models page. A
// group ranks once per kind of caller that reaches it, so it has one
// ranking for client traffic, one for classifier calls, or both.
type fastestGroupView struct {
	Name     string
	Rankings []fastestRanking
}

// fastestRanking is how a group ranks for one kind of caller: For names it
// ("client", "client, not streamed" or "classifier"), and each member carries
// the one median that caller ranks on.
type fastestRanking struct {
	For     string
	Gets    string // who gets the pick, for the tag's title
	Metric  string // what the median measures, for the cell's title
	Members []fastestMemberView
}

// fastestMemberView is one member: what it resolves to, its median, and
// whether this ranking's caller would get it now.
type fastestMemberView struct {
	Target string // provider/model, with "via <alias>" when it names one
	Median latencyCell
	Pick   bool
}

// latencyCell is one median as shown: the median, the sample count, and
// whether there are enough samples for it to count. Below the minimum the
// member is tried ahead of the measured ones, so it says "measuring".
type latencyCell struct {
	MedianMs int64
	Samples  int64
	Failures int64
	Counts   bool
	// Failing: no successful call and enough failures that the member ranks
	// after the measured ones (#138).
	Failing bool
	Long    bool // over 7 days, for too few samples in 24h (#146)
}

// Text renders the cell: "820ms · 37" when it counts ("820ms · 37 in 7d" when
// it needed the longer window), "measuring 2/5" when
// it doesn't yet, "failing · 4 errors" when it only ever failed.
func (c latencyCell) Text() string {
	switch {
	case c.Counts:
		text := fmtDur(c.MedianMs) + " · " + strconv.FormatInt(c.Samples, 10)
		if c.Long {
			text += " in 7d"
		}
		return text
	case c.Failing:
		return fmt.Sprintf("failing · %d errors", c.Failures)
	}
	return fmt.Sprintf("measuring %d/%d", c.Samples, router.MinLatencySamples)
}

func newLatencyCell(s router.LatencySample) latencyCell {
	return latencyCell{MedianMs: s.MedianMs, Samples: s.Samples, Failures: s.Failures, Long: s.Long,
		Counts: s.State() == router.Measured, Failing: s.State() == router.Failing}
}

// fastestViews turns the router's report into the page's rows, one ranking
// per kind of caller the config lets reach each group (see fastestUses).
func fastestViews(groups []router.FastestGroup, cfg *config.Config) []fastestGroupView {
	clients, classifiers := fastestUses(cfg)
	out := make([]fastestGroupView, 0, len(groups))
	for _, g := range groups {
		gv := fastestGroupView{Name: g.Name}
		ranking := func(forWhat, gets, metric string, pick int, sample func(router.FastestMember) router.LatencySample) {
			rk := fastestRanking{For: forWhat, Gets: gets, Metric: metric}
			for i, m := range g.Members {
				target := m.Provider + "/" + m.Model
				if m.Alias != "" {
					target += " via " + m.Alias
				}
				rk.Members = append(rk.Members, fastestMemberView{Target: target, Median: newLatencyCell(sample(m)), Pick: i == pick})
			}
			gv.Rankings = append(gv.Rankings, rk)
		}
		streamed := func(m router.FastestMember) router.LatencySample { return m.Client }
		nonStreamed := func(m router.FastestMember) router.LatencySample { return m.NonStreamed }
		// A group nothing seems to reach still shows its client ranking:
		// a client can name any non-internal alias, and an empty card would
		// hide what it would pick.
		if clients[g.Name] || !classifiers[g.Name] {
			// Streamed and non-streamed requests rank apart (#146). Only the
			// kinds the members have seen are shown, so a group that never
			// streams does not sit at "measuring 0/5"; streamed when neither.
			hasNonStreamed := anyMeasured(g.Members, nonStreamed)
			if !hasNonStreamed || anyMeasured(g.Members, streamed) {
				ranking("client", "a streamed client request to", "median time to first token of streamed client requests · samples", g.Pick, streamed)
			}
			if hasNonStreamed {
				ranking("client, not streamed", "a non-streamed client request to", "median time at the provider of non-streamed client requests, from sending to the whole reply · samples", g.NonStreamedPick, nonStreamed)
			}
		}
		if classifiers[g.Name] {
			ranking("classifier", "a classifier calling through", "median total latency of successful classifier calls · samples", g.ClassifierPick,
				func(m router.FastestMember) router.LatencySample { return m.Classifier })
		}
		out = append(out, gv)
	}
	return out
}

// anyMeasured reports whether some member has a sample or a failure.
func anyMeasured(members []router.FastestMember, sample func(router.FastestMember) router.LatencySample) bool {
	for _, m := range members {
		if s := sample(m); s.Samples > 0 || s.Failures > 0 {
			return true
		}
	}
	return false
}

// fastestUses reports which aliases client traffic and classifier calls can
// reach, by name. Clients reach every non-internal alias and every alias a
// routing rule targets; classifiers reach the aliases their `alias:` names.
// Either reaches the aliases those name as group members or pinned
// providers, which is how a nested group is ranked for the same caller.
func fastestUses(cfg *config.Config) (clients, classifiers map[string]bool) {
	if cfg == nil {
		return nil, nil
	}
	clients, classifiers = map[string]bool{}, map[string]bool{}
	var walk func(name string, into map[string]bool)
	walk = func(name string, into map[string]bool) {
		a, ok := cfg.Aliases[name]
		if !ok || into[name] {
			return
		}
		into[name] = true
		if _, isAlias := cfg.Aliases[a.Provider]; isAlias {
			walk(a.Provider, into)
		}
		for _, m := range a.Members {
			walk(m.Provider, into)
		}
	}
	for name, a := range cfg.Aliases {
		if !a.Internal {
			walk(name, clients)
		}
	}
	for _, rc := range cfg.Routers {
		rules, _ := rc.Config["rules"].([]interface{})
		for _, raw := range rules {
			m, _ := raw.(map[string]interface{})
			if t, ok := m["target"].(string); ok {
				walk(t, clients)
			}
		}
	}
	for _, cc := range cfg.Classifiers {
		if a, _ := cc.Config["alias"].(string); a != "" {
			walk(a, classifiers)
		}
	}
	return clients, classifiers
}

// modelsProvider is one provider's card.
type modelsProvider struct {
	Name     string
	Type     string
	Endpoint string
	Billing  string
	Timeout  string
	Models   []modelsRow
	// CoolingUntil is the end of this provider's active 429 cooldown (#134),
	// RFC3339 UTC; "" when the provider is not cooling. Shown on the card and
	// carried as data-expires so the page can grey it without a reload.
	CoolingUntil string
	// CoolingLabel is CoolingUntil as a short wall-clock label ("14:40", or
	// "Mon 14:40" when not today); "" when not cooling.
	CoolingLabel string
	// Caps are the budget cap and request limits reached now (#14).
	Caps []modelsCap
	// Meters are how much of each configured cap is used, reached or not.
	Meters []modelsMeter
	// StatusOK is true when the provider was checked and nothing keeps
	// requests away from it, so "fine" is shown and not left to be guessed.
	StatusOK bool
}

// modelsCap is a reached cap: what kind, which one exactly, and when it resets
// in the same two forms as CoolingUntil and CoolingLabel.
type modelsCap struct{ What, Detail, Until, Label string }

// modelsMeter is one cap's use as text. Near marks 80% and up.
type modelsMeter struct {
	Text, Title string
	Near        bool
}

func meterViews(meters []pipeline.CapMeter, now time.Time) []modelsMeter {
	periods := map[string]string{"minute": "in the last minute", "day": "today", "month": "this month"}
	var out []modelsMeter
	for _, m := range meters {
		v := modelsMeter{Near: m.Used >= 0.8*m.Limit}
		if m.Kind == "budget" {
			v.Text = fmtUSD2(m.Used) + " of " + fmtUSD2(m.Limit) + " " + periods[m.Period]
			v.Title = "budget: " + fmtUSD(m.Used) + " spent"
		} else {
			v.Text = fmt.Sprintf("%.0f of %.0f requests %s", m.Used, m.Limit, periods[m.Period])
			v.Title = "request limit, all models"
			if len(m.Models) > 0 {
				names := strings.Join(m.Models, ", ")
				v.Text = names + ": " + v.Text
				v.Title = "request limit, counted together for " + names
			}
		}
		if !m.ResetsAt.IsZero() {
			v.Title += "; resets " + fmtResetTime(m.ResetsAt, now)
		}
		out = append(out, v)
	}
	return out
}

// CapMeters is the use of every configured cap: the total budget first, then
// each provider's by name. It also feeds GET /admin/quota, from here because
// this handler holds the live config across reloads.
func (h *Handler) CapMeters() []pipeline.CapMeter {
	cfg := h.cfg.Load()
	if cfg == nil || h.ledger == nil {
		return nil
	}
	out := h.ledger.BudgetMeters("", cfg.Budget.Caps())
	names := make([]string, 0, len(cfg.Providers))
	for n := range cfg.Providers {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		p := cfg.Providers[n]
		out = append(out, h.ledger.BudgetMeters(n, p.Budget.Caps())...)
		out = append(out, h.ledger.LimitMeters(n, p.RequestLimits())...)
	}
	return out
}

// modelsRow is one declared model.
type modelsRow struct {
	Model string
	// Catalog is nil when the model has no model_catalog row: every catalog
	// column then reads as unknown rather than zero.
	Catalog *config.ModelCatalogEntry
	// Usage is nil when the model recorded nothing in the window (or the
	// store is disabled).
	Usage *store.ModelUsage
	// Classifier is the model's classifier calls in the window (#138), nil
	// when there were none. Shown on its own, never folded into Usage.
	Classifier *store.ModelUsage
	// Embedding marks a model listed under the provider's embeddings (#127),
	// alone or as well as under models.
	Embedding bool
	// Rerank marks a model listed under the provider's rerank (#127).
	Rerank bool
	// Decision marks a model listed under the provider's decisions (#127).
	Decision bool
	// Unpriced marks a model whose recent requests may have cost money that a
	// budget covering its provider cannot see: no reported cost, no catalog row.
	Unpriced bool
}

// ClassifierNote renders the classifier calls tag: "40 classifier calls ·
// avg 262ms", with the error count when any failed. "" when there were none.
func (r modelsRow) ClassifierNote() string {
	c := r.Classifier
	if c == nil || c.Requests == 0 {
		return ""
	}
	note := fmt.Sprintf("%d classifier call", c.Requests)
	if c.Requests != 1 {
		note += "s"
	}
	if c.Errors > 0 {
		note += fmt.Sprintf(" · %d failed", c.Errors)
	}
	return note + " · avg " + fmtDur(c.AvgLatencyMs)
}

// Inputs lists the catalog's input modalities; "—" when unstated, which
// means unknown, not text-only (see config.ModelCatalogEntry).
func (r modelsRow) Inputs() string {
	if r.Catalog == nil || len(r.Catalog.InputModalities) == 0 {
		return "—"
	}
	return strings.Join(r.Catalog.InputModalities, ", ")
}

// CachePrices renders cache read / write prices. An omitted cache price is
// priced at 0 by cost reporting but is unstated, not free, so it reads "—".
func (r modelsRow) CachePrices() string {
	if r.Catalog == nil {
		return "—"
	}
	one := func(v float64) string {
		if v <= 0 {
			return "—"
		}
		return fmtPerMTok(v)
	}
	return one(r.Catalog.CacheReadCostPerMTok) + " / " + one(r.Catalog.CacheWriteCostPerMTok)
}

// CacheHit is the share of input-side tokens read from the prompt cache,
// the same ratio the Overview drawer shows; "—" when nothing cacheable moved.
func (r modelsRow) CacheHit() string {
	if r.Usage == nil {
		return "—"
	}
	cacheable := r.Usage.CacheReadTokens + r.Usage.InputTokens
	if cacheable == 0 {
		return "—"
	}
	return fmtPct(float64(r.Usage.CacheReadTokens) / float64(cacheable))
}

// ModelsHandler handles GET /admin/ui/models. The config half renders even
// with the store disabled, like the config page; only the usage columns need
// a reader.
func (h *Handler) ModelsHandler(w http.ResponseWriter, r *http.Request) {
	view := modelsView{viewBase: h.base(r.Context(), "Models")}
	view.Title = "models"

	since := overviewDefaultWindow
	view.SinceRaw = r.URL.Query().Get("since")
	if view.SinceRaw != "" {
		d, err := time.ParseDuration(view.SinceRaw)
		if err != nil || d <= 0 {
			h.fail(w, r, http.StatusBadRequest,
				`since must be a positive Go duration, e.g. "24h" or "168h"`)
			return
		}
		since = d
	} else {
		view.SinceRaw = defaultSinceChoice
	}

	cfg := h.cfg.Load()
	if cfg == nil {
		view.NoConfig = true
		h.render(w, r, "models", "models-body", view)
		return
	}

	var usage, classifierUsage []store.ModelUsage
	if h.reader != nil {
		u, err := h.reader.ModelUsage(r.Context(), store.WindowFrom(since))
		if err == nil {
			classifierUsage, err = h.reader.ClassifierUsage(r.Context(), store.WindowFrom(since))
		}
		if err != nil {
			h.logger.LogError(r.Context(), "warn", err,
				map[string]interface{}{"phase": "admin_ui_models_usage"})
			view.StatsErr = "reading recorded usage failed: " + err.Error()
		} else {
			usage = u
		}
	}
	cooling := h.coolingProviders()
	view.Providers, view.Unmatched = buildModelsView(cfg, usage, cooling)
	attachClassifierUsage(view.Providers, cfg, classifierUsage)
	h.markStatus(view.Providers, cfg)
	byProvider := map[string][]pipeline.CapMeter{}
	for _, m := range h.CapMeters() {
		byProvider[m.Provider] = append(byProvider[m.Provider], m)
	}
	now := time.Now()
	view.Total = meterViews(byProvider[""], now)
	for i := range view.Providers {
		view.Providers[i].Meters = meterViews(byProvider[view.Providers[i].Name], now)
	}
	markUnpriced(view.Providers, cfg, usage)
	if h.fastest != nil {
		view.Fastest = fastestViews(h.fastest(cfg), cfg)
	}
	h.render(w, r, "models", "models-body", view)
}

// markUnpriced sets Unpriced. It only matters where a budget counts on the
// cost, so without one nothing is marked. Left out: subscriptions (never money
// spent), ollama providers (local), and :free variants.
func markUnpriced(providers []modelsProvider, cfg *config.Config, usage []store.ModelUsage) {
	catalog := map[string]bool{}
	for _, e := range cfg.ModelCatalog {
		catalog[e.Provider+"\x00"+e.Model] = true
	}
	for i := range providers {
		mp := &providers[i]
		p := cfg.Providers[mp.Name]
		capped := p.Budget.Caps() != (types.Budget{}) || cfg.Budget.Caps() != (types.Budget{})
		if !capped || p.Billing == config.BillingSubscription || p.Type == "ollama" {
			continue
		}
		for j := range mp.Models {
			row := &mp.Models[j]
			for _, u := range usage {
				if u.Provider != mp.Name || u.CostUSD > 0 || u.InputTokens+u.OutputTokens == 0 {
					continue
				}
				base, variants, ok := types.ResolveModelVariant(u.Model, func(m string) bool { return m == row.Model })
				if !ok || types.HasVariant(variants, types.FreeVariant) || catalog[mp.Name+"\x00"+base] || catalog[mp.Name+"\x00"+u.Model] {
					continue
				}
				row.Unpriced = true
			}
		}
	}
}

// markStatus fills in each provider's reached caps, and its ok status when
// neither a cooldown nor a cap applies. With no cooldown source nothing was
// checked, so nothing is claimed.
func (h *Handler) markStatus(providers []modelsProvider, cfg *config.Config) {
	now := time.Now()
	for i := range providers {
		mp := &providers[i]
		add := func(what string, e *arbitererrors.LimitError) {
			mp.Caps = append(mp.Caps, modelsCap{What: what, Detail: e.Detail,
				Until: e.Until.UTC().Format(time.RFC3339), Label: fmtResetTime(e.Until, now)})
		}
		if h.ledger != nil {
			p := cfg.Providers[mp.Name]
			if over := h.ledger.Blocked(mp.Name, p.Billing, p.Budget.Caps(), cfg.Budget.Caps()); over != nil {
				add("budget", over)
			}
			for _, over := range h.ledger.LimitsReached(mp.Name, p.RequestLimits()) {
				add("request limit", over)
			}
		}
		mp.StatusOK = h.cooldowns != nil && mp.CoolingUntil == "" && len(mp.Caps) == 0
	}
}

// coolingProviders returns each provider's active cooldown deadline, keyed by
// provider name; nil when no cooldown source is wired.
func (h *Handler) coolingProviders() map[string]time.Time {
	if h.cooldowns == nil {
		return nil
	}
	out := map[string]time.Time{}
	for _, c := range h.cooldowns.Active() {
		out[c.Provider] = c.Until
	}
	return out
}

// buildModelsView lays the declared models out per provider and attaches
// catalog rows and recorded usage to them. Providers sort by name; models
// keep their config order, which is the operator's own ordering (and the
// first one is the provider's default). cooling maps a provider name to the
// end of its active cooldown (#134); nil when none is cooling.
func buildModelsView(cfg *config.Config, usage []store.ModelUsage, cooling map[string]time.Time) ([]modelsProvider, int) {
	// Later catalog rows win: the config loader appends inline rows after
	// the catalog file's, and an inline row replaces the file's.
	catalog := make(map[string]*config.ModelCatalogEntry, len(cfg.ModelCatalog))
	for i := range cfg.ModelCatalog {
		e := &cfg.ModelCatalog[i]
		catalog[e.Provider+"\x00"+e.Model] = e
	}

	names := make([]string, 0, len(cfg.Providers))
	for n := range cfg.Providers {
		names = append(names, n)
	}
	sort.Strings(names)

	byModel, unmatched := foldUsage(cfg, usage)

	out := make([]modelsProvider, 0, len(names))
	for _, n := range names {
		p := cfg.Providers[n]
		mp := modelsProvider{
			Name:     n,
			Type:     p.Type,
			Endpoint: p.Endpoint,
			Billing:  p.Billing,
			Timeout:  p.Timeout,
		}
		if until, ok := cooling[n]; ok {
			mp.CoolingUntil = until.UTC().Format(time.RFC3339)
			mp.CoolingLabel = fmtResetTime(until, time.Now())
		}
		if mp.Billing == "" {
			mp.Billing = "metered"
		}
		if mp.Timeout == "" {
			mp.Timeout = "60s"
		}
		seen := map[string]bool{}
		for _, m := range p.Models {
			if seen[m] {
				continue
			}
			seen[m] = true
			key := n + "\x00" + m
			mp.Models = append(mp.Models, modelsRow{Model: m, Catalog: catalog[key], Usage: byModel[key],
				Embedding: containsString(p.Embeddings, m), Rerank: containsString(p.Rerank, m), Decision: containsString(p.Decisions, m)})
		}
		// Embedding-only models (#127). A model in both lists already has its
		// row above, tagged; usage is per provider/model, so it is one row.
		for _, m := range append(append([]string{}, p.Embeddings...), p.Rerank...) {
			if seen[m] {
				continue
			}
			seen[m] = true
			key := n + "\x00" + m
			mp.Models = append(mp.Models, modelsRow{Model: m, Catalog: catalog[key], Usage: byModel[key],
				Embedding: containsString(p.Embeddings, m), Rerank: containsString(p.Rerank, m), Decision: containsString(p.Decisions, m)})
		}
		// Decision models (#127) not listed anywhere above. A model in
		// several lists (OpenAI's gpt-6-luna is chat and decisions) has one
		// row, carrying every tag: usage is per provider/model.
		for _, m := range p.Decisions {
			if seen[m] {
				continue
			}
			seen[m] = true
			key := n + "\x00" + m
			mp.Models = append(mp.Models, modelsRow{Model: m, Catalog: catalog[key], Usage: byModel[key], Decision: true})
		}
		out = append(out, mp)
	}
	return out, unmatched
}

// foldUsage keys usage by declared provider/model. Usage is recorded under the
// model as sent, variant suffixes included ("vendor/model:free"); it is folded
// into the declared base model it resolves to, the same resolution routing
// uses. unmatched counts the pairs that match no declared model.
func foldUsage(cfg *config.Config, usage []store.ModelUsage) (map[string]*store.ModelUsage, int) {
	byModel := map[string]*store.ModelUsage{}
	unmatched := 0
	for _, u := range usage {
		p, ok := cfg.Providers[u.Provider]
		if !ok {
			unmatched++
			continue
		}
		base, _, ok := types.ResolveModelVariant(u.Model, func(m string) bool {
			return containsString(p.Models, m) || containsString(p.Embeddings, m) || containsString(p.Rerank, m) || containsString(p.Decisions, m)
		})
		if !ok {
			unmatched++
			continue
		}
		key := u.Provider + "\x00" + base
		if acc, seen := byModel[key]; seen {
			mergeUsage(acc, u)
			continue
		}
		cp := u
		cp.Model = base
		byModel[key] = &cp
	}
	return byModel, unmatched
}

// attachClassifierUsage sets each row's Classifier from the classifier calls
// (#138). Pairs matching no declared model are not counted in Unmatched,
// which is about client traffic.
func attachClassifierUsage(providers []modelsProvider, cfg *config.Config, usage []store.ModelUsage) {
	byModel, _ := foldUsage(cfg, usage)
	for i := range providers {
		for j := range providers[i].Models {
			row := &providers[i].Models[j]
			row.Classifier = byModel[providers[i].Name+"\x00"+row.Model]
		}
	}
}

// mergeUsage adds b into a. Averages are weighted by request count; the TTFT
// weighting is approximate (it averages only measured rows, and the count of
// those is not carried), which is close enough for two variants of one model.
func mergeUsage(a *store.ModelUsage, b store.ModelUsage) {
	total := a.Requests + b.Requests
	if total > 0 {
		a.AvgLatencyMs = (a.AvgLatencyMs*a.Requests + b.AvgLatencyMs*b.Requests) / total
		switch {
		case a.AvgTTFTMs == 0:
			a.AvgTTFTMs = b.AvgTTFTMs
		case b.AvgTTFTMs != 0:
			a.AvgTTFTMs = (a.AvgTTFTMs*a.Requests + b.AvgTTFTMs*b.Requests) / total
		}
	}
	a.Requests = total
	a.Errors += b.Errors
	a.InputTokens += b.InputTokens
	a.OutputTokens += b.OutputTokens
	a.CacheReadTokens += b.CacheReadTokens
	a.CacheWriteTokens += b.CacheWriteTokens
	a.CostUSD += b.CostUSD
	a.RealCostUSD += b.RealCostUSD
	if b.LastSeen > a.LastSeen { // RFC3339 UTC, so string order is time order
		a.LastSeen = b.LastSeen
	}
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// configuredModelCount is the nav stat: how many models are declared across
// providers.
func configuredModelCount(cfg *config.Config) int {
	if cfg == nil {
		return 0
	}
	n := 0
	for _, p := range cfg.Providers {
		n += len(p.Models)
		extra := map[string]bool{}
		for _, m := range append(append([]string{}, p.Embeddings...), p.Rerank...) {
			if !containsString(p.Models, m) {
				extra[m] = true
			}
		}
		n += len(extra)
		for _, m := range p.Decisions {
			if !containsString(p.Models, m) && !extra[m] {
				n++
			}
		}
	}
	return n
}

// fmtPerMTok renders a catalog price in $/1M tokens without padding zeros:
// "$3", "$0.075", "$15".
func fmtPerMTok(v float64) string {
	return "$" + strconv.FormatFloat(v, 'f', -1, 64)
}

// fmtTokenLimit renders a context window or output cap: "200k", "1M",
// "131.1k". nil is unknown.
func fmtTokenLimit(n *int) string {
	if n == nil {
		return "—"
	}
	s := fmtTokens(int64(*n))
	s = strings.Replace(s, ".0k", "k", 1)
	return strings.Replace(s, ".0M", "M", 1)
}
