package store

import (
	"context"
	"fmt"
	"time"
)

// CountSince returns how many requests the store recorded at or after since.
//
// This exists to seed a rate-limit guardrail's counters. Those counters used to
// live only in memory, so they were lost whenever the pipeline was rebuilt — on
// every config save — which made a per-day cap meaningless in practice: 1000
// requests allowed, then 1000 again after an unrelated edit.
//
// Deliberately counts EVERY kind of request, including Arbiter's own internal
// calls (classifier, title-gen). Those are real upstream requests, and a limit
// meant to mirror an upstream's published cap has to see them or it would not
// reflect what the upstream counts. The kind filter used by the spend
// aggregates exists to keep classifier cost out of the operator's own traffic
// figures, which is a different question from "how many requests has this
// upstream received".
//
// ts is text, so SQLite compares it as a string, and Record stamps it in UTC.
// The bound must be UTC as well: a local one is off by the zone's offset
// (#158). Each query here converts it, so callers may pass any zone. It is
// bound as a time, so the driver writes it in the same layout as the column.
func (r *Reader) CountSince(ctx context.Context, since time.Time) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM requests WHERE ts >= ?`, since.UTC()).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count requests since %s: %w", since, err)
	}
	return n, nil
}

// CountSinceByProvider is the same count narrowed to one provider, for the
// per-provider limits REQUIREMENTS §3 asks for (mirroring e.g. an upstream's
// published 10/min). It uses idx_requests_provider_ts.
func (r *Reader) CountSinceByProvider(ctx context.Context, provider string, since time.Time) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM requests WHERE provider = ? AND ts >= ?`,
		provider, since.UTC()).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count requests for provider %q since %s: %w",
			provider, since, err)
	}
	return n, nil
}

// SpendSince sums real spend per provider since a time: every kind of row,
// classifier calls included, with subscription traffic at 0. It seeds the
// budget caps (#14) at startup.
func (r *Reader) SpendSince(ctx context.Context, since time.Time) (map[string]float64, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT provider, COALESCE(SUM(`+realCostSQL+`), 0) FROM requests WHERE ts >= ? GROUP BY provider`,
		since.UTC())
	if err != nil {
		return nil, fmt.Errorf("spend since %s: %w", since, err)
	}
	defer func() { _ = rows.Close() }()

	out := map[string]float64{}
	for rows.Next() {
		var provider string
		var usd float64
		if err := rows.Scan(&provider, &usd); err != nil {
			return nil, fmt.Errorf("scan spend: %w", err)
		}
		out[provider] = usd
	}
	return out, rows.Err()
}

// RequestsSince counts the requests that reached each provider and model since
// a time, classifier calls included. It seeds the request limits (#14) at
// startup. A client row that failed with no upstream reply is left out: most
// are Arbiter's own refusals (a cooldown, a cap), which were never sent.
// Retries and failed fallbacks have no row, so the count can be low.
func (r *Reader) RequestsSince(ctx context.Context, since time.Time) (map[string]map[string]int, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT provider, model, COUNT(*) FROM requests
WHERE ts >= ? AND provider <> ''
  AND (kind <> 'client' OR status_code < 400 OR reply_headers_json IS NOT NULL)
GROUP BY provider, model`, since.UTC())
	if err != nil {
		return nil, fmt.Errorf("requests since %s: %w", since, err)
	}
	defer func() { _ = rows.Close() }()

	out := map[string]map[string]int{}
	for rows.Next() {
		var provider, model string
		var n int
		if err := rows.Scan(&provider, &model, &n); err != nil {
			return nil, fmt.Errorf("scan requests: %w", err)
		}
		if out[provider] == nil {
			out[provider] = map[string]int{}
		}
		out[provider][model] = n
	}
	return out, rows.Err()
}
