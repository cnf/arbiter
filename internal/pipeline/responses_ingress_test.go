package pipeline

import (
	"context"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/translator"
	"github.com/cnf/arbiter/pkg/types"
)

// A /v1/responses request (#20) runs the ordinary pipeline: it is routed,
// sent upstream in the provider's own wire format, and recorded with format
// "responses" so the UI can tell Codex traffic apart. The normalized reply
// comes back for the HTTP layer to render as Responses items.
func TestResponsesRequestRunsThePipeline(t *testing.T) {
	up := &fakeUpstream{resp: &types.NormalizedResponse{Content: []types.ContentBlock{types.TextBlock("ok")}}}
	w := &capturingWriter{}
	tr := translator.NewDefaultTranslator()
	p := NewPipeline(tr, tr, tr, nil, &fakeRouter{}, up, testProviders(), nil, nil, nil,
		fakeLogger{}, time.Minute, nil, w, nil, nil, nil)

	body := []byte(`{"model":"m-primary","instructions":"be brief","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}]}`)
	out, err := p.Execute(context.Background(), body, "responses", "t1", "")
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if _, ok := out.(*types.NormalizedResponse); !ok {
		t.Fatalf("reply = %T, want the normalized response for the HTTP layer to render", out)
	}
	if len(up.calls) != 1 {
		t.Fatalf("upstream calls = %v, want one", up.calls)
	}
	ev, ok := waitForEvent(w)
	if !ok {
		t.Fatal("request was not recorded")
	}
	if ev.Format != "responses" {
		t.Errorf("recorded format = %q, want responses", ev.Format)
	}
}
