package main

import (
	"context"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/internal/logging"
	"github.com/cnf/arbiter/internal/pipeline"
	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/pkg/types"
)

// dryRun is the admin UI's dry-run function (#106). It builds a pipeline from
// cfg with the same buildPipeline the server uses — so the trace follows the
// real classifiers, aliases and rules — but isolated from the live one:
//   - no store: nothing is recorded, no affinity pin is read or written, and a
//     rate_limit guardrail has no count source (it is skipped in a trace
//     anyway);
//   - its own cooldown store, so a provider cooling down on the live
//     pipeline does not change the answer, and nothing the trace does can
//     put one on cooldown;
//   - model-backed classifiers replaced by stand-ins answering with the
//     supplied labels, and the routed request never sent (Trace stops at the
//     route);
//   - no quota lookup (#90 phase 3), so a rule guarded on `quota_used_below`
//     is treated as unknown and skipped, same as it would be with no quota
//     source configured. A dry run deliberately does not read the live
//     tracker: its answer must not change with traffic;
//   - an empty usage ledger (#14), so budget caps and request limits never
//     apply, for the same reason.
//
// Building a pipeline per trace is cheap (no network, no store) and keeps a
// dry run from ever sharing mutable state with the serving pipeline.
func dryRun(ctx context.Context, cfg *config.Config, req *types.NormalizedRequest, answers map[string]map[string]string) (pipeline.Trace, error) {
	p, err := buildPipeline(cfg, logging.NewStdoutLogger("error"), store.NoopWriter{}, pipeline.NewCooldownStore(), nil, nil, nil)
	if err != nil {
		return pipeline.Trace{}, err
	}
	p.DryRunClassifiers(answers)
	return p.Trace(ctx, req), nil
}
