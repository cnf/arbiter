package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/cnf/arbiter/pkg/types"
)

// EndpointUsage is recorded one-shot traffic (/v1/embeddings, /v1/rerank —
// #127) for one endpoint/provider/model over a window, for the Endpoints
// page. These calls carry no session key, so they have no lane; this is
// where they are seen.
type EndpointUsage struct {
	// RequestKind is the endpoint's request kind ("embedding", "rerank").
	RequestKind string
	Provider    string
	Model       string
	Requests    int64
	Errors      int64
	// Fallbacks counts calls served by a fallback provider (route_source
	// "fallback": the same model elsewhere, after the first choice failed).
	Fallbacks   int64
	InputTokens int64
	CostUSD     float64 // list price of everything counted
	RealCostUSD float64 // the part actually paid (subscription rows are 0)
	// Items sums item_count (inputs embedded, documents reranked) over the
	// rows that recorded one. ItemsCostUSD is the list cost of those same
	// rows, so a per-item price never divides one set's cost by another
	// set's count (rows from before item_count existed have none).
	Items        int64
	ItemsCostUSD float64
	// P50LatencyMs / P95LatencyMs are over successful calls only: a failed
	// call's latency is the time to fail, not the time to serve. 0 when the
	// group had no success.
	P50LatencyMs int64
	P95LatencyMs int64
	LastSeen     string
}

// CostPer1kItems is the list cost per thousand items, over the rows that
// recorded an item count; ok is false when none did.
func (u EndpointUsage) CostPer1kItems() (float64, bool) {
	if u.Items <= 0 {
		return 0, false
	}
	return u.ItemsCostUSD / float64(u.Items) * 1000, true
}

// oneShotKindsSQL is the IN list of every one-shot endpoint's request kind,
// plus its args, so a new endpoint added to types shows up here unasked.
func oneShotKindsSQL() (string, []interface{}) {
	eps := types.OneShotEndpoints()
	marks := make([]string, len(eps))
	args := make([]interface{}, len(eps))
	for i, e := range eps {
		marks[i], args[i] = "?", e.Kind
	}
	return "request_kind IN (" + strings.Join(marks, ", ") + ")", args
}

// EndpointUsage groups a window's one-shot client traffic by endpoint,
// provider and model, ordered by endpoint then call count (busiest first).
func (r *Reader) EndpointUsage(ctx context.Context, w Window) ([]EndpointUsage, error) {
	where, args := w.tsClause("ts")
	kinds, kindArgs := oneShotKindsSQL()
	args = append(args, kindArgs...)
	q := `
SELECT
    request_kind,
    provider,
    model,
    COUNT(*),
    CAST(COALESCE(SUM(CASE WHEN ` + errorStatusSQL + ` THEN 1 ELSE 0 END), 0) AS INTEGER),
    CAST(COALESCE(SUM(CASE WHEN route_source = 'fallback' THEN 1 ELSE 0 END), 0) AS INTEGER),
    CAST(COALESCE(SUM(input_tokens), 0) AS INTEGER),
    COALESCE(SUM(cost_usd), 0),
    COALESCE(SUM(` + realCostSQL + `), 0),
    CAST(COALESCE(SUM(item_count), 0) AS INTEGER),
    COALESCE(SUM(CASE WHEN item_count > 0 THEN cost_usd ELSE 0 END), 0),
    MAX(ts)
FROM requests
WHERE ` + where + ` AND kind = 'client' AND ` + kinds + `
GROUP BY request_kind, provider, model
ORDER BY request_kind, COUNT(*) DESC, provider, model`

	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("endpoint usage: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := []EndpointUsage{}
	for rows.Next() {
		var (
			u    EndpointUsage
			last interface{}
		)
		if err := rows.Scan(&u.RequestKind, &u.Provider, &u.Model, &u.Requests, &u.Errors,
			&u.Fallbacks, &u.InputTokens, &u.CostUSD, &u.RealCostUSD, &u.Items, &u.ItemsCostUSD, &last); err != nil {
			return nil, fmt.Errorf("scan endpoint usage: %w", err)
		}
		u.LastSeen = formatTime(last)
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("endpoint usage: %w", err)
	}
	if len(out) == 0 {
		return out, nil
	}
	if err := r.endpointLatencies(ctx, w, out); err != nil {
		return nil, err
	}
	return out, nil
}

// endpointLatencies fills the p50/p95 of each group from its successful
// calls' latencies. SQLite has no percentile aggregate, so the values are
// read and ranked here; one-shot calls carry one integer each, which keeps
// that cheap even over a busy month.
func (r *Reader) endpointLatencies(ctx context.Context, w Window, groups []EndpointUsage) error {
	where, args := w.tsClause("ts")
	kinds, kindArgs := oneShotKindsSQL()
	args = append(args, kindArgs...)
	q := `
SELECT request_kind, provider, model, latency_ms
FROM requests
WHERE ` + where + ` AND kind = 'client' AND ` + kinds + ` AND status_code < 400`

	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return fmt.Errorf("endpoint latencies: %w", err)
	}
	defer func() { _ = rows.Close() }()

	lat := map[[3]string][]int64{}
	for rows.Next() {
		var (
			key [3]string
			ms  int64
		)
		if err := rows.Scan(&key[0], &key[1], &key[2], &ms); err != nil {
			return fmt.Errorf("scan endpoint latency: %w", err)
		}
		lat[key] = append(lat[key], ms)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("endpoint latencies: %w", err)
	}
	for i := range groups {
		v := lat[[3]string{groups[i].RequestKind, groups[i].Provider, groups[i].Model}]
		groups[i].P50LatencyMs = median(v) // sorts v
		groups[i].P95LatencyMs = nearestRank(v, 95)
	}
	return nil
}

// nearestRank is the p-th percentile of an already-sorted set by the
// nearest-rank method (the smallest value at or above p% of the set), 0 for
// an empty set.
func nearestRank(sorted []int64, p int) int64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	rank := (p*n + 99) / 100 // ceil(p/100 * n)
	if rank < 1 {
		rank = 1
	}
	return sorted[rank-1]
}

// FormatUsage is one ingress format's client traffic over a window — one
// line per endpoint on the Endpoints page (the format column names the
// endpoint a request came in on: "anthropic" is /v1/messages, "embeddings"
// is /v1/embeddings, ...). Classifier calls are left out: they carry the
// format of the chat request that caused them, not an endpoint of their own.
type FormatUsage struct {
	Format       string
	Requests     int64
	Errors       int64
	Fallbacks    int64 // route_source 'fallback'
	InputTokens  int64
	OutputTokens int64
	CostUSD      float64
	RealCostUSD  float64
	// P50LatencyMs / P95LatencyMs are over successful calls only.
	P50LatencyMs int64
	P95LatencyMs int64
	LastSeen     string
}

// FormatUsage groups a window's client traffic by ingress format.
func (r *Reader) FormatUsage(ctx context.Context, w Window) ([]FormatUsage, error) {
	where, args := w.tsClause("ts")
	q := `
SELECT
    format,
    COUNT(*),
    CAST(COALESCE(SUM(CASE WHEN ` + errorStatusSQL + ` THEN 1 ELSE 0 END), 0) AS INTEGER),
    CAST(COALESCE(SUM(CASE WHEN route_source = 'fallback' THEN 1 ELSE 0 END), 0) AS INTEGER),
    CAST(COALESCE(SUM(input_tokens), 0)  AS INTEGER),
    CAST(COALESCE(SUM(output_tokens), 0) AS INTEGER),
    COALESCE(SUM(cost_usd), 0),
    COALESCE(SUM(` + realCostSQL + `), 0),
    MAX(ts)
FROM requests
WHERE ` + where + ` AND kind = 'client'
GROUP BY format
ORDER BY format`

	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("format usage: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := []FormatUsage{}
	for rows.Next() {
		var (
			u    FormatUsage
			last interface{}
		)
		if err := rows.Scan(&u.Format, &u.Requests, &u.Errors, &u.Fallbacks,
			&u.InputTokens, &u.OutputTokens, &u.CostUSD, &u.RealCostUSD, &last); err != nil {
			return nil, fmt.Errorf("scan format usage: %w", err)
		}
		u.LastSeen = formatTime(last)
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("format usage: %w", err)
	}
	if len(out) == 0 {
		return out, nil
	}

	// Percentiles: as endpointLatencies, ranked in Go. This reads one integer
	// per successful client call in the window, chat included.
	lrows, err := r.db.QueryContext(ctx, `SELECT format, latency_ms FROM requests
WHERE `+where+` AND kind = 'client' AND status_code < 400`, args...)
	if err != nil {
		return nil, fmt.Errorf("format latencies: %w", err)
	}
	defer func() { _ = lrows.Close() }()
	lat := map[string][]int64{}
	for lrows.Next() {
		var (
			f  string
			ms int64
		)
		if err := lrows.Scan(&f, &ms); err != nil {
			return nil, fmt.Errorf("scan format latency: %w", err)
		}
		lat[f] = append(lat[f], ms)
	}
	if err := lrows.Err(); err != nil {
		return nil, fmt.Errorf("format latencies: %w", err)
	}
	for i := range out {
		v := lat[out[i].Format]
		out[i].P50LatencyMs = median(v) // sorts v
		out[i].P95LatencyMs = nearestRank(v, 95)
	}
	return out, nil
}

// OneShotCallCount counts a window's one-shot client calls: the Endpoints
// nav stat, which runs on every page render and so stays one COUNT.
func (r *Reader) OneShotCallCount(ctx context.Context, w Window) (int64, error) {
	where, args := w.tsClause("ts")
	kinds, kindArgs := oneShotKindsSQL()
	args = append(args, kindArgs...)
	var n int64
	q := "SELECT COUNT(*) FROM requests WHERE " + where + " AND kind = 'client' AND " + kinds
	if err := r.db.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("one-shot call count: %w", err)
	}
	return n, nil
}

// RecentOneShotRequests lists a window's newest one-shot client calls, newest
// first, for the Endpoints page's call list.
func (r *Reader) RecentOneShotRequests(ctx context.Context, w Window, limit int) ([]RequestRow, error) {
	if limit <= 0 || limit > maxRequestListLimit {
		limit = maxRequestListLimit
	}
	where, args := w.tsClause("arrival_ts")
	kinds, kindArgs := oneShotKindsSQL()
	args = append(args, kindArgs...)
	args = append(args, limit)
	q := "SELECT" + requestRowColumns + " FROM requests WHERE " + where +
		" AND kind = 'client' AND " + kinds + " ORDER BY arrival_ts DESC, id DESC LIMIT ?"

	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("recent one-shot requests: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := []RequestRow{}
	for rows.Next() {
		s, err := scanRequestRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
