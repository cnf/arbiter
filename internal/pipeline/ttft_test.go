package pipeline

import (
	"context"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/upstream"
	"github.com/cnf/arbiter/pkg/types"
)

// pacedUpstream streams its events with a pause before each, so a test can
// tell "first token" apart from "stream finished" by wall clock.
type pacedUpstream struct {
	events []*types.NormalizedStreamEvent
	gaps   []time.Duration // pause before events[i]
}

func (u *pacedUpstream) Send(context.Context, types.Route, *types.NormalizedRequest) (*types.NormalizedResponse, error) {
	return &types.NormalizedResponse{}, nil
}

func (u *pacedUpstream) SendStream(context.Context, types.Route, *types.NormalizedRequest) (<-chan *types.NormalizedStreamEvent, <-chan error, error) {
	ch := make(chan *types.NormalizedStreamEvent)
	errCh := make(chan error, 1)
	go func() {
		for i, e := range u.events {
			time.Sleep(u.gaps[i])
			ch <- e
		}
		close(ch)
		errCh <- nil
	}()
	return ch, errCh, nil
}

func runPaced(t *testing.T, u *pacedUpstream) (ttft, latency int64) {
	t.Helper()
	w := &capturingWriter{}
	p := NewPipeline(
		nil, streamingNormalizer{model: "m-primary"}, fakeDenormalizer{},
		nil, &fakeRouter{}, u, testProviders(), nil, nil, nil,
		fakeLogger{}, time.Minute, nil, w, nil, nil, nil)
	out, err := p.Execute(context.Background(), []byte("stream please"), "openai", "t1", "")
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	for range out.(*upstream.StreamResponse).EventChan {
	}
	ev, ok := waitForEvent(w)
	if !ok {
		t.Fatal("streamed request was not recorded")
	}
	return ev.TTFTMs, ev.LatencyMs
}

// Time to first token (#67) is when the first generated content arrives —
// not message_start, which an upstream sends before the model has produced
// anything, and not the end of the stream.
func TestStreamRecordsTimeToFirstToken(t *testing.T) {
	u := &pacedUpstream{
		events: []*types.NormalizedStreamEvent{
			{Type: "message_start"},
			{Type: "content_block_delta", DeltaType: "reasoning_delta", Reasoning: "hmm"},
			{Type: "content_block_delta", DeltaType: "text_delta", TextDelta: "hi"},
			{Type: "message_stop"},
		},
		gaps: []time.Duration{0, 60 * time.Millisecond, 0, 150 * time.Millisecond},
	}
	ttft, latency := runPaced(t, u)
	if ttft < 60 || ttft >= 150 {
		t.Errorf("ttft = %dms, want >= 60 (first reasoning delta) and well under the stream's end", ttft)
	}
	if latency < 210 {
		t.Errorf("latency = %dms, want >= 210 (the whole stream)", latency)
	}
}

// A stream that produced no content has no first token: recorded as 0
// (stored NULL), never as the stream's total length.
func TestStreamWithoutContentHasNoTimeToFirstToken(t *testing.T) {
	u := &pacedUpstream{
		events: []*types.NormalizedStreamEvent{{Type: "message_start"}, {Type: "message_stop"}},
		gaps:   []time.Duration{0, 20 * time.Millisecond},
	}
	if ttft, _ := runPaced(t, u); ttft != 0 {
		t.Errorf("ttft = %dms, want 0 for a stream with no generated content", ttft)
	}
}

func TestTTFTMsMeasuresFromSend(t *testing.T) {
	arrival := time.Unix(1000, 0)
	sent := arrival.Add(400 * time.Millisecond) // classification + a failed fallback
	first := sent.Add(250 * time.Millisecond)
	if got := ttftMs(sent, arrival, first); got != 250 {
		t.Errorf("ttftMs = %d, want 250 (from the send, not arrival)", got)
	}
	if got := ttftMs(time.Time{}, arrival, first); got != 650 {
		t.Errorf("ttftMs without a send time = %d, want 650 (from arrival)", got)
	}
}
