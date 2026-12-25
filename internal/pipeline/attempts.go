package pipeline

import (
	"time"

	"github.com/cnf/arbiter/pkg/types"
)

// attemptTrail follows one request across the candidates it is sent to, so
// what is recorded names the ones that were really called (#145).
type attemptTrail struct {
	last   types.Route // the candidate called last; zero when none was
	failed []types.FailedAttempt
}

// fail notes that cand was called and failed, taking took. Retries of the
// same pair add up to one failure: a short outage hitting every retry of one
// request is not several failures.
func (t *attemptTrail) fail(cand types.Route, err error, took time.Duration) {
	t.last = cand
	a := types.FailedAttempt{
		Provider:   cand.Provider,
		Model:      cand.Model,
		StatusCode: upstreamFailureStatus(err),
		LatencyMs:  took.Milliseconds(),
		Error:      err.Error(),
		TooLong:    isContextOverflow(err),
	}
	for i, f := range t.failed {
		if f.Provider == a.Provider && f.Model == a.Model {
			a.LatencyMs += f.LatencyMs
			t.failed[i] = a
			return
		}
	}
	t.failed = append(t.failed, a)
}

// served is the route returned when cand answered.
func (t *attemptTrail) served(cand types.Route) types.Route {
	return t.withFailed(cand)
}

// gaveUp is the route returned with an error: the candidate called last, or
// the zero Route when every one was skipped.
func (t *attemptTrail) gaveUp() types.Route {
	return t.withFailed(t.last)
}

// withFailed puts the other pairs that failed on r. r's own failures are left
// out: either a retry of it answered, or the request's row records it.
func (t *attemptTrail) withFailed(r types.Route) types.Route {
	r.Failed = nil
	for _, f := range t.failed {
		if f.Provider != r.Provider || f.Model != r.Model {
			r.Failed = append(r.Failed, f)
		}
	}
	return r
}

// failedOn says what a request that got no answer is recorded against, and
// its error_origin. last is what the send loop returned with err. When no
// candidate was called (each in cooldown, at a cap, or too small) that is the
// chosen route, and the refusal is Arbiter's own.
func failedOn(route, last types.Route, err error) (types.Route, string) {
	if last.Provider == "" {
		return route, "arbiter"
	}
	return last, refusalOrigin(err)
}
