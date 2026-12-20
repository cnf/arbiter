package classifier

import (
	"context"

	"github.com/cnf/arbiter/pkg/types"
)

// Supplied is the dry-run (#106) stand-in for a model-backed classifier
// (llm or decisions): instead of calling a model it returns the answer the
// user supplied, so a request can be traced through the pipeline without any
// upstream traffic. With no answer supplied it behaves as the real
// classifier does when its call fails: it defers to its fallback.
//
// It keeps the real classifier's only_if_unset gate, so the merge skips it in
// exactly the cases it would skip the real one.
type Supplied struct {
	name        string
	onlyIfUnset bool
	axes        []string
	// answers maps an axis to the supplied value. An empty value for a
	// scalar axis is an escape (fills the axis with "unmatched").
	answers  map[string]string
	fallback Classifier
}

// NewSupplied builds a stand-in that fills each axis in answers. axes are the
// axes the real classifier fills (for the only_if_unset gate); nil answers
// means "nothing supplied" and the fallback answers instead.
func NewSupplied(name string, axes []string, onlyIfUnset bool, answers map[string]string, fallback Classifier) *Supplied {
	return &Supplied{name: name, axes: axes, onlyIfUnset: onlyIfUnset, answers: answers, fallback: fallback}
}

// Name returns the classifier's configured name.
func (s *Supplied) Name() string { return s.name }

// FromFallback reports whether this stand-in had no supplied answer and so
// answered with its fallback.
func (s *Supplied) FromFallback() bool { return s.answers == nil }

func (s *Supplied) gated() bool        { return s.onlyIfUnset }
func (s *Supplied) gateAxes() []string { return s.axes }

// Classify returns the supplied answers at full confidence, or the
// fallback's answer when none were supplied.
func (s *Supplied) Classify(ctx context.Context, req *types.NormalizedRequest) (types.Signals, error) {
	if s.answers == nil {
		if s.fallback == nil {
			return types.Signals{}, nil
		}
		return s.fallback.Classify(ctx, req)
	}
	sig := types.Signals{Confidence: 1.0, AxisConfidence: map[string]float64{}}
	for axis, value := range s.answers {
		sig.AxisConfidence[axis] = 1.0
		fillAxis(&sig, axis, value)
	}
	return sig, nil
}

// DryRun returns cs with every model-backed classifier (llm, decisions)
// replaced by a Supplied stand-in, so classifying never calls a model.
// answers maps a classifier name to its supplied axis values; a classifier
// with no entry answers with its fallback, as the real one does when its
// call fails. A fallback that is itself model-backed (decisions may fall back
// to llm) is replaced the same way.
func DryRun(cs []Classifier, answers map[string]map[string]string) []Classifier {
	out := make([]Classifier, len(cs))
	for i, c := range cs {
		out[i] = dryRunOne(c, answers)
	}
	return out
}

func dryRunOne(c Classifier, answers map[string]map[string]string) Classifier {
	var name string
	switch m := c.(type) {
	case *LLMClassifier:
		name = m.name
	case *DecisionsClassifier:
		name = m.name
	default:
		return c
	}
	axes, onlyIfUnset, _ := Axes(c)
	fb := Fallback(c)
	if fb != nil {
		fb = dryRunOne(fb, answers)
	}
	return NewSupplied(name, axes, onlyIfUnset, answers[name], fb)
}

// Axes reports the axes a built model-backed classifier fills, for a
// dry-run stand-in. ok is false for any other classifier.
func Axes(c Classifier) (axes []string, onlyIfUnset bool, ok bool) {
	switch m := c.(type) {
	case *LLMClassifier:
		return []string{m.axis}, m.onlyIfUnset, true
	case *DecisionsClassifier:
		return m.gateAxes(), m.onlyIfUnset, true
	}
	return nil, false, false
}

// Fallback returns a built model-backed classifier's fallback.
func Fallback(c Classifier) Classifier {
	switch m := c.(type) {
	case *LLMClassifier:
		return m.fallback
	case *DecisionsClassifier:
		return m.fallback
	}
	return nil
}
