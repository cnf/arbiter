package pipeline

import (
	"github.com/cnf/arbiter/pkg/types"
)

// attemptTrail follows one request across the candidates it is sent to, so
// what is recorded names the ones that were really called (#145).
type attemptTrail struct {
	last types.Route // the candidate called last; zero when none was
}

// fail notes that cand was called and failed.
func (t *attemptTrail) fail(cand types.Route) {
	t.last = cand
}

// gaveUp is the route returned with an error: the candidate called last, or
// the zero Route when every one was skipped.
func (t *attemptTrail) gaveUp() types.Route {
	return t.last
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
