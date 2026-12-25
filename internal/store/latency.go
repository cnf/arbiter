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
}

// TTFTMedians returns the median time to first token per provider and model
// over the window's client traffic. Only rows that measured it count
// (streaming with output, #67); pairs with no measured row are absent rather
// than reported as 0. SQLite has no median aggregate, so the values are
// fetched and the median taken here.
func (r *Reader) TTFTMedians(ctx context.Context, w Window) ([]LatencyMedian, error) {
	where, args := w.tsClause("ts")
	return r.medians(ctx, "ttft medians", `
SELECT provider, model, ttft_ms
FROM requests
WHERE `+where+` AND kind = 'client' AND ttft_ms IS NOT NULL AND ttft_ms > 0`, args)
}

// ClassifierLatencyMedians is TTFTMedians for classifier calls, which are not
// streamed and so have no time to first token: it takes the median total
// latency instead. A classifier answer is short, so total latency is a fair
// stand-in. Failed calls are left out, since a fast refusal is not a fast
// model.
func (r *Reader) ClassifierLatencyMedians(ctx context.Context, w Window) ([]LatencyMedian, error) {
	where, args := w.tsClause("ts")
	return r.medians(ctx, "classifier latency medians", `
SELECT provider, model, latency_ms
FROM requests
WHERE `+where+` AND kind = 'classifier' AND latency_ms > 0 AND NOT `+errorStatusSQL, args)
}

// medians groups (provider, model, value) rows and takes each group's median.
func (r *Reader) medians(ctx context.Context, what, q string, args []interface{}) ([]LatencyMedian, error) {
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer func() { _ = rows.Close() }()

	type key struct{ provider, model string }
	samples := map[key][]int64{}
	var order []key
	for rows.Next() {
		var (
			k key
			v int64
		)
		if err := rows.Scan(&k.provider, &k.model, &v); err != nil {
			return nil, fmt.Errorf("scan %s: %w", what, err)
		}
		if _, seen := samples[k]; !seen {
			order = append(order, k)
		}
		samples[k] = append(samples[k], v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]LatencyMedian, 0, len(order))
	for _, k := range order {
		v := samples[k]
		out = append(out, LatencyMedian{Provider: k.provider, Model: k.model, MedianMs: median(v), Samples: int64(len(v))})
	}
	return out, nil
}
