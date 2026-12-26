package store

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// DayStats is one day of recorded usage, for the Stats page.
//
// Measures covers client traffic only, as on every other page. The two Spend
// fields cover every kind of row: a classifier call costs real money, and a
// daily spend that left it out would not match the bill or the budget caps
// (SpendSince counts it too).
type DayStats struct {
	Measures
	SpendUSD     float64 // list price, every kind of row
	RealSpendUSD float64 // the part of SpendUSD actually paid
	MedianTTFTMs int64   // client traffic; 0 when TTFTSamples is 0
	TTFTSamples  int64
}

// VirtualSpendUSD is the list price of subscription-served requests.
func (d DayStats) VirtualSpendUSD() float64 { return d.SpendUSD - d.RealSpendUSD }

// allTokensSQL is every token a row moved, each counted once.
const allTokensSQL = `(` + uncachedInputSQL + ` + output_tokens + cache_read_tokens + cache_write_tokens)`

// Daily aggregates usage per day. The caller passes the day bounds rather than
// a number of days, because where a day starts is a time zone question (and a
// day is 23 or 25 hours long when the clocks change) that SQLite cannot answer
// from the stored text. Every window must be bounded. A day with no traffic
// comes back as a zero DayStats; the result is in the order given.
func (r *Reader) Daily(ctx context.Context, days []Window) ([]DayStats, error) {
	out := make([]DayStats, len(days))
	if len(days) == 0 {
		return out, nil
	}
	cte, from, args := daysSQL(days)
	if err := r.dailyTotals(ctx, cte, from, args, out); err != nil {
		return nil, err
	}
	if err := r.dailyTTFT(ctx, cte, from, args, out); err != nil {
		return nil, err
	}
	return out, nil
}

// daysSQL is the per-day join shared by the daily queries: the days as a CTE,
// the FROM clause that matches rows to them, and the bounds to bind.
func daysSQL(days []Window) (cte, from string, args []interface{}) {
	args = make([]interface{}, 0, len(days)*3)
	for i, d := range days {
		// Rows are written in UTC and compared as text, so the bounds must be
		// UTC too.
		args = append(args, i, d.Since.UTC(), d.Until.UTC())
	}
	// CROSS JOIN pins the join order: one ts-index range per day.
	cte = `WITH days(i, lo, hi) AS (VALUES ` +
		strings.TrimSuffix(strings.Repeat("(?,?,?),", len(days)), ",") + `)
`
	from = `
FROM days CROSS JOIN requests ON ts >= lo AND ts < hi
`
	return cte, from, args
}

func (r *Reader) dailyTotals(ctx context.Context, cte, from string, args []interface{}, days []DayStats) error {
	client := func(col string) string {
		return `CAST(SUM(CASE WHEN kind = 'client' THEN ` + col + ` ELSE 0 END) AS INTEGER)`
	}
	rows, err := r.db.QueryContext(ctx, cte+`SELECT i,
    `+client("1")+`,
    `+client(uncachedInputSQL)+`,
    `+client("output_tokens")+`,
    `+client("cache_read_tokens")+`,
    `+client("cache_write_tokens")+`,
    `+client(errorStatusSQL)+`,
    CAST(SUM(CASE WHEN kind = 'client' THEN cost_usd ELSE 0 END) AS REAL),
    CAST(SUM(CASE WHEN kind = 'client' THEN `+realCostSQL+` ELSE 0 END) AS REAL),
    CAST(SUM(cost_usd) AS REAL),
    CAST(SUM(`+realCostSQL+`) AS REAL)`+from+`GROUP BY i`, args...)
	if err != nil {
		return fmt.Errorf("daily totals: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var i int
		var d DayStats
		if err := rows.Scan(&i, &d.Requests, &d.InputTokens, &d.OutputTokens,
			&d.CacheReadTokens, &d.CacheWriteTokens, &d.Errors,
			&d.CostUSD, &d.RealCostUSD, &d.SpendUSD, &d.RealSpendUSD); err != nil {
			return fmt.Errorf("scan daily totals: %w", err)
		}
		d.Tokens = d.InputTokens + d.OutputTokens + d.CacheReadTokens + d.CacheWriteTokens
		days[i] = d
	}
	return rows.Err()
}

// dailyTTFT fills in each day's median. SQLite has no median aggregate, so the
// samples are fetched.
func (r *Reader) dailyTTFT(ctx context.Context, cte, from string, args []interface{}, days []DayStats) error {
	rows, err := r.db.QueryContext(ctx,
		cte+`SELECT i, ttft_ms`+from+`WHERE kind = 'client' AND ttft_ms > 0`, args...)
	if err != nil {
		return fmt.Errorf("daily ttft: %w", err)
	}
	defer func() { _ = rows.Close() }()
	perDay := make([][]int64, len(days))
	for rows.Next() {
		var i int
		var ms int64
		if err := rows.Scan(&i, &ms); err != nil {
			return fmt.Errorf("scan daily ttft: %w", err)
		}
		perDay[i] = append(perDay[i], ms)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i, v := range perDay {
		days[i].MedianTTFTMs, days[i].TTFTSamples = median(v), int64(len(v))
	}
	return nil
}

// ModelTotals is what one model, or a whole day, adds up to.
type ModelTotals struct {
	Requests, Tokens             int64
	InputTokens, CacheReadTokens int64 // the parts of Tokens a cache hit is measured on
	CostUSD, RealCostUSD         float64
}

func (t ModelTotals) prompt() Measures {
	return Measures{InputTokens: t.InputTokens, CacheReadTokens: t.CacheReadTokens}
}

// CacheHitRate and Cacheable are Measures' own, so there is one definition.
func (t ModelTotals) CacheHitRate() float64 { return t.prompt().CacheHitRate() }
func (t ModelTotals) Cacheable() bool       { return t.prompt().Cacheable() }

// Add accumulates another set of totals into this one.
func (t *ModelTotals) Add(o ModelTotals) {
	t.Requests += o.Requests
	t.Tokens += o.Tokens
	t.InputTokens += o.InputTokens
	t.CacheReadTokens += o.CacheReadTokens
	t.CostUSD += o.CostUSD
	t.RealCostUSD += o.RealCostUSD
}

// ClassifierModel is the name DailyModels files all classifier calls under.
const ClassifierModel = "classifiers"

// DailyModels splits Daily's days by model, whichever provider served it. The
// days and their rules are Daily's: classifier calls count towards cost only,
// so each day adds up to the DayStats for it. It is also cheap enough to call
// with an hour per window, which Daily is not.
func (r *Reader) DailyModels(ctx context.Context, days []Window) ([]map[string]ModelTotals, error) {
	out := make([]map[string]ModelTotals, len(days))
	for i := range out {
		out[i] = map[string]ModelTotals{}
	}
	if len(days) == 0 {
		return out, nil
	}
	cte, from, args := daysSQL(days)
	rows, err := r.db.QueryContext(ctx, cte+`SELECT i,
    CASE WHEN kind = 'client' THEN model ELSE '`+ClassifierModel+`' END AS name,
    CAST(SUM(kind = 'client') AS INTEGER),
    CAST(SUM(CASE WHEN kind = 'client' THEN `+allTokensSQL+` ELSE 0 END) AS INTEGER),
    CAST(SUM(CASE WHEN kind = 'client' THEN `+uncachedInputSQL+` ELSE 0 END) AS INTEGER),
    CAST(SUM(CASE WHEN kind = 'client' THEN cache_read_tokens ELSE 0 END) AS INTEGER),
    CAST(SUM(cost_usd) AS REAL),
    CAST(SUM(`+realCostSQL+`) AS REAL)`+from+`GROUP BY i, name`, args...)
	if err != nil {
		return nil, fmt.Errorf("daily models: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var i int
		var name string
		var t ModelTotals
		if err := rows.Scan(&i, &name, &t.Requests, &t.Tokens, &t.InputTokens, &t.CacheReadTokens, &t.CostUSD, &t.RealCostUSD); err != nil {
			return nil, fmt.Errorf("scan daily models: %w", err)
		}
		out[i][name] = t
	}
	return out, rows.Err()
}

// RouteTotals is one provider/model pair's part of a day.
type RouteTotals struct {
	Provider, Model string // Provider is empty for ClassifierModel
	Errors          int64
	ModelTotals
}

// RoutesOn lists what served one day, by Daily's rules, so it adds up to the
// DayStats for it.
func (r *Reader) RoutesOn(ctx context.Context, day Window) ([]RouteTotals, error) {
	cte, from, args := daysSQL([]Window{day})
	rows, err := r.db.QueryContext(ctx, cte+`SELECT
    CASE WHEN kind = 'client' THEN provider ELSE '' END AS prov,
    CASE WHEN kind = 'client' THEN model ELSE '`+ClassifierModel+`' END AS name,
    CAST(SUM(kind = 'client' AND `+errorStatusSQL+`) AS INTEGER),
    CAST(SUM(kind = 'client') AS INTEGER),
    CAST(SUM(CASE WHEN kind = 'client' THEN `+allTokensSQL+` ELSE 0 END) AS INTEGER),
    CAST(SUM(CASE WHEN kind = 'client' THEN `+uncachedInputSQL+` ELSE 0 END) AS INTEGER),
    CAST(SUM(CASE WHEN kind = 'client' THEN cache_read_tokens ELSE 0 END) AS INTEGER),
    CAST(SUM(cost_usd) AS REAL),
    CAST(SUM(`+realCostSQL+`) AS REAL)`+from+`GROUP BY prov, name`, args...)
	if err != nil {
		return nil, fmt.Errorf("routes on a day: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []RouteTotals
	for rows.Next() {
		var t RouteTotals
		if err := rows.Scan(&t.Provider, &t.Model, &t.Errors, &t.Requests, &t.Tokens, &t.InputTokens,
			&t.CacheReadTokens, &t.CostUSD, &t.RealCostUSD); err != nil {
			return nil, fmt.Errorf("scan routes on a day: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// FirstRecorded is when the oldest row was written; false for an empty store.
// It separates "no traffic that day" from "nothing was being recorded yet".
func (r *Reader) FirstRecorded(ctx context.Context) (time.Time, bool, error) {
	var raw interface{}
	if err := r.db.QueryRowContext(ctx, `SELECT MIN(ts) FROM requests`).Scan(&raw); err != nil {
		return time.Time{}, false, fmt.Errorf("first recorded request: %w", err)
	}
	t, ok := ParseStoredTime(formatTime(raw))
	return t, ok, nil
}
