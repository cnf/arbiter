// Package config loads and validates arbiter.yaml, Arbiter's single
// configuration file. Provider API keys are written as ${ENV_VAR}
// placeholders in the YAML and substituted from the process environment at
// load time, so secrets never live in the config file itself.
//
// The package is split so "where is X validated" has an obvious answer:
//
//	config.go       every config struct, plus Load, Validate, and the
//	                name-uniqueness and catalog-merge helpers
//	classifiers.go  classifier validation: axes, llm/decisions, match, input cap
//	aliases.go      alias validation: membership, catalog entries, cycles
//	env.go          ${ENV_VAR} expansion, done before YAML parsing
package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
	"gopkg.in/yaml.v3"
)

// Config holds the entire Arbiter configuration.
type Config struct {
	Version string `yaml:"version"`

	Providers   map[string]ProviderConfig `yaml:"providers"`
	Classifiers []ClassifierConfig        `yaml:"classifiers"`
	Routers     []RouterConfig            `yaml:"routers"`
	Guardrails  GuardrailsConfig          `yaml:"guardrails"`
	Routing     RoutingConfig             `yaml:"routing"`
	Logging     LoggingConfig             `yaml:"logging"`
	Aliases     map[string]AliasConfig    `yaml:"aliases,omitempty"`

	SessionAffinity SessionAffinityConfig `yaml:"session_affinity,omitempty"`

	Admin AdminConfig `yaml:"admin,omitempty"`

	Storage StorageConfig `yaml:"storage,omitempty"`

	// ModelCatalog supplies static cost/latency figures for group-alias
	// selection strategies (cheapest_input, cheapest_output, fastest). A
	// provider/model with no entry is "unknown cost" and ranks last rather
	// than erroring.
	ModelCatalog []ModelCatalogEntry `yaml:"model_catalog,omitempty"`

	// ModelCatalogFile names a second catalog file, usually a generated
	// artifact (see the catalog converter tool). It is read relative to the
	// config file's directory. Rows here are *defaults*: when both this file
	// and the inline ModelCatalog declare the same provider/model, the inline
	// row replaces the file's row entirely.
	//
	// Writes to this file are deliberately inert — the config watcher filters
	// on the config file's basename, so a regenerated catalog is only picked
	// up by an explicit reload.
	ModelCatalogFile string `yaml:"model_catalog_file,omitempty"`
}

// StorageConfig controls the sqlite event store — a persisted, queryable
// record of completed requests (Phase 3). An empty Path disables the store,
// which is the default so local dev and tests need no database file.
type StorageConfig struct {
	// Path is the sqlite database file. Empty means "no event store": every
	// request still runs, but nothing is persisted.
	Path string `yaml:"path,omitempty"`

	// CaptureContent stores prompt and response bodies, content-addressed and
	// deduplicated, alongside the request metadata. Off by default — this is
	// the one setting that writes conversation text to disk.
	CaptureContent bool `yaml:"capture_content,omitempty"`

	// ContentTTL is how long captured content is kept, as a Go duration
	// ("72h", "7d" is NOT valid — use "168h"). Empty or "0" means never
	// expire: retention is opt-in so an upgrade cannot silently begin deleting
	// data. Request metadata is not on this clock — it stays useful far longer
	// than conversation text does.
	ContentTTL string `yaml:"content_ttl,omitempty"`
}

// ModelCatalogEntry is one row of the static cost/latency catalog. Costs are
// US dollars per million tokens; latency is a p50 estimate in milliseconds.
//
// A row also carries what the model can *do*, not just what it costs, because
// clients gate on capability metadata: a client that sees none assumes the
// model is text-only and refuses to send an image at all. The information comes
// from the upstream price list (see cmd/catalog-convert), which carries far more
// than prices.
type ModelCatalogEntry struct {
	Provider          string  `yaml:"provider"`
	Model             string  `yaml:"model"`
	InputCostPerMTok  float64 `yaml:"input_cost_per_mtok"`
	OutputCostPerMTok float64 `yaml:"output_cost_per_mtok"`
	LatencyMsP50      int     `yaml:"latency_ms_p50,omitempty"`

	// CacheReadCostPerMTok / CacheWriteCostPerMTok price a prompt-cache hit
	// and a cache-creation write respectively. Omitted (0) means the source
	// stated no cache pricing for this model — cache tokens are then priced
	// at 0, not at the plain input/output rate. See pkg/types.ModelCost for
	// the same fields on the router-facing shape this converts to.
	CacheReadCostPerMTok  float64 `yaml:"cache_read_cost_per_mtok,omitempty"`
	CacheWriteCostPerMTok float64 `yaml:"cache_write_cost_per_mtok,omitempty"`

	// InputModalities lists what the model accepts: "text", "image", "file".
	//
	// ABSENT MEANS UNKNOWN, and unknown is not the same as none. The upstream
	// list records vision support for under half its chat models, so treating
	// absence as "no" would be a confidently wrong answer for the majority —
	// and it is exactly the failure that motivated this field. A model known to
	// be text-only carries ["text"]; a model nothing is known about carries no
	// field at all.
	InputModalities []string `yaml:"input_modalities,omitempty"`

	// MaxInputTokens / MaxOutputTokens are the model's context and completion
	// limits, when the upstream states them. Pointers so "unstated" stays
	// distinguishable from a genuine zero.
	MaxInputTokens  *int `yaml:"max_input_tokens,omitempty"`
	MaxOutputTokens *int `yaml:"max_output_tokens,omitempty"`

	// Metadata is free-form, operator-supplied extra data. NOTHING READS IT:
	// it exists to be carried into the /models response, and that is the whole
	// contract. Anything with a consumer gets a typed field instead — an
	// untyped map that two packages branch on is the trap this codebase has
	// already hit once (the classifier's `labels:`), and a map that is only
	// ever forwarded cannot drift into that.
	Metadata map[string]interface{} `yaml:"metadata,omitempty"`
}

// SessionAffinityConfig controls how requests are pinned to whichever
// provider/model last served their conversation, so multi-turn
// conversations keep hitting the same upstream (preserving prompt-cache
// reuse) instead of re-routing every turn.
type SessionAffinityConfig struct {
	// Header names the inbound request header carrying a client-supplied
	// session identifier. Defaults to "X-Session-Id" if unset.
	Header string `yaml:"header,omitempty"`
	// DefaultTTL is how long a pin survives without being reused (idle
	// timeout, refreshed on every hit), parsed as a Go duration. Defaults to
	// 25h if unset — sized to a working session (an overnight gap), not a
	// cache window (see pipeline.defaultAffinityTTL).
	DefaultTTL string `yaml:"default_ttl,omitempty"`
	// NoPin lists request_kind values that must never be pinned — the
	// request still classifies and routes normally, it just never writes or
	// reads an affinity_pins row. Since #70, pins are already keyed on
	// (session_key, hash(system prompt)), so a title call and the main
	// thread can no longer collide; this is a cost knob, not a correctness
	// fix. A title call's own key is never reused (its conversation is
	// different every time), so pinning it is a write that is never read —
	// harmless, but pure churn. NoPin lets an operator who knows their own
	// traffic shape skip that write for kinds they know will never benefit.
	//
	// Empty (the shipped default) pins every classified kind, same as
	// before this field existed — Arbiter has no way to know which kinds a
	// given deployment even produces, so it ships no opinion. "title" is a
	// reasonable value to add for a deployment that sees title calls; it is
	// documented as an example, not defaulted, because that is the
	// operator's call about their own traffic, not Arbiter's to assume.
	NoPin []string `yaml:"no_pin,omitempty"`
}

// AdminConfig governs Arbiter's /admin/* surface. Arbiter deliberately
// implements no authentication of its own: access control is Caddy's job
// (forward_auth) and the network's (a tailnet, or a loopback/unix-socket
// bind), and this block only carries the one in-app affordance Arbiter
// needs to cooperate with that — a header-presence gate.
type AdminConfig struct {
	// ForwardAuthHeader, when set, requires every /admin/* request to carry
	// this header; a request without it is rejected 401. It is a *presence*
	// check only — Arbiter cannot verify that Caddy actually set the header,
	// so this is sound only while Arbiter is unreachable except through the
	// proxy that sets it (see the --bind/--socket flags). Unset means
	// /admin/* is ungated (a development convenience, not a safe default for
	// a listener reachable from anywhere).
	ForwardAuthHeader string `yaml:"forward_auth_header,omitempty"`
}

// RoutingConfig holds cross-cutting routing behavior that isn't the job of
// any single router: what to do when a routed provider fails.
type RoutingConfig struct {
	// FallbackProviders names providers to try — in order — when the routed
	// provider fails with a retriable error (429/5xx). Each is tried once;
	// providers in cooldown (from a recent 429's Retry-After) are skipped.
	FallbackProviders []string `yaml:"fallback_providers,omitempty"`
	// MaxRetryWait caps how long a retry of an explicit model waits for the
	// provider's Retry-After before trying again (default 10s). A longer wait
	// returns the 429 to the client at once. "0" never waits.
	MaxRetryWait string `yaml:"max_retry_wait,omitempty"`
}

// ProviderConfig defines an upstream provider.
type ProviderConfig struct {
	Type     string            `yaml:"type"`
	Endpoint string            `yaml:"endpoint"`
	Key      string            `yaml:"key"`
	Models   []string          `yaml:"models"`
	Headers  map[string]string `yaml:"headers,omitempty"`
	Timeout  string            `yaml:"timeout,omitempty"`
	RetryMax int               `yaml:"retry_max,omitempty"`
	// CacheTTL overrides session_affinity.default_ttl for pins served by
	// this provider (e.g. to match its own prompt-cache expiry).
	CacheTTL string `yaml:"cache_ttl,omitempty"`
	// SendSessionID forwards the request's session key to this provider as
	// an X-Session-Id header — the client's own session header when it sent
	// one, else Arbiter's derived key. OpenRouter uses it for sticky routing,
	// which keeps a conversation on one backend so its prompt cache is hit.
	SendSessionID bool `yaml:"send_session_id,omitempty"`
	// Billing is how this provider is actually paid for (#89): "metered"
	// (the default — every request is billed at its price) or
	// "subscription" (a flat plan: requests still carry their list price,
	// but as virtual cost, and real cost is 0). Recorded on each request at
	// the time it is served, so editing this later does not rewrite history.
	Billing string `yaml:"billing,omitempty"`
	// Quota names where this provider's subscription quota windows can be
	// read (#90). Nil = not tracked.
	Quota *QuotaConfig `yaml:"quota,omitempty"`
}

// QuotaConfig is a provider's quota source. Exactly one source is set.
type QuotaConfig struct {
	CLIProxyAPI *CLIProxyAPIQuota `yaml:"cliproxyapi,omitempty"`
	OpenRouter  *OpenRouterQuota  `yaml:"openrouter,omitempty"`
}

// OpenRouterQuota reads OpenRouter's credit state (#97) with the provider's
// own key: the key's limit and daily usage (GET /key) and the account balance
// (GET /credits). Both are account lookups — no inference.
type OpenRouterQuota struct {
	// PollEvery is how often to read (default 60s).
	PollEvery string `yaml:"poll_every,omitempty"`
}

// CLIProxyAPIQuota reads the quota snapshot CLIProxyAPI keeps from the
// Anthropic headers of the traffic it serves (GET /v8/management/credentials).
// That endpoint answers from CPA's memory — polling it sends nothing to
// Anthropic.
type CLIProxyAPIQuota struct {
	URL           string `yaml:"url"`
	ManagementKey string `yaml:"management_key"`
	// PollEvery is how often to read the snapshot (default 60s).
	PollEvery string `yaml:"poll_every,omitempty"`
}

// ClassifierConfig defines a classifier to load.
type ClassifierConfig struct {
	Name string `yaml:"name"`
	Type string `yaml:"type"`
	// Axis names the types.Signals field this classifier instance fills
	// ("domain", "difficulty", "cost_class", "capabilities"). Empty defaults to
	// "domain" for type "heuristic" and "capabilities" for the legacy type
	// "capability_detector" — matching pre-axis behavior so existing configs
	// need no change.
	Axis   string                 `yaml:"axis,omitempty"`
	Config map[string]interface{} `yaml:"config"`

	// OnlyIfUnset gates this classifier behind earlier classifiers in the
	// merge: when true, the classifier is skipped entirely — no upstream call,
	// no cost — unless the axis it fills (or, for a decisions classifier, any
	// axis one of its questions fills) is still empty after every classifier
	// declared before it. An axis counts as "unset" when no earlier
	// classifier filled it, including an escape/"other" verdict, which fills
	// no axis. Only meaningful on model-backed types ("llm", "decisions"),
	// which are the expensive calls this exists to avoid; config validation
	// rejects it on other types.
	OnlyIfUnset bool `yaml:"only_if_unset,omitempty"`
}

// AliasConfig defines a client-facing virtual model. Exactly one of Force
// (a force-alias) or Type (a pinned/group alias) should be set.
type AliasConfig struct {
	// Force overrides classification axes before rule matching, e.g.
	// { domain: ["code_generation"] }. Mutually exclusive with Type.
	Force map[string][]string `yaml:"force,omitempty"`

	// RequestKind is what a request naming this alias IS — e.g. "subagent"
	// for an alias dedicated to subagent traffic. It is stamped onto every
	// request that routes through the alias, at every path the alias decides
	// the route (the pinned/group short-circuit, the affinity pin serving a
	// later turn, and the force-alias override), so the row says what the
	// request is even where classification never runs. Not an axis: like a
	// kind-only matcher hit it carries no confidence and no `force:` key can
	// express it — see types.Signals.RequestKind. Empty means the alias
	// says nothing about the request's kind.
	RequestKind string `yaml:"request_kind,omitempty"`

	Type     string `yaml:"type,omitempty"` // "pinned" | "group"
	Provider string `yaml:"provider,omitempty"`
	Model    string `yaml:"model,omitempty"`

	Members []AliasMemberConfig `yaml:"members,omitempty"`
	Select  string              `yaml:"select,omitempty"` // "random" | "ordered" | "cheapest_input" | "cheapest_output" | "fastest"

	// ContextWindow is the input window (tokens) this alias promises its
	// clients (#91): /models advertises it as the alias's max_input_tokens,
	// and routing only uses models whose catalog max_input_tokens is at least
	// this. A requirement, not a choice — the rules still pick the model.
	// Force aliases only; 0 means the alias promises nothing.
	ContextWindow int `yaml:"context_window,omitempty"`
	// ContextWindowMode is how routing holds the alias to ContextWindow
	// (#98). "strict" (the default): every model serving the alias must have
	// at least that window. "fit": the window is advertised, but a model only
	// has to fit the request in hand — small requests may use small models,
	// and a request that outgrows them falls through to a bigger one.
	ContextWindowMode string `yaml:"context_window_mode,omitempty"`
}

// AliasMemberConfig is one candidate within a group alias. Provider may
// itself name another alias, resolved recursively.
type AliasMemberConfig struct {
	Provider string `yaml:"provider"`
	Model    string `yaml:"model,omitempty"`
}

// RouterConfig defines a router to load.
type RouterConfig struct {
	Name   string                 `yaml:"name"`
	Type   string                 `yaml:"type"`
	Config map[string]interface{} `yaml:"config"`
}

// GuardrailsConfig defines pre/post guardrails.
type GuardrailsConfig struct {
	Pre  []GuardrailConfig `yaml:"pre"`
	Post []GuardrailConfig `yaml:"post"`
}

// GuardrailConfig defines a single guardrail.
type GuardrailConfig struct {
	Name   string                 `yaml:"name"`
	Type   string                 `yaml:"type"`
	Config map[string]interface{} `yaml:"config"`
}

// LoggingConfig defines logging behavior.
type LoggingConfig struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
	Output string `yaml:"output"`
}

// Validate checks that the config is well-formed: every named component
// (classifier/router/guardrail) has a registered type, every router's
// default/fallback providers exist, and every guardrail/classifier/router
// name is unique within its list (config wiring elsewhere looks components
// up by name).
// Provider billing kinds (#89). See ProviderConfig.Billing.
const (
	BillingMetered      = "metered"
	BillingSubscription = "subscription"
)

func (c *Config) Validate() error {
	if len(c.Providers) == 0 {
		return arbitererrors.NewConfigError("no providers configured", nil)
	}
	for name, p := range c.Providers {
		if p.Type != "anthropic" && p.Type != "openai" && p.Type != "ollama" && p.Type != "decisions" {
			return arbitererrors.NewConfigError(fmt.Sprintf("provider %q: unknown type %q (want \"anthropic\", \"openai\", \"ollama\", or \"decisions\")", name, p.Type), nil)
		}
		if p.Endpoint == "" {
			return arbitererrors.NewConfigError(fmt.Sprintf("provider %q: missing endpoint", name), nil)
		}
		if p.Timeout != "" {
			if _, err := time.ParseDuration(p.Timeout); err != nil {
				return arbitererrors.NewConfigError(fmt.Sprintf("provider %q: invalid timeout %q", name, p.Timeout), err)
			}
		}
		if p.CacheTTL != "" {
			if _, err := time.ParseDuration(p.CacheTTL); err != nil {
				return arbitererrors.NewConfigError(fmt.Sprintf("provider %q: invalid cache_ttl %q", name, p.CacheTTL), err)
			}
		}
		if q := p.Quota; q != nil && q.OpenRouter != nil {
			if q.CLIProxyAPI != nil {
				return arbitererrors.NewConfigError(fmt.Sprintf("provider %q: quota takes exactly one source (cliproxyapi or openrouter)", name), nil)
			}
			if pe := q.OpenRouter.PollEvery; pe != "" {
				if d, err := time.ParseDuration(pe); err != nil || d < 10*time.Second {
					return arbitererrors.NewConfigError(fmt.Sprintf("provider %q: quota.openrouter.poll_every %q must be a duration of at least 10s", name, pe), err)
				}
			}
		} else if q != nil {
			if q.CLIProxyAPI == nil {
				return arbitererrors.NewConfigError(fmt.Sprintf("provider %q: quota needs a source (cliproxyapi or openrouter)", name), nil)
			}
			if q.CLIProxyAPI.URL == "" {
				return arbitererrors.NewConfigError(fmt.Sprintf("provider %q: quota.cliproxyapi.url is required", name), nil)
			}
			if pe := q.CLIProxyAPI.PollEvery; pe != "" {
				if d, err := time.ParseDuration(pe); err != nil || d < 10*time.Second {
					return arbitererrors.NewConfigError(fmt.Sprintf("provider %q: quota.cliproxyapi.poll_every %q must be a duration of at least 10s", name, pe), err)
				}
			}
		}
		if p.Billing != "" && p.Billing != BillingMetered && p.Billing != BillingSubscription {
			return arbitererrors.NewConfigError(fmt.Sprintf("provider %q: unknown billing %q (want %q or %q)", name, p.Billing, BillingMetered, BillingSubscription), nil)
		}
	}

	if c.SessionAffinity.DefaultTTL != "" {
		if _, err := time.ParseDuration(c.SessionAffinity.DefaultTTL); err != nil {
			return arbitererrors.NewConfigError(fmt.Sprintf("session_affinity: invalid default_ttl %q", c.SessionAffinity.DefaultTTL), err)
		}
	}
	if len(c.SessionAffinity.NoPin) > 0 {
		known := knownRequestKinds(c)
		for _, kind := range c.SessionAffinity.NoPin {
			if kind == "" {
				return arbitererrors.NewConfigError("session_affinity: no_pin entries must not be empty — an empty entry would match ordinary client traffic, which has no request_kind at all", nil)
			}
			if !containsString(known, kind) {
				return arbitererrors.NewConfigError(fmt.Sprintf("session_affinity: no_pin: unknown request_kind %q (declared kinds: %v) — a typo here silently pins as if the entry were absent", kind, known), nil)
			}
		}
	}

	if c.Storage.ContentTTL != "" {
		if _, err := time.ParseDuration(c.Storage.ContentTTL); err != nil {
			return arbitererrors.NewConfigError(fmt.Sprintf("storage: invalid content_ttl %q (note \"7d\" is not a Go duration; use \"168h\")", c.Storage.ContentTTL), err)
		}
	}

	if err := validateUniqueNames("classifier", classifierNames(c.Classifiers)); err != nil {
		return err
	}
	// Before the per-type validators: a misspelled or misplaced key would
	// otherwise surface as "required key missing" (or not at all).
	if err := c.checkComponentKeys(); err != nil {
		return err
	}
	if err := validateClassifierAxes(c.Classifiers); err != nil {
		return err
	}
	if err := c.validateLLMClassifiers(); err != nil {
		return err
	}
	if err := c.validateDecisionsClassifiers(); err != nil {
		return err
	}
	if err := validateClassifierMatch(c.Classifiers); err != nil {
		return err
	}
	if err := validateClassifierInputCap(c.Classifiers); err != nil {
		return err
	}
	if err := validateOnlyIfUnset(c.Classifiers); err != nil {
		return err
	}
	if err := validateUniqueNames("router", routerNames(c.Routers)); err != nil {
		return err
	}
	if len(c.Routers) == 0 {
		return arbitererrors.NewConfigError("no routers configured", nil)
	}

	if c.Routing.MaxRetryWait != "" {
		if d, err := time.ParseDuration(c.Routing.MaxRetryWait); err != nil || d < 0 {
			return arbitererrors.NewConfigError(fmt.Sprintf("routing: invalid max_retry_wait %q", c.Routing.MaxRetryWait), err)
		}
	}

	seenFallback := make(map[string]bool, len(c.Routing.FallbackProviders))
	for _, fb := range c.Routing.FallbackProviders {
		if _, ok := c.Providers[fb]; !ok {
			return arbitererrors.NewConfigError(fmt.Sprintf("routing: fallback provider %q is not configured", fb), nil)
		}
		if seenFallback[fb] {
			return arbitererrors.NewConfigError(fmt.Sprintf("routing: duplicate fallback provider %q", fb), nil)
		}
		seenFallback[fb] = true
	}

	allGuardrails := append(append([]GuardrailConfig{}, c.Guardrails.Pre...), c.Guardrails.Post...)
	if err := validateUniqueNames("guardrail", guardrailNames(allGuardrails)); err != nil {
		return err
	}

	if err := c.validateAliases(); err != nil {
		return err
	}

	if err := c.validateTagsVocabulary(); err != nil {
		return err
	}

	if err := c.validateModelCatalog(); err != nil {
		return err
	}

	switch c.Logging.Level {
	case "", "debug", "info", "warn", "error":
	default:
		return arbitererrors.NewConfigError(fmt.Sprintf("logging: unknown level %q", c.Logging.Level), nil)
	}

	return nil
}

// knownAxisSet mirrors types.KnownAxes, plus the deprecated spellings that
// the config layer maps onto the canonical names — a force alias may use
// either during the deprecation window.
var knownAxisSet = func() map[string]bool {
	set := make(map[string]bool, len(types.KnownAxes)+2)
	for _, a := range types.KnownAxes {
		set[a] = true
	}
	set["intent"] = true           // deprecated spelling of "domain"
	set["cost_sensitivity"] = true // deprecated spelling of "cost_class"
	return set
}()

// renamedAxisSpelling maps an axis spelling that was REMOVED (not
// deprecated-with-an-alias) onto the name that replaced it. It differs from
// the intent->domain and cost_sensitivity->cost_class synonyms above on
// purpose: those never meant anything but their canonical target, whereas
// `effort` was the routing AXIS's own name and has been reassigned — the axis
// is `difficulty` now, and the word `effort` means the client-facing
// reasoning-effort knob instead.
//
// This map is consulted only on the FORCE-MAP path (and any other axis-named
// validation that reads knownAxisSet): a force alias's keys name axes, and
// `effort` is no longer an axis, so a stale `force: {effort: [...]}` must be
// rejected by name rather than silently accepted as a non-axis key. It
// deliberately does NOT apply to the `when` path — as of phase 2, `effort` is
// a valid `when` key matching Signals.ClientEffort, so policybuild.go reads it
// directly and never consults this map for it.
var renamedAxisSpelling = map[string]string{
	"effort": "difficulty",
}

// RenamedAxisSpelling reports whether old is a removed axis spelling and, if
// so, the current name it was renamed to. Callers on the force/axis path use
// it to fail a stale key with an error that names the replacement, instead of
// the generic unknown-axis error.
func RenamedAxisSpelling(old string) (string, bool) {
	cur, ok := renamedAxisSpelling[old]
	return cur, ok
}

// canonicalAxisSet is the subset of knownAxisSet that a classifier's `axis`
// field may use. Deprecated spellings are accepted for force aliases and when
// a policy rule's `when` clause (hand-parsed with its own dual-key handling)
// but a classifier axis is new config, so it only accepts current names —
// otherwise a typo'd axis would silently default to filling Domain.
var canonicalAxisSet = func() map[string]bool {
	set := make(map[string]bool, len(types.KnownAxes))
	for _, a := range types.KnownAxes {
		set[a] = true
	}
	return set
}()

// validateClassifierAxes checks each classifier's declared axis is a current
// axis name. The legacy "capability_detector" type always fills capabilities,
// so declaring an axis on it is rejected rather than silently ignored. A
// "decisions" classifier fills the axis its question declares, so an axis on
// the classifier itself would be a second, silently-ignored answer to the same
// question — rejected for the same reason.
func validateOnlyIfUnset(cs []ClassifierConfig) error {
	for _, cc := range cs {
		if !cc.OnlyIfUnset {
			continue
		}
		if cc.Type != "llm" && cc.Type != "decisions" {
			return arbitererrors.NewConfigError(fmt.Sprintf(
				"classifier %q: only_if_unset only applies to model-backed types (\"llm\", \"decisions\") — a non-model classifier makes no upstream call to avoid, and gating it would break its purpose",
				cc.Name), nil)
		}
	}
	return nil
}

func validateClassifierAxes(cs []ClassifierConfig) error {
	for _, c := range cs {
		if c.Axis == "" {
			continue
		}
		if c.Type == "capability_detector" {
			return arbitererrors.NewConfigError(fmt.Sprintf("classifier %q: type \"capability_detector\" always fills capabilities and must not set axis", c.Name), nil)
		}
		if c.Type == "decisions" {
			return arbitererrors.NewConfigError(fmt.Sprintf("classifier %q: type \"decisions\" fills the axis its question declares and must not set axis", c.Name), nil)
		}
		if !canonicalAxisSet[c.Axis] {
			return arbitererrors.NewConfigError(fmt.Sprintf("classifier %q: unknown axis %q (want one of %v)", c.Name, c.Axis, types.KnownAxes), nil)
		}
	}
	return nil
}

// modelDeclaredIn reports whether models declares model, exactly or with
// upstream variant suffixes appended ("vendor/model:exacto:free"),
// see types.ResolveModelVariant.
func modelDeclaredIn(models []string, model string) bool {
	return types.ModelDeclaredIn(models, model)
}

func classifierNames(cs []ClassifierConfig) []string {
	names := make([]string, len(cs))
	for i, c := range cs {
		names[i] = c.Name
	}
	return names
}

// knownRequestKinds collects every request_kind value that can actually
// appear on a request's Signals: the ones aliases declare (a force alias's
// own metadata, e.g. "subagent") and the ones classifiers declare (a
// heuristic's match.request_kind, e.g. "title"). This is the vocabulary
// session_affinity.no_pin is validated against — a value that can never
// appear on a real request is almost always a typo for one that can.
func knownRequestKinds(c *Config) []string {
	seen := map[string]bool{}
	var kinds []string
	add := func(k string) {
		if k != "" && !seen[k] {
			seen[k] = true
			kinds = append(kinds, k)
		}
	}
	for _, a := range c.Aliases {
		add(a.RequestKind)
	}
	for _, cc := range c.Classifiers {
		if kind, ok := cc.Config["request_kind"].(string); ok {
			add(kind)
		}
	}
	return kinds
}

func routerNames(rs []RouterConfig) []string {
	names := make([]string, len(rs))
	for i, r := range rs {
		names[i] = r.Name
	}
	return names
}

func guardrailNames(gs []GuardrailConfig) []string {
	names := make([]string, len(gs))
	for i, g := range gs {
		names[i] = g.Name
	}
	return names
}

func validateUniqueNames(kind string, names []string) error {
	seen := make(map[string]bool, len(names))
	for _, n := range names {
		if n == "" {
			return arbitererrors.NewConfigError(fmt.Sprintf("%s: entry missing name", kind), nil)
		}
		if seen[n] {
			return arbitererrors.NewConfigError(fmt.Sprintf("%s: duplicate name %q", kind, n), nil)
		}
		seen[n] = true
	}
	return nil
}

// Load reads and parses a YAML config file, expanding ${ENV_VAR}
// placeholders before parsing, and validates the result.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, arbitererrors.NewConfigError(fmt.Sprintf("reading %s", path), err)
	}

	expanded := expandEnv(raw)

	// Strict decoding: an unknown field (e.g. a typo like "api_key" instead
	// of "key") is a config error, not a silently-ignored no-op.
	var cfg Config
	dec := yaml.NewDecoder(bytes.NewReader(expanded))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return nil, arbitererrors.NewConfigError(fmt.Sprintf("parsing %s", path), err)
	}

	cfg.normalizeEndpoints()

	// Merge the external catalog before validation so its rows get the same
	// provider/model checks as inline ones.
	if err := cfg.mergeModelCatalogFile(path); err != nil {
		return nil, err
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	return &cfg, nil
}

// catalogFile is the on-disk shape of a model_catalog_file: the same key the
// inline block uses, so a generated catalog is a drop-in config fragment.
type catalogFile struct {
	ModelCatalog []ModelCatalogEntry `yaml:"model_catalog"`
}

// mergeModelCatalogFile loads ModelCatalogFile (if set), resolved relative to
// the directory of the config file at configPath, and prepends its rows to
// ModelCatalog. Merge is row-wise: the inline catalog wins, and an inline row
// for a provider/model present in the file replaces that file row entirely
// rather than overriding it field by field.
//
// Row-wise (rather than per-field) is deliberate: costs are plain float64,
// where 0 is a meaningful value (a free model), so a field-wise merge could
// not distinguish "unset" from "free" and would let a file row resurrect a
// cost the inline row meant to clear.
func (c *Config) mergeModelCatalogFile(configPath string) error {
	if c.ModelCatalogFile == "" {
		return nil
	}

	dir := filepath.Dir(configPath)
	catPath := c.ModelCatalogFile
	if !filepath.IsAbs(catPath) {
		catPath = filepath.Join(dir, catPath)
	}

	raw, err := os.ReadFile(catPath)
	if err != nil {
		return arbitererrors.NewConfigError(fmt.Sprintf("model_catalog_file: reading %s", catPath), err)
	}

	var cf catalogFile
	dec := yaml.NewDecoder(bytes.NewReader(expandEnv(raw)))
	dec.KnownFields(true)
	if err := dec.Decode(&cf); err != nil {
		return arbitererrors.NewConfigError(fmt.Sprintf("model_catalog_file: parsing %s", catPath), err)
	}

	if len(cf.ModelCatalog) == 0 {
		return nil
	}

	inline := make(map[string]bool, len(c.ModelCatalog))
	for _, e := range c.ModelCatalog {
		inline[e.Provider+"\x00"+e.Model] = true
	}

	merged := make([]ModelCatalogEntry, 0, len(cf.ModelCatalog)+len(c.ModelCatalog))
	for _, e := range cf.ModelCatalog {
		if inline[e.Provider+"\x00"+e.Model] {
			continue // an inline row replaces this one wholesale
		}
		// A generated file (catalog-convert) is expected to be a superset of
		// what arbiter.yaml declares — it pulls every model under a
		// litellm_provider, not just the ones this config happens to list —
		// so a row naming an undeclared provider/model is not the config bug
		// an inline typo would be; it's simply unused, exactly like a missing
		// row (StaticCatalog.Lookup already treats "no entry" as unknown
		// cost, ranking it last). Drop it rather than failing config load;
		// validateModelCatalog below still applies its full strictness to the
		// inline block, where a typo is still worth catching.
		if p, ok := c.Providers[e.Provider]; !ok || !modelDeclaredIn(p.Models, e.Model) {
			continue
		}
		merged = append(merged, e)
	}

	c.ModelCatalog = append(merged, c.ModelCatalog...)
	return nil
}

// Epoch returns a short, stable identifier for this *resolved* configuration:
// a hash over the config as it exists after env expansion, catalog-file merge,
// and endpoint normalization. Two loads that produce the same effective
// config yield the same epoch, across reloads and across process restarts;
// any change to a behavior-bearing field yields a new one.
//
// It exists so recorded requests can be attributed to the configuration that
// produced them — "did this config change save or cost money?" is otherwise
// unanswerable, since a reload is not a commit and the resolved config never
// exists on disk in one piece. The hash covers the merged catalog rows, so a
// regenerated catalog file is itself a new epoch.
//
// Provider API keys are blanked before hashing: rotating a secret changes no
// behavior and must not split the data. Logging level is *not* blanked, so
// changing it does start a new epoch — a deliberate simplification (it is a
// config change), not an oversight.
//
// The value is a hex-encoded SHA-256 truncated to 16 chars — long enough that
// accidental collisions across a hand-edited config are not a concern, short
// enough to read in a log line or query filter.
func (c *Config) Epoch() string {
	// yaml.Marshal emits map keys in sorted order, so the same config always
	// produces the same bytes regardless of map iteration order.
	raw, err := yaml.Marshal(c.Redacted())
	if err != nil {
		// Marshaling a config that just decoded successfully cannot fail; if
		// it somehow does, an empty epoch is better than panicking on the
		// startup path.
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])[:16]
}

// Redacted returns a copy of c with every provider API key blanked, safe to
// marshal, hash, or display. It is the single place that decides what counts
// as secret in the config: Epoch hashes it, and the admin UI's config page
// renders it, so the two can never disagree about what gets shown.
func (c *Config) Redacted() *Config {
	redacted := *c
	redacted.Providers = make(map[string]ProviderConfig, len(c.Providers))
	for name, p := range c.Providers {
		p.Key = ""
		if p.Quota != nil {
			q := QuotaConfig{}
			if p.Quota.CLIProxyAPI != nil {
				cpa := *p.Quota.CLIProxyAPI
				cpa.ManagementKey = ""
				q.CLIProxyAPI = &cpa
			}
			if p.Quota.OpenRouter != nil {
				or := *p.Quota.OpenRouter // holds no secret: it uses the provider's key
				q.OpenRouter = &or
			}
			p.Quota = &q
		}
		redacted.Providers[name] = p
	}
	return &redacted
}

// normalizeEndpoints strips a trailing slash from each provider endpoint.
// Upstream requests always build URLs as Endpoint + "/v1/messages" or
// Endpoint + "/chat/completions"; a trailing slash left in config (e.g.
// "https://api.example.com/") would otherwise produce a double slash.
func (c *Config) normalizeEndpoints() {
	for name, p := range c.Providers {
		p.Endpoint = strings.TrimRight(p.Endpoint, "/")
		c.Providers[name] = p
	}
}
