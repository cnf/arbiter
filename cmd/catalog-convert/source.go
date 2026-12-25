package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/cnf/arbiter/internal/config"
)

// A source is one upstream file of model data, read into a common intermediate
// form. The converter previously had exactly one (LiteLLM's price list) and read
// it directly; a second shape is now supported, and more are expected.
//
// The intermediate form is deliberately flat and keyed the way a *declared* model
// is keyed, because the join Arbiter performs is an exact string match. Each
// source's own key shape is normalized away here, so nothing downstream has to
// know which upstream it came from — except for the two things that genuinely
// differ and cannot be normalized: the cost unit and the modality vocabulary.
// Both are handled by the reader, which is the only place that knows them.

// modelRow is one model as a source sees it, already normalized to the catalog's
// units and vocabulary.
type modelRow struct {
	// Key is the model name as it should appear in the emitted catalog, before
	// any provider-level namespace is applied.
	Key string

	// Provider is the source's own provider identifier (litellm_provider, or
	// models.dev's provider key). A mapping entry matches against this.
	Provider string

	InputCostPerMTok  float64
	OutputCostPerMTok float64

	// CacheReadCostPerMTok / CacheWriteCostPerMTok are the source's cache-hit
	// and cache-creation rates, already normalized to the catalog's
	// USD-per-million-tokens unit. Zero means the source stated no cache
	// pricing for this model.
	CacheReadCostPerMTok  float64
	CacheWriteCostPerMTok float64

	InputModalities []string
	MaxInputTokens  *int
	MaxOutputTokens *int
	Metadata        map[string]interface{}

	// HasCost records whether the source stated a cost at all, so "free" (0)
	// can be distinguished from "unstated". The catalog has no room for that
	// distinction today — 0 is a meaningful cost — but the coverage report and
	// any future cost handling need it.
	HasCost bool

	// Mode is config.ModeEmbedding or config.ModeRerank when the source
	// says so (litellm's mode), else "" (chat, or models.dev, which states
	// none).
	Mode string

	// CostPerQuery is the source's per-request price, USD (rerank).
	CostPerQuery float64

	// ReleaseDate is when the model came out, as the source writes it
	// (models.dev only; litellm has none).
	ReleaseDate string
}

// sourceKind identifies how a file is parsed. Named rather than inferred from the
// filename: a downloaded file is called whatever the operator called it, and
// guessing a parser from a name would misparse the first file that breaks the
// convention.
type sourceKind string

const (
	kindLitellm      sourceKind = "litellm"
	kindModelsDevAPI sourceKind = "modelsdev-api"
	kindModelsDev    sourceKind = "modelsdev-models"
)

// knownKinds maps the mapping file's spelling to a parser. Kept as a map so an
// unknown kind is a clear error listing the valid ones, rather than a silent
// fallthrough to some default parser.
var knownKinds = map[string]sourceKind{
	"litellm":          kindLitellm,
	"modelsdev-api":    kindModelsDevAPI,
	"modelsdev-models": kindModelsDev,
}

// sourceSpec is one entry in the mapping file's sources: list.
//
// It accepts either spelling:
//
//	sources:
//	  - litellm-prices.json              # kind sniffed from the file's content
//	  - {path: api.json, kind: modelsdev-api}
//	  - {name: md, path: https://models.dev/api.json?type=all}
//
// The plain-string form is the convenient one and is what the list is for — a
// list of downloaded files, no ceremony. The object form exists for the case
// where sniffing cannot tell (or the operator wants to be certain), and it skips
// the sniff entirely.
type sourceSpec struct {
	// Name is an optional short handle a provider's source: can refer to,
	// so pinning five providers to one URL means writing the URL once.
	Name string `yaml:"name,omitempty"`
	// Path is relative to the mapping file's directory, matching how
	// model_catalog_file: resolves in Arbiter's own config. An http(s) URL
	// is downloaded to a temp dir for the run and read from there (#66).
	Path string `yaml:"path"`
	// Kind says how to parse it. Empty means sniff it from the file's content.
	Kind string `yaml:"kind,omitempty"`
}

// key is how a provider's source: refers to this entry: its name: when given,
// else its path.
func (s sourceSpec) key() string {
	if s.Name != "" {
		return s.Name
	}
	return s.Path
}

// UnmarshalYAML accepts a bare string (path only, kind sniffed) or an object.
func (s *sourceSpec) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		s.Path = node.Value
		return nil
	}
	// Alias the type so decoding into it does not recurse back into this method.
	type plain sourceSpec
	var p plain
	if err := node.Decode(&p); err != nil {
		return err
	}
	*s = sourceSpec(p)
	return nil
}

// loadSource reads and parses one source file into rows.
//
// Rows are returned sorted by key so the output is deterministic regardless of
// Go's map iteration order.
func loadSource(path string, kind sourceKind) ([]modelRow, []string, sourceKind, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, "", fmt.Errorf("open source %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	// Read the whole file: sniffing needs to look at it, and every parser wants
	// it all anyway. These files are a few megabytes at most.
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, nil, "", fmt.Errorf("read source %s: %w", path, err)
	}
	if kind == "" {
		k, err := sniffKind(data)
		if err != nil {
			return nil, nil, "", fmt.Errorf("source %s: %w", path, err)
		}
		kind = k
	}

	var rows []modelRow
	var skips []string
	switch kind {
	case kindLitellm:
		rows, skips, err = readLitellm(bytes.NewReader(data))
	case kindModelsDevAPI:
		rows, skips, err = readModelsDevAPI(bytes.NewReader(data))
	case kindModelsDev:
		rows, skips, err = readModelsDevFlat(bytes.NewReader(data))
	default:
		return nil, nil, "", fmt.Errorf("unknown source kind %q", kind)
	}
	if err != nil {
		return nil, nil, "", fmt.Errorf("parse source %s: %w", path, err)
	}

	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Provider != rows[j].Provider {
			return rows[i].Provider < rows[j].Provider
		}
		return rows[i].Key < rows[j].Key
	})
	return rows, skips, kind, nil
}

// readLitellm parses LiteLLM's model_prices_and_context_window.json.
//
// Costs in this file are USD *per token*, so they are scaled to per-million here
// — the one place that knows the unit. Getting this wrong inflates or deflates
// every cost, so it is per-source by construction and never shared.
func readLitellm(r io.Reader) ([]modelRow, []string, error) {
	entries, malformed, err := parseLitellm(r)
	if err != nil {
		return nil, nil, err
	}

	rows := make([]modelRow, 0, len(entries))
	for key, e := range entries {
		// Chat, embedding and rerank entries are the ones Arbiter serves
		// (#127), priced per token or per query. Everything else
		// (image_generation, audio_*, realtime, moderation, ...) has no
		// endpoint in Arbiter, and is often priced per image or per second,
		// which the catalog cannot hold. Only non-chat rows carry a mode:
		// stating chat on every row would rewrite every existing catalog file.
		var mode string
		switch e.Mode {
		case "", "chat":
		case "embedding":
			mode = config.ModeEmbedding
		case "rerank":
			mode = config.ModeRerank
		default:
			continue
		}
		rows = append(rows, modelRow{
			Key:                   key,
			Provider:              e.LitellmProvider,
			Mode:                  mode,
			CostPerQuery:          e.InputCostPerQuery,
			InputCostPerMTok:      perMTok(e.InputCostPerToken),
			OutputCostPerMTok:     perMTok(e.OutputCostPerToken),
			CacheReadCostPerMTok:  perMTok(e.CacheReadInputTokenCost),
			CacheWriteCostPerMTok: perMTok(e.CacheCreationInputTokenCost),
			InputModalities:       inputModalities(e),
			MaxInputTokens:        tokenLimit(e.MaxInputTokens),
			MaxOutputTokens:       tokenLimit(e.MaxOutputTokens),
			Metadata:              extraMetadata(e),
			HasCost:               e.InputCostPerToken != 0 || e.OutputCostPerToken != 0 || e.InputCostPerQuery != 0,
		})
	}
	return rows, malformed, nil
}

// --- models.dev ---
//
// Two shapes from the same project:
//
//   - api.json:   {provider: {id, api, models: {modelID: modelObject}}}
//   - models.json: {modelID: modelObject}   (flat, provider-agnostic)
//
// The model object is identical between them, so only the outer walk differs.
// Note what the flat form cannot supply: a provider. It is keyed by a name like
// "anthropic/claude-sonnet-5" that *embeds* a vendor, but that vendor is not a
// models.dev provider key, so it cannot be matched against a mapping entry's
// provider — which is why the flat form is read with an empty Provider and
// matched by key shape instead.

// modelsDevModel is the subset of a models.dev model object this converter
// consumes. Fields are pointers/absent-able where the upstream omits them.
type modelsDevModel struct {
	// Type is models.dev's model kind: absent (chat), "chat", "embedding",
	// "reranking", "decision", or one Arbiter cannot serve (image, video,
	// speech, transcription, realtime). It is the only source that states a
	// model's kind for our one-shot endpoints; LiteLLM's mode does the same.
	Type             string `json:"type"`
	Attachment       *bool  `json:"attachment"`
	Reasoning        *bool  `json:"reasoning"`
	ToolCall         *bool  `json:"tool_call"`
	StructuredOutput *bool  `json:"structured_output"`
	Temperature      *bool  `json:"temperature"`
	OpenWeights      *bool  `json:"open_weights"`
	Knowledge        string `json:"knowledge"`
	ReleaseDate      string `json:"release_date"`
	LastUpdated      string `json:"last_updated"`
	Modalities       *struct {
		Input  []string `json:"input"`
		Output []string `json:"output"`
	} `json:"modalities"`
	Limit *struct {
		Context int `json:"context"`
		Input   int `json:"input"`
		Output  int `json:"output"`
	} `json:"limit"`
	Cost *struct {
		Input      float64 `json:"input"`
		Output     float64 `json:"output"`
		CacheRead  float64 `json:"cache_read"`
		CacheWrite float64 `json:"cache_write"`
	} `json:"cost"`
}

type modelsDevProvider struct {
	ID     string                    `json:"id"`
	Name   string                    `json:"name"`
	Models map[string]modelsDevModel `json:"models"`
}

// readModelsDevAPI parses the provider-nested form (api.json). This is the one
// that carries cost, and the one whose provider keys line up with a mapping
// entry.
func readModelsDevAPI(r io.Reader) ([]modelRow, []string, error) {
	var providers map[string]modelsDevProvider
	if err := json.NewDecoder(r).Decode(&providers); err != nil {
		return nil, nil, fmt.Errorf("decode models.dev api: %w", err)
	}

	rows := make([]modelRow, 0, len(providers))
	for pkey, pv := range providers {
		for id, m := range pv.Models {
			if row, ok := modelsDevRow(id, pkey, m); ok {
				rows = append(rows, row)
			}
		}
	}
	return rows, nil, nil
}

// readModelsDevFlat parses the flat form (models.json), whose keys are already
// "<vendor>/<model>" — the shape an aggregator like omniroute names its models
// with. Provider is left empty because this file has none: see the note above.
func readModelsDevFlat(r io.Reader) ([]modelRow, []string, error) {
	var models map[string]modelsDevModel
	if err := json.NewDecoder(r).Decode(&models); err != nil {
		return nil, nil, fmt.Errorf("decode models.dev models: %w", err)
	}

	rows := make([]modelRow, 0, len(models))
	for id, m := range models {
		if row, ok := modelsDevRow(id, "", m); ok {
			rows = append(rows, row)
		}
	}
	return rows, nil, nil
}

// modelsDevRow converts one models.dev model object into a row.
//
// Costs here are ALREADY per million tokens, so they are used as-is — no
// perMTok. Scaling them would inflate every figure a millionfold, which is the
// most dangerous thing in this file.
func modelsDevRow(id, provider string, m modelsDevModel) (modelRow, bool) {
	// Only the kinds Arbiter serves are catalog rows. A model models.dev types
	// as image/video/speech/realtime has no endpoint here and its price is per
	// image or per second in many cases — same rule as the litellm reader.
	mode, ok := modelsDevMode(m.Type)
	if !ok {
		return modelRow{}, false
	}
	row := modelRow{
		Key:      id,
		Provider: provider,
		Mode:     mode,
		Metadata: modelsDevMetadata(m),
		// Also left in the metadata, which clients see on /models.
		ReleaseDate: m.ReleaseDate,
	}
	if m.Cost != nil {
		row.InputCostPerMTok = m.Cost.Input
		row.OutputCostPerMTok = m.Cost.Output
		row.CacheReadCostPerMTok = m.Cost.CacheRead
		row.CacheWriteCostPerMTok = m.Cost.CacheWrite
		// A cost block present but zero means "free", which is a real figure and
		// must survive as 0 rather than be treated as unknown.
		row.HasCost = true
	}
	if m.Limit != nil {
		// limit.input is the tighter of the two when present; context is the
		// window. Prefer input, since that is what a request can actually use.
		in := m.Limit.Input
		if in == 0 {
			in = m.Limit.Context
		}
		if in != 0 {
			row.MaxInputTokens = &in
		}
		if m.Limit.Output != 0 {
			out := m.Limit.Output
			row.MaxOutputTokens = &out
		}
	}
	if m.Modalities != nil {
		row.InputModalities = modelsDevModalities(m.Modalities.Input)
	}
	return row, true
}

// modelsDevMode maps models.dev's `type` onto a catalog mode and reports
// whether Arbiter can serve that kind at all. Absent/chat rows carry no mode —
// stating chat on every row would rewrite every existing catalog file. A kind
// Arbiter has no endpoint for (image, video, speech, transcription, realtime)
// is skipped rather than emitted as a chat row.
func modelsDevMode(t string) (string, bool) {
	switch t {
	case "", "chat":
		return "", true
	case "embedding":
		return config.ModeEmbedding, true
	case "reranking":
		return config.ModeRerank, true
	case "decision":
		return config.ModeDecisions, true
	default:
		return "", false
	}
}

// modelsDevModalities maps models.dev's vocabulary onto Arbiter's normalized
// one. models.dev lists "pdf" where the catalog says "file"; "audio" and
// "video" have no Arbiter home at all, so they are dropped from the modality
// list rather than invented into it.
//
// Text is not inferred: like the litellm path, a row with no modality
// information stays unknown rather than being asserted as text-only.
func modelsDevModalities(in []string) []string {
	var out []string
	for _, m := range in {
		switch m {
		case "text":
			out = append(out, "text")
		case "image":
			out = append(out, "image")
		case "pdf":
			out = append(out, "file")
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// modelsDevMetadata carries the models.dev flags that have no typed field, on
// the same rule as the litellm extras: nothing in Arbiter reads them, they exist
// for a client to see. Absent means absent.
func modelsDevMetadata(m modelsDevModel) map[string]interface{} {
	out := make(map[string]interface{})
	for key, v := range map[string]*bool{
		"attachment":        m.Attachment,
		"reasoning":         m.Reasoning,
		"tool_calling":      m.ToolCall,
		"structured_output": m.StructuredOutput,
		"temperature":       m.Temperature,
		"open_weights":      m.OpenWeights,
	} {
		if v != nil {
			out[key] = *v
		}
	}
	for key, v := range map[string]string{
		"knowledge":    m.Knowledge,
		"release_date": m.ReleaseDate,
		"last_updated": m.LastUpdated,
	} {
		if v != "" {
			out[key] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// sniffKind identifies a source file's shape from its content.
//
// Structural rather than name-based, because a downloaded file is called whatever
// the operator called it — guessing from a filename would misparse the first file
// that breaks the convention, and a misparse here is silent: wrong costs and
// wrong capabilities, with no error.
//
// The three shapes are distinguishable by what sits under a model entry:
//
//	litellm          flat map, entries carry "litellm_provider"
//	modelsdev-api    map of providers, each with a nested "models" object
//	modelsdev-models flat map, entries carry "modalities"
//
// Returns an error naming the shapes it knows when none match, rather than
// defaulting — a default here would pick the wrong parser for the next shape
// someone adds.
func sniffKind(data []byte) (sourceKind, error) {
	// Both flat shapes and the nested one are JSON objects; decode the top level
	// generically and look at ONE entry, since a nested provider map has many
	// top-level keys (one per provider), not one.
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return "", fmt.Errorf("not a JSON object: %w", err)
	}
	if len(top) == 0 {
		return "", fmt.Errorf("file contains no entries")
	}

	// Any entry works: within one file every entry has the same shape. Iterating
	// a map is random, so this takes whichever comes first — which is fine
	// precisely because the shapes are uniform per file.
	for _, raw := range top {
		var entry map[string]json.RawMessage
		if err := json.Unmarshal(raw, &entry); err != nil {
			continue
		}
		// Provider-nested: the entry has a "models" object of its own.
		if _, ok := entry["models"]; ok {
			return kindModelsDevAPI, nil
		}
		if _, ok := entry["litellm_provider"]; ok {
			return kindLitellm, nil
		}
		if _, ok := entry["modalities"]; ok {
			return kindModelsDev, nil
		}
	}
	return "", fmt.Errorf("cannot tell which source this is: expected entries carrying \"litellm_provider\" (kind litellm) or \"modalities\" (kind modelsdev-models), or a provider map whose entries carry a nested \"models\" (kind modelsdev-api); set kind: explicitly if the file is unusual")
}

// kindList renders the valid kind names for an error message, sorted so the
// message is stable.
func kindList() string {
	names := make([]string, 0, len(knownKinds))
	for k := range knownKinds {
		names = append(names, k)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// resolveSourcePath resolves a source path relative to the mapping file's
// directory, matching how model_catalog_file: resolves in Arbiter's config. An
// absolute path is used as-is.
func resolveSourcePath(mappingPath, sourcePath string) string {
	if filepath.IsAbs(sourcePath) {
		return sourcePath
	}
	return filepath.Join(filepath.Dir(mappingPath), sourcePath)
}

// sourceLabel renders a source for a skip message: the file's base name, so the
// message names something recognizable rather than a long path.
func sourceLabel(path string) string {
	if i := strings.LastIndex(path, string(filepath.Separator)); i >= 0 {
		return path[i+1:]
	}
	return path
}
