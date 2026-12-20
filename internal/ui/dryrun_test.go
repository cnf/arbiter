package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/internal/pipeline"
	"github.com/cnf/arbiter/pkg/types"
)

// The form posts the request and the supplied labels to the tracer, and
// renders what the trace found.
func TestDryRunHandler(t *testing.T) {
	cfg := loadFlowConfig(t, strings.Replace(flowYAML, "session_affinity:", `  - name: judge
    type: llm
    axis: difficulty
    config:
      model: haiku
      labels: [easy, hard]
      fallback: kw
session_affinity:`, 1))
	var gotReq *types.NormalizedRequest
	var gotAnswers map[string]map[string]string
	h := newTestHandler()
	h.SetConfig(cfg)
	h.SetTracer(func(_ context.Context, _ *config.Config, req *types.NormalizedRequest, answers map[string]map[string]string) (pipeline.Trace, error) {
		gotReq, gotAnswers = req, answers
		return pipeline.Trace{
			Classified:  true,
			Classifiers: []pipeline.TraceClassifier{{Index: 0, Signals: types.Signals{Domain: "code"}}},
			Signals:     types.Signals{Domain: "code", Difficulty: "hard"},
			Route:       types.Route{Provider: "claude", Model: "opus", Rationale: "policy router \"main\": always"},
		}, nil
	})

	// The config page carries the form, with a picker for the llm classifier.
	page := serve(t, h, "GET", "/admin/ui/config", false).Body.String()
	for _, want := range []string{"try a request", `name="sup:judge:difficulty"`, `<option value="hard"`} {
		if !strings.Contains(page, want) {
			t.Errorf("config page missing %q", want)
		}
	}

	form := url.Values{"model": {"coding"}, "user": {"refactor this"}, "tools": {"on"}, "sup:judge:difficulty": {"hard"}}
	req := httptest.NewRequest("POST", "/admin/ui/config/dryrun", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	h.DryRunHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if gotReq == nil || gotReq.Model != "coding" || types.FirstUserText(gotReq) != "refactor this" || len(gotReq.Tools) != 1 {
		t.Errorf("tracer got the wrong request: %+v", gotReq)
	}
	if gotAnswers["judge"]["difficulty"] != "hard" {
		t.Errorf("supplied answer not passed: %v", gotAnswers)
	}
	body := rec.Body.String()
	for _, want := range []string{"claude / opus", "difficulty = hard", `id="dryrun-body"`, "kw"} {
		if !strings.Contains(body, want) {
			t.Errorf("result missing %q:\n%s", want, body)
		}
	}
}

// "none fits" is passed as an escape (empty value); "use its fallback" is
// not passed at all.
func TestDryRunAnswers(t *testing.T) {
	got := answersFrom([]suppliedQuestion{
		{Classifier: "a", Axis: "domain", Picked: "(none fits)"},
		{Classifier: "b", Axis: "domain", Picked: ""},
	})
	if v, ok := got["a"]["domain"]; !ok || v != "" {
		t.Errorf("none fits should be an empty (escape) answer: %v", got)
	}
	if _, ok := got["b"]; ok {
		t.Errorf("no pick should leave the classifier on its fallback: %v", got)
	}
}
