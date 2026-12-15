package router

import (
	"testing"

	"github.com/cnf/arbiter/pkg/types"
)

func TestPolicyConditionMatchesWorkload(t *testing.T) {
	c := PolicyCondition{Workload: types.WorkloadAgentic}
	if !c.Matches(types.Signals{Workload: types.WorkloadAgentic}) {
		t.Error("want a match on equal workload")
	}
	if c.Matches(types.Signals{Workload: types.WorkloadOneShot}) {
		t.Error("want no match on a different workload")
	}
	if got := c.String(); got != `workload="agentic"` {
		t.Errorf("String() = %q", got)
	}
}
