package classifier

import (
	"context"
	"testing"
	"time"

	"github.com/cnf/arbiter/pkg/types"
)

// captureUpstream records the request each classification call sent.
type captureUpstream struct {
	fakeUpstream
	sent []*types.NormalizedRequest
}

func (c *captureUpstream) Send(ctx context.Context, route types.Route, req *types.NormalizedRequest) (*types.NormalizedResponse, error) {
	cp := *req
	c.sent = append(c.sent, &cp)
	return c.fakeUpstream.Send(ctx, route, req)
}

// A classifier's `set:` must ride on its own call: a model that thinks by
// default (Haiku 5.5) otherwise spends the 16-token budget thinking and
// replies with no label at all.
func TestLLMClassifierSendsItsShaping(t *testing.T) {
	u := &captureUpstream{fakeUpstream: fakeUpstream{responses: map[string]*types.NormalizedResponse{"primary": reply("chat")}}}
	shaping := &types.ReasoningShaping{Thinking: types.ShapeKnob{Set: true, Value: "disabled", Rule: `classifier "t"`}}
	c := NewLLMClassifier("t", AxisDomain, pinnedResolver(), &Target{Alias: "classify"}, u, testProviders(), bareLabels, "", "", fakeHeuristic{domain: "code_generation"}, time.Second).WithShaping(shaping)

	if _, err := c.Classify(context.Background(), testReq()); err != nil {
		t.Fatalf("Classify: %v", err)
	}
	if len(u.sent) != 1 {
		t.Fatalf("sent %d calls, want 1", len(u.sent))
	}
	if u.sent[0].Shaping != shaping {
		t.Errorf("call shaping = %+v, want the classifier's own", u.sent[0].Shaping)
	}
}

// No `set:` means the call carries no shaping — the pre-existing request,
// unchanged.
func TestLLMClassifierWithoutShapingSendsNone(t *testing.T) {
	u := &captureUpstream{fakeUpstream: fakeUpstream{responses: map[string]*types.NormalizedResponse{"primary": reply("chat")}}}
	c := NewLLMClassifier("t", AxisDomain, pinnedResolver(), &Target{Alias: "classify"}, u, testProviders(), bareLabels, "", "", fakeHeuristic{domain: "code_generation"}, time.Second)

	if _, err := c.Classify(context.Background(), testReq()); err != nil {
		t.Fatalf("Classify: %v", err)
	}
	if len(u.sent) != 1 || u.sent[0].Shaping != nil {
		t.Fatalf("sent = %+v, want one call with no shaping", u.sent)
	}
}
