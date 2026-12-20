package main

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/cnf/arbiter/internal/config"
)

// litellmEntry is the subset of a row in LiteLLM's
// model_prices_and_context_window.json that this converter consumes. The list
// is keyed by model name and rows carry many more fields than these; unknown
// ones are ignored.
//
// Capability fields are POINTERS on purpose. The upstream list omits a flag it
// has no information about, and for the majority of its chat models that is the
// case (vision support is recorded on under half). A plain bool would collapse
// "no information" into "no", which is a confidently wrong answer — so the
// pointer is what lets the converter emit nothing at all rather than a false.
type litellmEntry struct {
	InputCostPerToken  float64 `json:"input_cost_per_token"`
	OutputCostPerToken float64 `json:"output_cost_per_token"`
	// InputCostPerQuery is a per-request price (rerank on Cohere, Bedrock,
	// Vertex, Azure), already in USD per query: no scaling.
	InputCostPerQuery float64 `json:"input_cost_per_query"`
	LitellmProvider   string  `json:"litellm_provider"`
	Mode              string  `json:"mode"`

	// CacheReadInputTokenCost / CacheCreationInputTokenCost are LiteLLM's own
	// field names (see docs.litellm.ai/docs/proxy/custom_pricing) for a
	// cache-hit read and a cache-creation write respectively, in the same
	// USD-per-token unit as the two costs above. Absent (0) means the
	// upstream states no cache pricing for this model.
	CacheReadInputTokenCost     float64 `json:"cache_read_input_token_cost"`
	CacheCreationInputTokenCost float64 `json:"cache_creation_input_token_cost"`

	SupportsVision            *bool `json:"supports_vision"`
	SupportsImageInput        *bool `json:"supports_image_input"`
	SupportsPDFInput          *bool `json:"supports_pdf_input"`
	SupportsFunctionCalling   *bool `json:"supports_function_calling"`
	SupportsReasoning         *bool `json:"supports_reasoning"`
	SupportsPromptCaching     *bool `json:"supports_prompt_caching"`
	SupportsAudioInput        *bool `json:"supports_audio_input"`
	SupportsComputerUse       *bool `json:"supports_computer_use"`
	SupportsParallelToolCalls *bool `json:"supports_parallel_function_calling"`

	// Token limits are json.Number, not int, because the upstream list carries
	// some as floats (xai's grok entries say 2000000.0). A typed int makes the
	// WHOLE entry undecodable, so the model is dropped entirely — losing its
	// cost and capabilities along with the limit, and reported only as an
	// "undecodable entry" that reads like upstream corruption rather than a
	// field-type mismatch on our side.
	MaxInputTokens  json.Number `json:"max_input_tokens"`
	MaxOutputTokens json.Number `json:"max_output_tokens"`
}

// providerMap says how one Arbiter provider's models are found in the LiteLLM
// list: which litellm_provider they're filed under, and the namespace prefix
// (if any) LiteLLM keys them with. There is deliberately no per-model list —
// every chat-mode entry under LitellmProvider becomes a catalog row. Rows for
// models the operator hasn't declared in arbiter.yaml are simply unused
// (config.go treats a generated-file row naming an undeclared model as inert,
// not a config error) — see the "catalog is a superset" note in README.md.
type providerMap struct {
	// Source names which entry in the mapping file's sources: list this
	// provider's models come from, by its name: or by its path. Required
	// whenever sources: lists more than one entry — a provider's models come
	// from exactly one source, so which one it is must be written down rather
	// than guessed from whatever happens to contain a matching key (that guess
	// is how a provider silently bound to the wrong file). With a single
	// source the field is optional and defaults to that one.
	Source string `yaml:"source,omitempty"`
	// Provider is the provider key this provider's models are filed under in
	// the source it names (litellm_provider in a litellm file, the provider
	// slug in models.dev api.json). One field, because the source is named per
	// provider — the per-kind override fields are unnecessary once the file is
	// written down: a mapping that needs two slugs just has two provider
	// entries, each with its own source.
	Provider string `yaml:"provider,omitempty"`
	// KeyPrefix strips a namespacing prefix LiteLLM puts on the *input* key
	// (e.g. "openrouter/anthropic/claude-3.5-sonnet" -> "anthropic/claude-3.5-sonnet").
	KeyPrefix string `yaml:"key_prefix,omitempty"`
	// Namespace prepends a prefix to the *emitted* model name. The two are
	// separate axes because they fix opposite mismatches: a provider whose
	// litellm keys are longer than the declared names needs KeyPrefix, while one
	// whose litellm keys are bare but declared namespaced needs Namespace.
	//
	// Arbiter joins a catalog row to a declared model on the exact string, so a
	// provider that serves its models under a namespace (an omniroute-style
	// prefixing proxy, or a self-hosted proxy fronting another vendor's API) must
	// have that namespace on the emitted row or nothing ever matches.
	//
	// Applied after KeyPrefix, so the two compose: strip the input prefix, then
	// add the output one.
	Namespace string `yaml:"namespace,omitempty"`
	// Match adds rows for a provider's declared models that the source carries
	// under another key — either a different name inside the same provider
	// section (OpenRouter's "mongodb/voyage-4-lite" is Voyage's
	// "voyage/voyage-4-lite"), a row in another provider's section of the same
	// source, or a forwarding name that points at one concrete version
	// ("~google/gemini-hydrogen-latest" -> "google/gemini-4-hydrogen").
	//
	// Keys are emitted model names (after key_prefix/namespace), values are the
	// source row's key; the row is copied and emitted under the key, with the
	// same latency lookup as any other row. A match whose target has no row is
	// reported as a skip, never guessed at — an unmatched declared model stays
	// an ordinary coverage miss. A row already emitted for the target name wins:
	// a match never replaces an exact row.
	Match        map[string]string `yaml:"match,omitempty"`
	LatencyMsP50 int               `yaml:"latency_ms_p50,omitempty"`
}

// mapping is the converter's input file. Latency is not in LiteLLM's list, so
// it is supplied here: per model under latency_ms_p50 (keyed "provider/model",
// using the *emitted* model name — i.e. after KeyPrefix is stripped) or as a
// per-provider default.
//
// Manual names the declared models that are expected to have NO upstream data.
// They are reported in the coverage summary but do not count as failures — see
// reportCoverage. This is what keeps a strict gate meaningful: a model the
// operator knows is unmatchable (their own preset, a model from a source not yet
// wired up) would otherwise fail every run, and a gate that always fails is one
// nobody reads.
type mapping struct {
	// Sources lists the upstream files to read. Each provider names the one
	// source its models come from (see providerMap.Source); with a single entry
	// that name may be left out. A sources: entry may carry a name: to be
	// referred to by, so a provider can say `source: md` instead of repeating a
	// long URL. Paths resolve relative to the mapping file's own directory (like
	// model_catalog_file: in Arbiter's config), so a mapping sitting next to its
	// downloads can name them plainly.
	Sources      []sourceSpec           `yaml:"sources,omitempty"`
	Providers    map[string]providerMap `yaml:"providers"`
	LatencyMsP50 map[string]int         `yaml:"latency_ms_p50,omitempty"`
	Manual       []string               `yaml:"manual,omitempty"`
}

// catalogOut is the emitted document. It reuses config.ModelCatalogEntry so the
// generated shape cannot drift from what the config loader parses.
type catalogOut struct {
	ModelCatalog []config.ModelCatalogEntry `yaml:"model_catalog"`
}

// sampleSpecKey is LiteLLM's schema-documentation pseudo-entry. It is not a
// model and its values are prose, so it is never a catalog row.
const sampleSpecKey = "sample_spec"

// parseLitellm decodes the price list into the fields we consume. Rows are
// decoded one at a time (rather than all at once) so a single malformed entry
// is reported and skipped instead of failing the whole file.
func parseLitellm(r io.Reader) (map[string]litellmEntry, []string, error) {
	var raw map[string]json.RawMessage
	if err := json.NewDecoder(r).Decode(&raw); err != nil {
		return nil, nil, fmt.Errorf("parse litellm price list: %w", err)
	}

	entries := make(map[string]litellmEntry, len(raw))
	var skips []string
	for key, msg := range raw {
		if key == sampleSpecKey {
			continue
		}
		var e litellmEntry
		if err := json.Unmarshal(msg, &e); err != nil {
			skips = append(skips, fmt.Sprintf("%s: undecodable entry (%v)", key, err))
			continue
		}
		entries[key] = e
	}
	sort.Strings(skips)
	return entries, skips, nil
}

// perMTok converts a LiteLLM USD-per-token figure to USD per million tokens,
// the catalog's unit. The result is rounded because scaling a small binary
// float up by 1e6 reintroduces representation error (3e-06 * 1e6 lands on
// 3.0000000000000004), which would otherwise be emitted verbatim.
func perMTok(perToken float64) float64 {
	return math.Round(perToken*1e6*1e10) / 1e10
}

// inputModalities normalizes LiteLLM's per-capability booleans into one
// modality list. Several upstream flags mean the same thing to a client
// ("supports_vision" and "supports_image_input" both mean it takes an image),
// and collapsing them here is what keeps the internal vocabulary ours — a
// second upstream source can then be added without touching any consumer.
//
// Returns nil when the upstream says nothing about any of them, which is the
// signal to emit no field at all. Text is not inferred: a row with no modality
// information is unknown, not text-only, and guessing "text" for it would put a
// confident claim behind an absence of data.
func inputModalities(e litellmEntry) []string {
	var out []string
	if truthy(e.SupportsVision) || truthy(e.SupportsImageInput) {
		out = append(out, "image")
	}
	if truthy(e.SupportsPDFInput) {
		out = append(out, "file")
	}
	// Only meaningful once something else was stated: seeing an explicit
	// capability flag means the row describes this model, so text support is
	// implied alongside it.
	if len(out) > 0 {
		out = append([]string{"text"}, out...)
	}
	return out
}

// extraMetadata collects the capabilities that have no typed field yet but are
// worth carrying. Same absence rule as the modalities: nothing is emitted for a
// flag the upstream does not state.
//
// These ride in the free-form metadata map rather than becoming fields of their
// own, because nothing in Arbiter reads them — they exist for a client to see.
// Promoting one to a typed field is the move when something starts branching on
// it.
func extraMetadata(e litellmEntry) map[string]interface{} {
	m := make(map[string]interface{})
	for key, v := range map[string]*bool{
		"function_calling":    e.SupportsFunctionCalling,
		"reasoning":           e.SupportsReasoning,
		"prompt_caching":      e.SupportsPromptCaching,
		"audio_input":         e.SupportsAudioInput,
		"computer_use":        e.SupportsComputerUse,
		"parallel_tool_calls": e.SupportsParallelToolCalls,
	} {
		if v != nil {
			m[key] = *v
		}
	}
	if len(m) == 0 {
		return nil
	}
	return m
}

// tokenLimit converts a json.Number limit into the *int the catalog carries,
// returning nil when the upstream said nothing.
//
// It accepts both spellings the upstream uses — "2000000" and "2000000.0" are
// the same limit, and the float form is common enough that rejecting it silently
// loses data. A genuinely fractional value is treated as absent rather than
// rounded: a token limit is not an estimate, and inventing one would put a wrong
// figure behind a client-visible field.
func tokenLimit(n json.Number) *int {
	if n == "" {
		return nil
	}
	if v, err := n.Int64(); err == nil {
		i := int(v)
		return &i
	}
	f, err := n.Float64()
	if err != nil || f != math.Trunc(f) {
		return nil
	}
	i := int(f)
	return &i
}

// truthy reports whether an optional bool is present and true. A nil pointer
// (the upstream said nothing) is not true, and must not be confused with an
// explicit false — see inputModalities.
func truthy(b *bool) bool { return b != nil && *b }

// latencyOverride resolves the per-model latency for one emitted model, keyed
// "provider/model" in the mapping file.
//
// It accepts both spellings of the model name, which matters only when the
// provider sets a namespace. Without that, a namespace would make the lookup key
// "claude" + "/" + "claude/claude-sonnet-5" — a doubled prefix that matches
// nothing, silently orphaning every override. Namespace and latency keys are
// written independently in the mapping file, so neither shape can be assumed.
//
// The namespaced form is tried first: when a namespace is set, the emitted name
// is the namespace-qualified one, so a key written as "claude/claude-sonnet-5"
// is the intuitive spelling and should win if both happen to be present.
func (m mapping) latencyOverride(provider, model string) (int, bool) {
	if v, ok := m.LatencyMsP50[provider+"/"+model]; ok {
		return v, true
	}
	// Also try with the provider's own namespace stripped back off, so a key
	// written against the bare litellm name keeps working.
	for _, pm := range m.Providers {
		if pm.Namespace == "" || !strings.HasPrefix(model, pm.Namespace) {
			continue
		}
		if v, ok := m.LatencyMsP50[provider+"/"+strings.TrimPrefix(model, pm.Namespace)]; ok {
			return v, true
		}
	}
	return 0, false
}

// providerKeyFor resolves which provider key applies for a source of the given
// kind, and whether that kind needs one at all. kindModelsDev (the flat
// aggregator shape) has no provider dimension at all, so it never needs a key
// — see buildCatalog's flat handling; every other kind reads Provider.
//
// key=="" with needsKey==true means this kind requires a key and the mapping
// supplied none — the caller's signal to skip with a clear reason rather than
// silently matching nothing.
func (pm providerMap) providerKeyFor(kind sourceKind) (key string, needsKey bool) {
	if kind == kindModelsDev {
		return "", false
	}
	return pm.Provider, true
}

// binding records which source a provider's models were read from — the fact
// that used to be invisible, and the single most useful line when a provider
// matches fewer models than expected.
type binding struct {
	Provider string
	Source   string
	Kind     sourceKind
	// Key is the provider key matched inside the source (empty for the flat
	// source kind, which has no provider dimension).
	Key string
	// Rows is how many catalog rows the provider emitted from this source.
	Rows int
	// Skipped is why a provider bound to a source but emitted no rows (empty
	// when it emitted some).
	Skipped string
}

// String renders the binding for stderr: one line per provider, e.g.
//
//	openrouter <- md (modelsdev-api, provider openrouter, 430 rows)
//	omni <- flat.json (modelsdev-models, 408 rows)
func (b binding) String() string {
	var parts []string
	parts = append(parts, string(b.Kind))
	if b.Key != "" {
		parts = append(parts, "provider "+b.Key)
	}
	parts = append(parts, fmt.Sprintf("%d rows", b.Rows))
	s := fmt.Sprintf("%s <- %s (%s)", b.Provider, b.Source, strings.Join(parts, ", "))
	if b.Skipped != "" {
		s += " — " + b.Skipped
	}
	return s
}

// buildCatalog emits one catalog row per model in the source a provider names,
// for every name in providerNames — in that order, so the caller controls
// determinism (main.go sorts it). A name with no mapping entry, or whose
// source matched nothing, is skipped with a reason rather than silently
// producing zero rows for it.
//
// One source per provider: a provider reads exactly the source its source:
// names (the only entry when sources: lists one), so there is no cross-source
// merge and no precedence rule beyond "the source you named". Which source
// each provider bound to is returned as a binding and printed on every run —
// a provider taking the wrong file is otherwise silent.
//
// There is no per-model allow-list: pulling everything under a provider key is
// what removes the old mapping file's maintenance burden (keeping a model list
// in sync with arbiter.yaml by hand). An emitted row for a model the operator
// hasn't declared is simply unused — see README.md's "Model pricing catalog"
// section.
//
// sources is the loaded form of the mapping file's sources: list, keyed by each
// entry's key() (its name:, else its path). A provider's source: names one of
// them.
func buildCatalog(sources map[string][]modelRow, sourceOrder []string, kinds map[string]sourceKind, m mapping, providerNames []string) ([]config.ModelCatalogEntry, []string, []binding) {
	var out []config.ModelCatalogEntry
	var skips []string
	var bindings []binding

	for _, p := range providerNames {
		pm, ok := m.Providers[p]
		if !ok {
			skips = append(skips, fmt.Sprintf("%s: no mapping entry (add it under providers: in the mapping file)", p))
			continue
		}

		sourceKey, err := resolveSource(pm, sourceOrder)
		if err != nil {
			skips = append(skips, fmt.Sprintf("%s: %v", p, err))
			continue
		}
		rows := sources[sourceKey]

		// Which provider key in the source this provider's models are filed
		// under. The kinds name it differently, so the mapping says which — a
		// single field would make a litellm value silently match nothing in a
		// models.dev source. providerKeyFor also accepts the common-case
		// provider: field, falling back to it when no kind-specific override
		// is set.
		//
		// The flat modelsdev-models shape has NO provider dimension at all: its
		// keys are already "<vendor>/<model>", which is exactly how a prefixing
		// aggregator names its models. So no provider key is required there, and
		// every row is eligible — which is what makes such an aggregator work
		// through the generic machinery rather than needing special-casing.
		sourceKind := kinds[sourceKey]
		wantProvider, needsKey := pm.providerKeyFor(sourceKind)
		flat := !needsKey
		if wantProvider == "" && needsKey {
			skips = append(skips, fmt.Sprintf("%s: mapping entry names no provider key for source %s (set provider, or litellm_provider/models_dev_provider)", p, sourceLabel(sourceKey)))
			continue
		}
		bindings = append(bindings, binding{Provider: p, Source: sourceKey, Kind: sourceKind, Key: wantProvider})

		// Sort this provider's rows before emitting, rather than trusting the
		// loader to have done it: buildCatalog is called with hand-built rows in
		// tests and could be called from elsewhere, and a map-ordered input
		// would make the output non-deterministic — the same inputs producing a
		// differently-ordered catalog on each run, which defeats diffing the
		// generated file.
		ordered := make([]modelRow, 0, len(rows))
		for _, row := range rows {
			if !flat && row.Provider != wantProvider {
				continue
			}
			ordered = append(ordered, row)
		}
		sort.Slice(ordered, func(i, j int) bool { return ordered[i].Key < ordered[j].Key })

		matched := 0
		seen := make(map[string]bool)
		emit := func(model string, row modelRow) {
			latency := pm.LatencyMsP50
			if v, ok := m.latencyOverride(p, model); ok {
				latency = v
			}
			out = append(out, config.ModelCatalogEntry{
				Provider:              p,
				Model:                 model,
				Mode:                  row.Mode,
				CostPerQuery:          row.CostPerQuery,
				InputCostPerMTok:      row.InputCostPerMTok,
				OutputCostPerMTok:     row.OutputCostPerMTok,
				CacheReadCostPerMTok:  row.CacheReadCostPerMTok,
				CacheWriteCostPerMTok: row.CacheWriteCostPerMTok,
				LatencyMsP50:          latency,
				InputModalities:       row.InputModalities,
				MaxInputTokens:        row.MaxInputTokens,
				MaxOutputTokens:       row.MaxOutputTokens,
				Metadata:              row.Metadata,
			})
			matched++
		}
		for _, row := range ordered {
			model := row.Key
			if pm.KeyPrefix != "" {
				if !strings.HasPrefix(row.Key, pm.KeyPrefix) {
					skips = append(skips, fmt.Sprintf("%s: key %q (provider %q) does not start with configured key_prefix %q", p, row.Key, wantProvider, pm.KeyPrefix))
					continue
				}
				model = strings.TrimPrefix(row.Key, pm.KeyPrefix)
			}
			// Namespace the emitted name so it matches how the provider's models
			// are declared in arbiter.yaml. Applied after the key_prefix strip
			// and before the latency lookup, so latency_ms_p50 keys stay the
			// same shape as the emitted model.
			model = pm.Namespace + model

			// Two source keys can collapse onto one emitted name (a key_prefix
			// strip or a namespace can make "a/b" and "b" emit the same model).
			// The first in sorted key order wins; a second row would be a
			// duplicate.
			if seen[model] {
				continue
			}
			seen[model] = true

			emit(model, row)
		}

		// match: rows for declared names the source files under another key.
		// Sorted so the output order is deterministic; an exact row always wins
		// (seen), and a target with no row is a skip rather than a guess.
		for _, name := range sortedKeys(pm.Match) {
			if seen[name] {
				continue
			}
			target := pm.Match[name]
			row, ok := findRowByKey(rows, target, wantProvider)
			if !ok {
				skips = append(skips, fmt.Sprintf("%s: match %q -> %q: no row with that key in source %s", p, name, target, sourceLabel(sourceKey)))
				continue
			}
			seen[name] = true
			emit(name, row)
		}

		if matched == 0 {
			msg := fmt.Sprintf("no models found for provider key %q in source %s", wantProvider, sourceLabel(sourceKey))
			skips = append(skips, fmt.Sprintf("%s: %s", p, msg))
			bindings[len(bindings)-1].Skipped = msg
		}
		bindings[len(bindings)-1].Rows = matched
	}
	sort.Strings(skips)
	return out, skips, bindings
}

// sortedKeys returns a map's keys in sorted order, so output built by iterating
// a match: map is deterministic.
func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// findRowByKey looks a match: target up in the source. The provider's own
// section is searched first — a model the source already lists the provider
// (OpenRouter's own google/gemini-4-hydrogen row, say) is the most relevant
// copy and beats an arbitrary third-party reseller's price — and only then the
// whole source, for targets filed under another provider (voyage/… under
// vercel). First hit in the sorted row order wins, so the result is
// deterministic.
func findRowByKey(rows []modelRow, key, ownProvider string) (modelRow, bool) {
	if ownProvider != "" {
		for _, r := range rows {
			if r.Key == key && r.Provider == ownProvider {
				return r, true
			}
		}
	}
	for _, r := range rows {
		if r.Key == key {
			return r, true
		}
	}
	return modelRow{}, false
}

// resolveSource picks the one source a provider reads from. A provider names
// its source when sources: lists more than one entry; with a single entry, an
// omitted source: defaults to it. The choice is never guessed from the files'
// contents: a provider whose models are filed under an unfamiliar key (or not
// carried at all) would otherwise take the first source that happens to have
// any row for it, which is how a provider binds to the wrong price list
// without anyone seeing it.
//
// source is a source entry's key(): its name:, else its path. order is the
// list of valid keys, in the mapping's own order.
func resolveSource(pm providerMap, order []string) (string, error) {
	if len(order) == 0 {
		return "", fmt.Errorf("mapping declares no sources: (add a sources: list naming the upstream files)")
	}
	if pm.Source != "" {
		if !slices.Contains(order, pm.Source) {
			return "", fmt.Errorf("source %q is not listed in sources: (valid: %s)", pm.Source, strings.Join(order, ", "))
		}
		return pm.Source, nil
	}
	if len(order) > 1 {
		return "", fmt.Errorf("no source: given and sources: lists %d entries (set source: on this provider to one of: %s)", len(order), strings.Join(order, ", "))
	}
	return order[0], nil
}
