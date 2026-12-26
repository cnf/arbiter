package store

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
)

// SessionStats is the transcript overview's whole-session numbers (#94).
//
// Turns and Errors count client rows only, the same unit as SessionTotals and
// the transcript list. Measures (cost, tokens, cache) cover every row in the
// session, internal calls included, for the reason SessionTotals gives: a
// classifier call is real spend.
type SessionStats struct {
	Turns    int64
	Errors   int64
	Internal int64 // rows the session holds that a client did not send (classifier, ...)
	Measures

	FirstTs string
	LastTs  string

	// MedianLatencyMs is over successful client turns (a failed turn's
	// latency is how fast it failed, which would drag the median down).
	// MedianTTFTMs is over the turns that measured one; 0 means none did.
	MedianLatencyMs int64
	MedianTTFTMs    int64
	TTFTSamples     int64

	Models []SessionModel
}

// SessionModel is one provider/model that served part of a session.
type SessionModel struct {
	Provider    string
	Model       string
	Requests    int64
	CostUSD     float64
	RealCostUSD float64
}

// SessionStats computes a session's overview numbers in three aggregate
// queries (totals, per model, and the client turns' timings for the medians),
// never a per-request loop. Like SessionTotals it is not windowed.
func (r *Reader) SessionStats(ctx context.Context, key string) (SessionStats, error) {
	var (
		s           SessionStats
		first, last sql.NullString
	)
	const totals = `
SELECT
    CAST(COALESCE(SUM(kind = 'client'), 0) AS INTEGER),
    CAST(COALESCE(SUM(kind = 'client' AND ` + errorStatusSQL + `), 0) AS INTEGER),
    CAST(COALESCE(SUM(kind <> 'client'), 0) AS INTEGER),
    COUNT(*),
    CAST(COALESCE(SUM(` + errorStatusSQL + `), 0) AS INTEGER),
    COALESCE(SUM(cost_usd), 0),
    COALESCE(SUM(` + realCostSQL + `), 0),
    CAST(COALESCE(SUM(` + uncachedInputSQL + `), 0) AS INTEGER),
    CAST(COALESCE(SUM(output_tokens), 0) AS INTEGER),
    CAST(COALESCE(SUM(cache_read_tokens), 0) AS INTEGER),
    CAST(COALESCE(SUM(cache_write_tokens), 0) AS INTEGER),
    CAST(MIN(COALESCE(arrival_ts, ts)) AS TEXT),
    CAST(MAX(ts) AS TEXT)
FROM requests WHERE session_key = ?`
	m := &s.Measures
	if err := r.db.QueryRowContext(ctx, totals, key).Scan(
		&s.Turns, &s.Errors, &s.Internal, &m.Requests, &m.Errors, &m.CostUSD, &m.RealCostUSD,
		&m.InputTokens, &m.OutputTokens, &m.CacheReadTokens, &m.CacheWriteTokens, &first, &last,
	); err != nil {
		return SessionStats{}, fmt.Errorf("session stats: %w", err)
	}
	m.Tokens = m.InputTokens + m.OutputTokens + m.CacheReadTokens + m.CacheWriteTokens
	s.FirstTs, s.LastTs = formatTime(first.String), formatTime(last.String)

	const models = `
SELECT provider, model, COUNT(*), COALESCE(SUM(cost_usd), 0), COALESCE(SUM(` + realCostSQL + `), 0)
FROM requests WHERE session_key = ?
GROUP BY provider, model
ORDER BY COUNT(*) DESC, provider, model`
	rows, err := r.db.QueryContext(ctx, models, key)
	if err != nil {
		return SessionStats{}, fmt.Errorf("session stats models: %w", err)
	}
	for rows.Next() {
		var sm SessionModel
		if err := rows.Scan(&sm.Provider, &sm.Model, &sm.Requests, &sm.CostUSD, &sm.RealCostUSD); err != nil {
			_ = rows.Close()
			return SessionStats{}, fmt.Errorf("session stats models: %w", err)
		}
		s.Models = append(s.Models, sm)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return SessionStats{}, fmt.Errorf("session stats models: %w", err)
	}

	const timings = `
SELECT latency_ms, COALESCE(ttft_ms, 0), ` + errorStatusSQL + `
FROM requests WHERE session_key = ? AND kind = 'client'`
	trows, err := r.db.QueryContext(ctx, timings, key)
	if err != nil {
		return SessionStats{}, fmt.Errorf("session stats timings: %w", err)
	}
	defer func() { _ = trows.Close() }()
	var lat, ttft []int64
	for trows.Next() {
		var l, t int64
		var failed bool
		if err := trows.Scan(&l, &t, &failed); err != nil {
			return SessionStats{}, fmt.Errorf("session stats timings: %w", err)
		}
		if !failed {
			lat = append(lat, l)
		}
		if t > 0 {
			ttft = append(ttft, t)
		}
	}
	if err := trows.Err(); err != nil {
		return SessionStats{}, fmt.Errorf("session stats timings: %w", err)
	}
	s.MedianLatencyMs = median(lat)
	s.MedianTTFTMs = median(ttft)
	s.TTFTSamples = int64(len(ttft))
	return s, nil
}

// median is the middle value (the lower-middle mean for an even count), 0 for
// an empty set.
func median(v []int64) int64 {
	if len(v) == 0 {
		return 0
	}
	sort.Slice(v, func(i, j int) bool { return v[i] < v[j] })
	n := len(v)
	if n%2 == 1 {
		return v[n/2]
	}
	return (v[n/2-1] + v[n/2]) / 2
}
