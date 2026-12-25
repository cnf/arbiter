package store

import (
	"context"
	"fmt"
)

// LatencyMedian is the measured median time to first token for one
// provider/model pair over a window (#137), with the number of samples it
// rests on so a caller can decide whether there are enough to trust it.
type LatencyMedian struct {
	Provider string
	Model    string
	MedianMs int64
	Samples  int64
	// Failures counts the pair's failed calls in the window (#138), so a
	// member that never succeeds can be told apart from one never tried. A
	// call that another provider then answered counts too (#145).
	Failures int64
}

// modelFailedSQL is errorStatusSQL for a failure that says something about the
// model. Arbiter's own refusals do not (#145): a cooldown, a cap, or a request
// too long for every candidate. Its idle watchdog (504) does: the model
// stopped answering.
const modelFailedSQL = "(" + errorStatusSQL + " AND NOT (COALESCE(error_origin, '') = 'arbiter' AND status_code <> 504))"

// callFailedSQL is errorStatusSQL plus a classifier reply with nothing usable in
// it (#144), whose status is 200.
const callFailedSQL = "(" + errorStatusSQL + " OR unusable IS NOT NULL)"

// repeatArgs binds the same arguments for each of n query parts.
func repeatArgs(args []interface{}, n int) []interface{} {
	out := make([]interface{}, 0, len(args)*n)
	for i := 0; i < n; i++ {
		out = append(out, args...)
	}
	return out
}

// TTFTMedians returns the median time to first token per provider and model
// over the window's client traffic. Only rows that measured it count
// (streaming with output, #67); pairs with no measured row are absent rather
// than reported as 0. SQLite has no median aggregate, so the values are
// fetched and the median taken here.
func (r *Reader) TTFTMedians(ctx context.Context, w Window) ([]LatencyMedian, error) {
	where, args := w.tsClause("ts")
	return r.medians(ctx, "ttft medians", `
SELECT provider, model, ttft_ms, 0
FROM requests
WHERE `+where+` AND kind = 'client' AND ttft_ms IS NOT NULL AND ttft_ms > 0
UNION ALL
SELECT provider, model, 0, 1
FROM requests
WHERE `+where+` AND kind = 'client' AND stream AND `+modelFailedSQL+`
UNION ALL
SELECT provider, model, 0, 1
FROM failed_attempts
WHERE `+where+` AND stream AND NOT too_long`, repeatArgs(args, 3))
}

// WholeReplyMedians is TTFTMedians for calls that are not streamed: client
// requests (#146) and classifier calls. They have no time to first token, so
// it takes the median time from sending the call to having its whole reply.
// That is upstream_ms for a client request, whose latency_ms also counts
// classification and failed attempts, and latency_ms for a classifier call,
// which is timed per attempt. Failed calls are left out of the median, since a
// fast refusal is not a fast model; so is a classifier reply with nothing
// usable in it, which counts as a failure (#144).
func (r *Reader) WholeReplyMedians(ctx context.Context, w Window) ([]LatencyMedian, error) {
	where, args := w.tsClause("ts")
	const (
		calls = `(kind = 'classifier' OR (kind = 'client' AND NOT stream))`
		value = `CASE kind WHEN 'classifier' THEN latency_ms ELSE upstream_ms END`
	)
	return r.medians(ctx, "whole reply medians", `
SELECT provider, model, `+value+`, 0
FROM requests
WHERE `+where+` AND `+calls+` AND `+value+` > 0 AND NOT `+callFailedSQL+`
UNION ALL
SELECT provider, model, 0, 1
FROM requests
WHERE `+where+` AND `+calls+` AND (`+modelFailedSQL+` OR unusable IS NOT NULL)
UNION ALL
SELECT provider, model, 0, 1
FROM failed_attempts
WHERE `+where+` AND NOT stream AND NOT too_long`, repeatArgs(args, 3))
}

// medians groups (provider, model, value, failed) rows: a failed row counts
// as a failure, the rest are samples whose median is taken. A pair with only
// failures is reported with Samples 0.
func (r *Reader) medians(ctx context.Context, what, q string, args []interface{}) ([]LatencyMedian, error) {
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer func() { _ = rows.Close() }()

	type key struct{ provider, model string }
	samples := map[key][]int64{}
	failures := map[key]int64{}
	seen := map[key]bool{}
	var order []key
	for rows.Next() {
		var (
			k      key
			v      int64
			failed int64
		)
		if err := rows.Scan(&k.provider, &k.model, &v, &failed); err != nil {
			return nil, fmt.Errorf("scan %s: %w", what, err)
		}
		if !seen[k] {
			seen[k] = true
			order = append(order, k)
		}
		if failed != 0 {
			failures[k]++
			continue
		}
		samples[k] = append(samples[k], v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]LatencyMedian, 0, len(order))
	for _, k := range order {
		v := samples[k]
		out = append(out, LatencyMedian{Provider: k.provider, Model: k.model, MedianMs: median(v), Samples: int64(len(v)), Failures: failures[k]})
	}
	return out, nil
}
