package pipeline

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/guardrail"
	"github.com/cnf/arbiter/internal/translator"
	"github.com/cnf/arbiter/internal/upstream"
	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

func postRule(t *testing.T, match, action, replacement string) guardrail.PostGuardrail {
	t.Helper()
	g, err := guardrail.NewResponseRewriteGuardrail("post", match, "regex", action, replacement, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func postPipeline(n translator.Normalizer, u upstream.Client, w *capturingRecorder, gs ...guardrail.PostGuardrail) *Pipeline {
	p := NewPipeline(
		nil, n, fakeDenormalizer{},
		nil, &fakeRouter{}, u, testProviders(), nil, nil, gs,
		fakeLogger{}, time.Minute, nil, w, catalogLookup(), nil, nil)
	p.SetCaptureContent(true)
	return p
}

// secretStream says "the secret is out" with the match split over two events,
// between reasoning and a tool call.
func secretStream() *sequenceUpstream {
	return &sequenceUpstream{events: []*types.NormalizedStreamEvent{
		{Type: "message_start", InputTokens: 1000},
		{Type: "content_block_delta", DeltaType: "reasoning_delta", Reasoning: "secret plan"},
		{Type: "content_block_delta", DeltaType: "text_delta", TextDelta: "the sec"},
		{Type: "content_block_delta", DeltaType: "text_delta", TextDelta: "ret is out"},
		{Type: "content_block_delta", DeltaType: "tool_use_delta", ToolCallID: "c1", ToolCallName: "run", ToolCallArgs: `{"a":1}`},
		{Type: "message_stop", MessageStopReason: "tool_use"},
		{Type: "usage", InputTokens: 1000, OutputTokens: 100},
	}}
}

func TestPostGuardrailRefusalIsRecorded(t *testing.T) {
	plain := &fakeUpstream{resp: &types.NormalizedResponse{
		Content: []types.ContentBlock{types.TextBlock("the secret is out")},
		Usage:   types.Usage{InputTokens: 1000, OutputTokens: 100},
	}}
	cases := []struct {
		name string
		n    translator.Normalizer
		u    upstream.Client
	}{
		{"not streamed", fakeNormalizer{model: "m-primary"}, plain},
		{"streamed", streamingNormalizer{model: "m-primary"}, secretStream()},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := &capturingRecorder{}
			p := postPipeline(c.n, c.u, w, postRule(t, "secret", "block", ""))
			out, err := p.Execute(context.Background(), []byte("q"), "openai", "t1", "")
			if err == nil || out != nil {
				t.Fatalf("Execute = %v, %v, want only a refusal", out, err)
			}
			if got := arbitererrors.StatusFor(err); got != 403 {
				t.Errorf("client status = %d, want 403", got)
			}
			if len(w.events) != 1 {
				t.Fatalf("recorded %d rows, want 1", len(w.events))
			}
			ev := w.events[0]
			if ev.StatusCode != 403 || ev.Error == "" || ev.ErrorOrigin != "arbiter" {
				t.Errorf("outcome = %d %q %q, want 403, an error, arbiter", ev.StatusCode, ev.Error, ev.ErrorOrigin)
			}
			if ev.Provider != "primary" || ev.Usage.OutputTokens != 100 || ev.Usage.CostUSD <= 0 {
				t.Errorf("the paid call is not on the row: provider %q usage %+v", ev.Provider, ev.Usage)
			}
			if ev.Content == nil || len(ev.Content.Response) == 0 {
				t.Error("the refused reply was not captured")
			}
		})
	}
}

func TestPostGuardrailRewritesHeldStream(t *testing.T) {
	for _, c := range []struct{ action, replacement, match, want string }{
		{"replace", "[gone]", "secret", "the [gone] is out"},
		{"strip", "", ".+", ""},
	} {
		t.Run(c.action, func(t *testing.T) {
			w := &capturingRecorder{}
			p := postPipeline(streamingNormalizer{model: "m-primary"}, secretStream(), w, postRule(t, c.match, c.action, c.replacement))
			out, err := p.Execute(context.Background(), []byte("q"), "openai", "t1", "")
			if err != nil {
				t.Fatal(err)
			}
			var text, reasoning, args, stop string
			var tokens int
			for evt := range out.(*upstream.StreamResponse).EventChan {
				text += evt.TextDelta
				reasoning += evt.Reasoning
				args += evt.ToolCallArgs
				stop += evt.MessageStopReason
				tokens = max(tokens, evt.OutputTokens)
			}
			if text != c.want {
				t.Errorf("text = %q, want %q", text, c.want)
			}
			if reasoning != "secret plan" || args != `{"a":1}` || stop != "tool_use" || tokens != 100 {
				t.Errorf("other events changed: reasoning %q args %q stop %q tokens %d", reasoning, args, stop, tokens)
			}
			var stored string
			for _, b := range w.events[0].Content.Response {
				if b.Kind == "text" {
					stored += string(b.Body)
				}
			}
			if stored != c.want {
				t.Errorf("stored text = %q, want what the client got, %q", stored, c.want)
			}
		})
	}
}

func TestHeldStreamThatBreaksOffIsAnError(t *testing.T) {
	w := &capturingRecorder{}
	u := &fakeUpstream{streamTermErr: errors.New("connection reset")}
	p := postPipeline(streamingNormalizer{model: "m-primary"}, u, w, postRule(t, "secret", "strip", ""))
	_, err := p.Execute(context.Background(), []byte("q"), "openai", "t1", "")
	if err == nil || arbitererrors.StatusFor(err) != 502 {
		t.Fatalf("err = %v, want a 502", err)
	}
	if len(w.events) != 1 || w.events[0].StatusCode != 502 || w.events[0].ErrorOrigin != "upstream" {
		t.Errorf("rows = %+v, want one upstream 502", w.events)
	}
}

// Without post-guardrails the first event must arrive while the model is still
// writing.
func TestStreamIsNotHeldWithoutPostGuardrails(t *testing.T) {
	u := &openStream{events: make(chan *types.NormalizedStreamEvent, 1), errs: make(chan error, 1)}
	u.events <- &types.NormalizedStreamEvent{Type: "message_start"}
	p := postPipeline(streamingNormalizer{model: "m-primary"}, u, &capturingRecorder{})
	p.SetReplyFlaggers(phraseFlagger(t)) // only looks, so it must not hold either
	out, err := p.Execute(context.Background(), []byte("q"), "openai", "t1", "")
	if err != nil {
		t.Fatal(err)
	}
	ch := out.(*upstream.StreamResponse).EventChan
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("no event before the stream ended")
	}
	close(u.events)
	u.errs <- nil
	for range ch {
	}
}

// openStream is a stream the test ends itself.
type openStream struct {
	fakeUpstream
	events chan *types.NormalizedStreamEvent
	errs   chan error
}

func (u *openStream) SendStream(context.Context, types.Route, *types.NormalizedRequest) (<-chan *types.NormalizedStreamEvent, <-chan error, error) {
	return u.events, u.errs, nil
}

func phraseFlagger(t *testing.T) guardrail.ReplyFlagger {
	t.Helper()
	f, err := guardrail.NewResponseFlagGuardrail("own", []string{"secret"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// #165: the flags are on the row and describe what the model said, also when a
// post-guardrail then removes it. The excerpt follows content capture.
func TestReplyFlagsAreRecorded(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, capture := range []bool{false, true} {
			w := &capturingRecorder{}
			var n translator.Normalizer = streamingNormalizer{model: "m-primary"}
			var u upstream.Client = secretStream()
			if !stream {
				n = fakeNormalizer{model: "m-primary"}
				u = &fakeUpstream{resp: &types.NormalizedResponse{Content: []types.ContentBlock{
					{Type: "thinking", Text: "secret plan"}, types.TextBlock("the secret is out")}}}
			}
			p := postPipeline(n, u, w, postRule(t, "secret", "strip", ""))
			p.SetReplyFlaggers(phraseFlagger(t))
			p.SetCaptureContent(capture)
			if _, err := p.Execute(context.Background(), []byte("q"), "openai", "t1", ""); err != nil {
				t.Fatal(err)
			}
			flags := w.events[0].Flags
			if len(flags) != 2 || flags[0].Place != "reasoning" || flags[1].Place != "text" {
				t.Fatalf("stream %v: flags = %+v, want reasoning and text", stream, flags)
			}
			if got := flags[1].Excerpt != ""; got != capture {
				t.Errorf("stream %v, capture %v: excerpt = %q", stream, capture, flags[1].Excerpt)
			}
		}
	}
}
