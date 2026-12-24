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
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cnf/arbiter/internal/config"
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
	// Unmatched counts recorded provider/model pairs in the window that no
	// longer match a declared model (removed from the config, or a failed
	// request recorded under the alias the client named). Said rather than
	// silently dropped, so the totals here are not mistaken for the store's.
	Unmatched int
	// StatsErr is set when the usage query failed: the config half of the
	// page still renders.
	StatsErr string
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
	// StatusOK is true when the provider was checked and nothing keeps
	// requests away from it, so "fine" is shown and not left to be guessed.
	StatusOK bool
}

// modelsCap is a reached cap: what kind, which one exactly, and when it resets
// in the same two forms as CoolingUntil and CoolingLabel.
type modelsCap struct{ What, Detail, Until, Label string }

// modelsRow is one declared model.
type modelsRow struct {
	Model string
	// Catalog is nil when the model has no model_catalog row: every catalog
	// column then reads as unknown rather than zero.
	Catalog *config.ModelCatalogEntry
	// Usage is nil when the model recorded nothing in the window (or the
	// store is disabled).
	Usage *store.ModelUsage
	// Embedding marks a model listed under the provider's embeddings (#127),
	// alone or as well as under models.
	Embedding bool
	// Rerank marks a model listed under the provider's rerank (#127).
	Rerank bool
	// Decision marks a model listed under the provider's decisions (#127).
	Decision bool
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

	var usage []store.ModelUsage
	if h.reader != nil {
		u, err := h.reader.ModelUsage(r.Context(), store.WindowFrom(since))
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
	h.markStatus(view.Providers, cfg)
	h.render(w, r, "models", "models-body", view)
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

	// Usage is recorded under the model as sent, variant suffixes included
	// ("vendor/model:free"); it is folded into the declared base model it
	// resolves to, the same resolution routing uses.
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
