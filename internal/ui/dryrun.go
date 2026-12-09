package ui

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/internal/pipeline"
	"github.com/cnf/arbiter/pkg/types"
)

// The dry-run form (#106): type a request, see what the live config does with
// it — which guardrails apply, what each classifier concludes, which rule
// matches and where the request would go. Nothing is sent upstream: llm and
// decisions classifiers answer with a label the user picks (or, left on
// "fallback", with their fallback classifier, as on a failed call).

// TraceFunc runs a dry run of req against cfg, with answers standing in for
// the model-backed classifiers (classifier name -> axis -> value). Supplied
// by cmd/arbiter, which owns the pipeline builders.
type TraceFunc func(ctx context.Context, cfg *config.Config, req *types.NormalizedRequest, answers map[string]map[string]string) (pipeline.Trace, error)

// dryRunForm is the form's state, echoed back with the result.
type dryRunForm struct {
	Model, System, User string
	Effort              string
	Tools, Image        bool
	// Supplied are the model-backed classifiers' questions and the user's
	// picks.
	Supplied []suppliedQuestion
}

// suppliedQuestion is one axis a model-backed classifier would answer.
type suppliedQuestion struct {
	Classifier string
	Axis       string
	Field      string   // form field name
	Options    []string // the labels it can answer with
	Picked     string   // "" = use fallback
	Escape     string   // the label meaning "none fits", if any
}

// dryRunResult is the traced outcome, ready to render.
type dryRunResult struct {
	Steps       []pipeline.TraceStep
	Classifiers []dryRunClassifier
	Classified  bool
	ByName      bool
	Signals     []string // final labels, "axis = value"
	Route       string
	Rationale   string
	Fallbacks   []string
	Error       string
	Stop        bool
}

type dryRunClassifier struct {
	Name, Type, Result string
	Skipped, Decisive  bool
	Supplied           bool
}

// suppliedQuestions lists, for each llm/decisions classifier, the axes it
// answers and the values it can pick from.
func suppliedQuestions(cfg *config.Config, r *http.Request) []suppliedQuestion {
	var out []suppliedQuestion
	for _, cc := range cfg.Classifiers {
		switch cc.Type {
		case "llm":
			axis := orDefault(cc.Axis, "domain")
			esc, _ := cc.Config["escape"].(string)
			out = append(out, newQuestion(cc.Name, axis, labelNames(cc.Config["labels"]), esc, r))
		case "decisions":
			qs, _ := cc.Config["questions"].(map[string]interface{})
			for _, qn := range sortedMapKeys(qs) {
				q, _ := qs[qn].(map[string]interface{})
				axis, _ := q["axis"].(string)
				qt, _ := q["type"].(string)
				esc, _ := q["escape"].(string)
				var opts []string
				switch qt {
				case "noul":
					v, _ := q["value"].(string)
					opts = []string{v}
				case "score":
					opts = levelNames(q["levels"])
				default:
					opts = labelNames(q["labels"])
				}
				out = append(out, newQuestion(cc.Name, axis, opts, esc, r))
			}
		}
	}
	return out
}

func newQuestion(name, axis string, opts []string, escape string, r *http.Request) suppliedQuestion {
	q := suppliedQuestion{Classifier: name, Axis: axis, Options: opts, Escape: escape,
		Field: "sup:" + name + ":" + axis}
	if r != nil {
		q.Picked = r.FormValue(q.Field)
	}
	return q
}

// answersFrom turns the picks into the tracer's answers map. A classifier
// with no pick on any axis is left out, so it answers with its fallback.
func answersFrom(qs []suppliedQuestion) map[string]map[string]string {
	out := map[string]map[string]string{}
	for _, q := range qs {
		if q.Picked == "" {
			continue
		}
		if out[q.Classifier] == nil {
			out[q.Classifier] = map[string]string{}
		}
		v := q.Picked
		if v == "(none fits)" {
			v = ""
		}
		out[q.Classifier][q.Axis] = v
	}
	return out
}

// buildDryRunRequest turns the form into a normalized first-turn request.
func buildDryRunRequest(f dryRunForm) *types.NormalizedRequest {
	content := []types.ContentBlock{types.TextBlock(f.User)}
	if f.Image {
		content = append(content, types.AttachmentImageBlock("image/png", "", "dry-run.png", false))
	}
	req := &types.NormalizedRequest{
		Model:        f.Model,
		SystemPrompt: f.System,
		Messages:     []types.Message{{Role: "user", Content: content}},
		OutputEffort: f.Effort,
	}
	if f.Tools {
		req.Tools = []types.Tool{{Name: "dry_run_tool", Description: "a tool, so the request offers tools"}}
	}
	return req
}

// runDryRun traces the form against cfg.
func (h *Handler) runDryRun(ctx context.Context, cfg *config.Config, f dryRunForm) dryRunResult {
	t, err := h.tracer(ctx, cfg, buildDryRunRequest(f), answersFrom(f.Supplied))
	if err != nil {
		return dryRunResult{Error: "could not build a dry-run pipeline: " + err.Error()}
	}
	res := dryRunResult{Steps: t.Steps, Classified: t.Classified, ByName: t.ByName, Stop: t.Stop}
	supplied := map[string]bool{}
	for name, a := range answersFrom(f.Supplied) {
		if len(a) > 0 {
			supplied[name] = true
		}
	}
	for _, tc := range t.Classifiers {
		cc := cfg.Classifiers[tc.Index]
		dc := dryRunClassifier{Name: cc.Name, Type: cc.Type, Skipped: tc.Skipped, Decisive: tc.Decisive}
		if cc.Type == "llm" || cc.Type == "decisions" {
			dc.Supplied = supplied[cc.Name]
		}
		switch {
		case tc.Skipped:
			dc.Result = "skipped: its label was already set (only_if_unset)"
		default:
			dc.Result = signalText(tc.Signals)
			if dc.Result == "" {
				dc.Result = "no label"
			}
			if (cc.Type == "llm" || cc.Type == "decisions") && !dc.Supplied {
				dc.Result += " (from its fallback; no answer supplied)"
			}
		}
		res.Classifiers = append(res.Classifiers, dc)
	}
	if t.Classified {
		if len(t.Classifiers) < len(cfg.Classifiers) {
			for _, cc := range cfg.Classifiers[len(t.Classifiers):] {
				res.Classifiers = append(res.Classifiers, dryRunClassifier{Name: cc.Name, Type: cc.Type, Skipped: true,
					Result: "did not run: an earlier decisive match ended classification"})
			}
		}
	}
	res.Signals = signalList(t.Signals)
	if t.Err != nil {
		res.Error = t.Err.Error()
		return res
	}
	res.Route = target(t.Route.Provider, t.Route.Model)
	res.Rationale = t.Route.Rationale
	for _, fb := range t.Route.Fallbacks {
		res.Fallbacks = append(res.Fallbacks, target(fb.Provider, fb.Model))
	}
	if sh := t.Route.Shaping; sh != nil {
		if sh.Effort.Set {
			res.Signals = append(res.Signals, "set effort = "+orDefault(sh.Effort.Value, "(none)"))
		}
		if sh.Thinking.Set {
			res.Signals = append(res.Signals, "set thinking = "+orDefault(sh.Thinking.Value, "(none)"))
		}
	}
	return res
}

func signalList(s types.Signals) []string {
	var out []string
	add := func(k, v string) {
		if v != "" {
			out = append(out, k+" = "+v)
		}
	}
	add("domain", s.Domain)
	add("difficulty", s.Difficulty)
	add("cost_class", s.CostClass)
	if len(s.RequiredCapabilities) > 0 {
		out = append(out, "capabilities = "+strings.Join(s.RequiredCapabilities, ", "))
	}
	if len(s.Tags) > 0 {
		out = append(out, "tags = "+strings.Join(s.Tags, ", "))
	}
	add("request_kind", s.RequestKind)
	add("effort (client)", s.ClientEffort)
	return out
}

func signalText(s types.Signals) string {
	return strings.Join(signalList(s), " · ")
}

// dryRunFormFrom reads the posted form.
func dryRunFormFrom(cfg *config.Config, r *http.Request) dryRunForm {
	return dryRunForm{
		Model:    strings.TrimSpace(r.FormValue("model")),
		System:   r.FormValue("system"),
		User:     r.FormValue("user"),
		Effort:   strings.TrimSpace(r.FormValue("effort")),
		Tools:    r.FormValue("tools") != "",
		Image:    r.FormValue("image") != "",
		Supplied: suppliedQuestions(cfg, r),
	}
}

// modelChoices lists the names a client can send, aliases first.
func modelChoices(cfg *config.Config) []string {
	var aliases, models []string
	for n := range cfg.Aliases {
		aliases = append(aliases, n)
	}
	sort.Strings(aliases)
	seen := map[string]bool{}
	for _, p := range cfg.Providers {
		for _, m := range p.Models {
			if !seen[m] {
				seen[m] = true
				models = append(models, m)
			}
		}
	}
	sort.Strings(models)
	return append(aliases, models...)
}

// DryRunHandler handles POST /admin/ui/config/dryrun: runs the form against
// the live config and returns the result fragment. GET renders the empty
// form fragment.
func (h *Handler) DryRunHandler(w http.ResponseWriter, r *http.Request) {
	cfg := h.cfg.Load()
	if cfg == nil || h.tracer == nil {
		h.fail(w, r, http.StatusServiceUnavailable, "dry run is not available")
		return
	}
	if err := r.ParseForm(); err != nil {
		h.fail(w, r, http.StatusBadRequest, "bad form: "+err.Error())
		return
	}
	view := dryRunView{Form: dryRunFormFrom(cfg, r), Models: modelChoices(cfg)}
	if r.Method == http.MethodPost {
		res := h.runDryRun(r.Context(), cfg, view.Form)
		view.Result = &res
	}
	// Always a fragment: the form posts with htmx and swaps its own body.
	h.exec(w, r, h.fragments, "fragments", "dryrun-body", view)
}

// dryRunView is the dry-run partial's data.
type dryRunView struct {
	Form   dryRunForm
	Models []string
	Result *dryRunResult
	// Note says where a prefilled form came from (#110).
	Note string
}

// prefillFrom fills the dry-run form from recorded request id (#110), so a
// trace starts from a real request rather than made-up text: the model the
// client asked for, its system prompt and first user message, its effort,
// and whether it offered tools or carried an image.
//
// The model is the alias the client named when there was one (alias_used),
// else the recorded model, which for a literal request is what the client
// sent. Variant suffixes on a literal model are not recoverable.
//
// Returns a note for the form: what was filled, or why something could not
// be (no such request, nothing captured).
func (h *Handler) prefillFrom(ctx context.Context, id int64) (dryRunForm, string) {
	var f dryRunForm
	if h.reader == nil {
		return f, "no event store, so no recorded request to start from"
	}
	row, ok, err := h.reader.GetRequest(ctx, id)
	if err != nil || !ok {
		return f, fmt.Sprintf("request %d not found", id)
	}
	f.Model = row.AliasUsed
	if f.Model == "" {
		f.Model = row.Model
	}
	f.Effort = row.ClientEffort
	note := fmt.Sprintf("filled from request %d", id)

	blocks, _, err := h.reader.ContentForRequest(ctx, id, true)
	if err != nil || len(blocks) == 0 {
		return f, note + "; no content was captured for it, so only the model and effort are filled"
	}
	firstUser := int64(-1)
	for _, b := range blocks {
		switch {
		case b.BlockType == "tool_def":
			f.Tools = true
		case b.Role == "system" && b.BlockType == "text" && f.System == "":
			f.System = b.Body
		case b.Role == "user" && b.BlockType == "attachment" && strings.Contains(b.Body, `"image/`):
			f.Image = true
		case b.Role == "user" && b.BlockType == "text":
			if firstUser < 0 || b.MsgIndex == firstUser {
				if firstUser < 0 {
					firstUser = b.MsgIndex
				}
				if f.User != "" {
					f.User += "\n"
				}
				f.User += b.Body
			}
		}
	}
	if f.User == "" {
		note += "; it has no user text"
	}
	return f, note + " (system prompt and first user message, as the client sent them)"
}
