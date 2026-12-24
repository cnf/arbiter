package pipeline

import (
	"context"
	"errors"
	"time"

	"github.com/cnf/arbiter/internal/classifier"
	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// Dry-run (#106): what the pipeline would do with a request, without sending
// anything upstream.
//
// Trace runs the request through this pipeline's own code — pre-guardrails,
// resolveRoute (literal model, alias, classify + rules), the router — so the
// answer is the one the real request path would reach, not a re-derivation
// that could drift from it. What a dry-run must not do is cut out:
//   - no upstream call: model-backed classifiers are replaced by the caller
//     (see DryRunClassifiers in cmd/arbiter) with stand-ins that return a
//     label the user supplied; the routed request itself is never sent;
//   - no recording: the store is a no-op writer;
//   - no conversation pin: a dry-run is always a first turn, so it neither
//     reads nor writes affinity pins;
//   - no side effects in guardrails: rate_limit is not counted against (see
//     TraceStep), unpin has no pin store to clear.

// TraceStep is one stage of a traced request.
type TraceStep struct {
	Stage  string // guardrail, classifier, route, ...
	Name   string
	Result string // what happened, one line
	Skip   bool   // the stage did not apply / did not run
}

// TraceClassifier is one classifier's part in the merge.
type TraceClassifier struct {
	Index    int
	Skipped  bool // only_if_unset: its axis was already set
	Decisive bool // a decisive match ended classification here
	Signals  types.Signals
}

// Trace is the result of a dry run.
type Trace struct {
	Steps       []TraceStep
	Classifiers []TraceClassifier
	// Classified is true when the classifiers ran. A request naming a real
	// model is classified too (for the record) on its first turn, so this
	// alone does not say whether the labels chose the route; ByName does.
	Classified bool
	// ByName is true when the model name decided the route by itself (a real
	// model, or a pinned/group alias): no rule was consulted.
	ByName  bool
	Signals types.Signals
	Route   types.Route
	// Err is the refusal or routing error the request would get, if any.
	Err error
	// Stop is true when Err is a configured refusal (a stop rule).
	Stop bool
}

// DryRunClassifiers replaces every model-backed classifier with a stand-in
// returning the supplied answers (see classifier.DryRun). Call it on a
// pipeline built for a dry run, never on the serving one.
func (p *Pipeline) DryRunClassifiers(answers map[string]map[string]string) {
	p.classifiers = classifier.DryRun(p.classifiers, answers)
}

// Trace runs req as a first-turn request and reports what happens. req is
// modified (guardrails apply to it), so pass a fresh one.
func (p *Pipeline) Trace(ctx context.Context, req *types.NormalizedRequest) Trace {
	var t Trace
	req.ClientSystemPrompt = req.SystemPrompt
	req.PromptHash = PromptHash(req.SystemPrompt)

	for _, g := range p.preGuardrails {
		name := g.Name()
		if _, counts := g.(dryRunSkip); counts {
			t.Steps = append(t.Steps, TraceStep{Stage: "guardrail", Name: name, Skip: true,
				Result: "not evaluated in a dry run (it counts real traffic)"})
			continue
		}
		if !g.ShouldRun(req) {
			t.Steps = append(t.Steps, TraceStep{Stage: "guardrail", Name: name, Skip: true, Result: "does not apply to this request"})
			continue
		}
		before := req.SystemPrompt + "\x00" + types.FirstUserText(req)
		mutated, err := g.ApplyPre(ctx, req)
		if err != nil {
			t.Steps = append(t.Steps, TraceStep{Stage: "guardrail", Name: name, Result: "refuses the request: " + err.Error()})
			t.Err = err
			return t
		}
		req = mutated
		result := "passes, no change"
		if req.SystemPrompt+"\x00"+types.FirstUserText(req) != before {
			result = "changes the request"
		}
		t.Steps = append(t.Steps, TraceStep{Stage: "guardrail", Name: name, Result: result})
	}

	req.KnownInputTokens = 0
	p.classifyObserver = func(s classifier.MergeStep) {
		t.Classified = true
		t.Classifiers = append(t.Classifiers, TraceClassifier{Index: s.Index, Skipped: s.Skipped, Decisive: s.Decisive, Signals: s.Signals})
	}
	defer func() { p.classifyObserver = nil }()

	if _, literal := p.literalModelRoute(req.Model); literal {
		t.ByName = true
	} else if p.aliasResolver != nil && p.aliasResolver.HasPublic(req.Model) {
		if _, force := p.aliasResolver.Force(req.Model); !force {
			t.ByName = true
		}
	}

	// hasKey=false: a dry run is a first turn, so no affinity pin is read.
	route, sig, err := p.resolveRoute(ctx, req, false, req.PromptHash, time.Now().UTC(), req.OutputEffort)
	t.Signals = sig
	if err != nil {
		t.Err = err
		var stop *arbitererrors.StopError
		t.Stop = errors.As(err, &stop)
		return t
	}
	t.Route = route
	return t
}

// dryRunSkip is implemented by a guardrail whose decision depends on real
// traffic (rate_limit counts recorded requests). A dry run reports it as not
// evaluated rather than adding to, or reading, the live count.
type dryRunSkip interface {
	DryRunSkip()
}
