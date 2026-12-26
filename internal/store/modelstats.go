package store

import (
	"context"
	"fmt"
)

// ModelUsage is recorded traffic for one provider/model pair over a window,
// for the Models page. It is ByProvider's grouping with the columns that page
// shows and ByProvider's JSON shape does not carry (errors, cache tokens, the
// real/virtual split, TTFT, last seen) — a separate query rather than a
// widened ProviderStats, so /admin/stats/providers' JSON stays as it is.
type ModelUsage struct {
	Provider         string
	Model            string
	Requests         int64
	Errors           int64
	InputTokens      int64 // uncached, as in Measures
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	CostUSD          float64 // list price of everything counted
	RealCostUSD      float64 // the part actually paid (subscription rows are 0)
	AvgLatencyMs     int64
	// AvgTTFTMs averages only the rows that measured it (streaming with
	// output); 0 when none did.
	AvgTTFTMs int64
	LastSeen  string
}

// Measures is the usage as the counter set the other pages use, so cache hit
// has one definition.
func (u ModelUsage) Measures() Measures {
	return Measures{
		Requests: u.Requests, CostUSD: u.CostUSD, RealCostUSD: u.RealCostUSD,
		Tokens:      u.InputTokens + u.OutputTokens + u.CacheReadTokens + u.CacheWriteTokens,
		InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
		CacheReadTokens: u.CacheReadTokens, CacheWriteTokens: u.CacheWriteTokens,
		Errors: u.Errors, AvgLatencyMs: u.AvgLatencyMs,
	}
}

// ModelUsage groups a window's client traffic by provider and model.
func (r *Reader) ModelUsage(ctx context.Context, w Window) ([]ModelUsage, error) {
	return r.modelUsage(ctx, w, "client")
}

// ClassifierUsage is ModelUsage over classifier calls (#138), kept apart so
// the client figures stay what the client asked for. A model used only by a
// classifier otherwise reads as idle on the Models page.
func (r *Reader) ClassifierUsage(ctx context.Context, w Window) ([]ModelUsage, error) {
	return r.modelUsage(ctx, w, "classifier")
}

func (r *Reader) modelUsage(ctx context.Context, w Window, kind string) ([]ModelUsage, error) {
	where, args := w.tsClause("ts")
	q := `
SELECT
    provider,
    model,
    COUNT(*),
    CAST(COALESCE(SUM(CASE WHEN ` + callFailedSQL + ` THEN 1 ELSE 0 END), 0) AS INTEGER),
    CAST(COALESCE(SUM(` + uncachedInputSQL + `), 0) AS INTEGER),
    CAST(COALESCE(SUM(output_tokens), 0)      AS INTEGER),
    CAST(COALESCE(SUM(cache_read_tokens), 0)  AS INTEGER),
    CAST(COALESCE(SUM(cache_write_tokens), 0) AS INTEGER),
    COALESCE(SUM(cost_usd), 0),
    COALESCE(SUM(` + realCostSQL + `), 0),
    CAST(COALESCE(AVG(latency_ms), 0)         AS INTEGER),
    CAST(COALESCE(AVG(ttft_ms), 0)            AS INTEGER),
    MAX(ts)
FROM requests
WHERE ` + where + ` AND kind = ?
GROUP BY provider, model`

	rows, err := r.db.QueryContext(ctx, q, append(args, kind)...)
	if err != nil {
		return nil, fmt.Errorf("model usage: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := []ModelUsage{}
	for rows.Next() {
		var (
			u    ModelUsage
			last interface{}
		)
		if err := rows.Scan(&u.Provider, &u.Model, &u.Requests, &u.Errors,
			&u.InputTokens, &u.OutputTokens, &u.CacheReadTokens, &u.CacheWriteTokens,
			&u.CostUSD, &u.RealCostUSD, &u.AvgLatencyMs, &u.AvgTTFTMs, &last); err != nil {
			return nil, fmt.Errorf("scan model usage: %w", err)
		}
		u.LastSeen = formatTime(last)
		out = append(out, u)
	}
	return out, rows.Err()
}
