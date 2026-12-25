package pipeline

import (
	"testing"
	"time"

	"github.com/cnf/arbiter/pkg/types"
)

// The unusable mark reaches the stored row (#144).
func TestUnusableClassifierCallIsRecorded(t *testing.T) {
	p, w := attemptsPipeline(&fakeUpstream{}, false)
	p.recordClassifierCalls(&types.NormalizedRequest{TraceID: "t"}, types.Signals{ClassifierCalls: []*types.ClassifierCallInfo{
		{Provider: "primary", Model: "m", StatusCode: 200, Error: "nothing usable", Unusable: true},
		{Provider: "primary", Model: "m", StatusCode: 200},
	}}, time.Now())
	evs := w.snapshot()
	if len(evs) != 2 || !evs[0].Unusable || evs[1].Unusable {
		t.Errorf("recorded %+v, want the first unusable and the second not", evs)
	}
}
