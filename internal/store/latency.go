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
	// member that never succeeds can be told apart from one never tried.
	Failures int64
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
WHERE `+where+` AND kind = 'client' AND stream AND `+errorStatusSQL, append(args, args...))
}

// NonStreamedMedians is TTFTMedians for client requests that were not
// streamed (#146). They have no time to first token, so it takes the median
// time at the provider that answered (upstream_ms). Failures are split the
// same way: each ranking counts the requests sent its way only.
func (r *Reader) NonStreamedMedians(ctx context.Context, w Window) ([]LatencyMedian, error) {
	where, args := w.tsClause("ts")
	return r.medians(ctx, "non-streamed medians", `
SELECT provider, model, upstream_ms, 0
FROM requests
WHERE `+where+` AND kind = 'client' AND NOT stream AND upstream_ms > 0 AND NOT `+errorStatusSQL+`
UNION ALL
SELECT provider, model, 0, 1
FROM requests
WHERE `+where+` AND kind = 'client' AND NOT stream AND `+errorStatusSQL, append(args, args...))
}

// ClassifierLatencyMedians is TTFTMedians for classifier calls, which are not
// streamed and so have no time to first token: it takes the median total
// latency instead. A classifier answer is short, so total latency is a fair
// stand-in. Failed calls are left out, since a fast refusal is not a fast
// model.
func (r *Reader) ClassifierLatencyMedians(ctx context.Context, w Window) ([]LatencyMedian, error) {
	where, args := w.tsClause("ts")
	return r.medians(ctx, "classifier latency medians", `
SELECT provider, model, latency_ms, 0
FROM requests
WHERE `+where+` AND kind = 'classifier' AND latency_ms > 0 AND NOT `+errorStatusSQL+`
UNION ALL
SELECT provider, model, 0, 1
FROM requests
WHERE `+where+` AND kind = 'classifier' AND `+errorStatusSQL, append(args, args...))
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
