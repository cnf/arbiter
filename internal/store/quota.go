package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Quota samples (#133): one row per credential window each time the value the
// upstream reported MOVES. A sample is written only when ObservedAt differs
// from the last one for that provider/credential/window — polling a source
// returns the same numbers until a real request goes through the credential,
// so without that check a 60s poll would write ~1440 identical rows a day.
//
// The history is what lets the Overview draw how fast a window fills, and is
// what the implied tokens-per-window figure is measured from.

// QuotaSample is one recorded quota-window reading.
type QuotaSample struct {
	Provider   string
	Credential string
	Upstream   string
	Window     string
	// Utilization is the upstream's own 0..1 figure for the window.
	Utilization float64
	Status      string
	// ResetAt is when the window resets; zero when the source did not say.
	ResetAt time.Time
	// ObservedAt is when the upstream last reported these values (the time of
	// the last real request through the credential).
	ObservedAt time.Time
	// PolledAt is when Arbiter read them.
	PolledAt time.Time
}

// QuotaSampler persists quota samples. It is the narrow interface the quota
// tracker's wiring depends on, so the tracker never learns the store's wider
// surface — the same shape Pinner establishes for affinity pins. A nil
// sampler is valid and means samples are not kept.
type QuotaSampler interface {
	// SaveQuotaSamples inserts the samples whose ObservedAt has not been seen
	// before for their provider/credential/window, returning how many rows were
	// actually written.
	SaveQuotaSamples(ctx context.Context, samples []QuotaSample) (int, error)
}

// SQLiteWriter implements QuotaSampler. Asserted at compile time because the
// failure mode is silent: if this stops being true the wiring's type assertion
// fails and samples quietly stop being recorded.
var _ QuotaSampler = (*SQLiteWriter)(nil)

// SaveQuotaSamples writes each sample whose value has moved. The dedupe is the
// insert's own WHERE NOT EXISTS, so a sample already recorded (same
// provider/credential/window and observed_at) is a no-op rather than a
// duplicate row.
//
// Written through the writer's own connection, like pins, so it cannot
// contend with the drain goroutine on sqlite's single writer.
func (w *SQLiteWriter) SaveQuotaSamples(ctx context.Context, samples []QuotaSample) (int, error) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed {
		return 0, fmt.Errorf("event store is closed")
	}

	const q = `
INSERT INTO quota_samples (provider, credential, upstream, window, utilization, status, reset_at, observed_at, polled_at)
SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?
WHERE NOT EXISTS (
    SELECT 1 FROM quota_samples
    WHERE provider = ? AND credential = ? AND window = ? AND observed_at = ?
)`
	inserted := 0
	for _, s := range samples {
		res, err := w.db.ExecContext(ctx, q,
			s.Provider, s.Credential, s.Upstream, s.Window, s.Utilization, s.Status,
			nullTime(s.ResetAt), s.ObservedAt.UTC(), s.PolledAt.UTC(),
			s.Provider, s.Credential, s.Window, s.ObservedAt.UTC())
		if err != nil {
			return inserted, fmt.Errorf("save quota sample %s/%s/%s: %w", s.Provider, s.Credential, s.Window, err)
		}
		if n, err := res.RowsAffected(); err == nil {
			inserted += int(n)
		}
	}
	return inserted, nil
}

// QuotaUsage is what one provider's requests used over a span of a quota
// window.
type QuotaUsage struct {
	// Tokens is uncached input, cache writes and output.
	Tokens int64
	// CacheReadTokens is kept apart: it dwarfs the rest, and how a cache read
	// counts against a quota is not published.
	CacheReadTokens int64
}

// QuotaUsageBetween sums provider's tokens over requests recorded in
// [from, to), of every kind: a classifier call uses up the quota too.
//
// from and to are samples' ObservedAt. A request's row is normally written
// after the quota reading that came with its reply, so this span holds the request
// behind the first sample and not the one behind the last.
func (r *Reader) QuotaUsageBetween(ctx context.Context, provider string, from, to time.Time) (QuotaUsage, error) {
	// ts is text and Record stamps it in UTC, so the bounds must be UTC too.
	where, args := Window{Since: from.UTC(), Until: to.UTC()}.tsClause("ts")
	q := `
SELECT CAST(COALESCE(SUM(` + uncachedInputSQL + ` + cache_write_tokens + output_tokens), 0) AS INTEGER),
       CAST(COALESCE(SUM(cache_read_tokens), 0) AS INTEGER)
FROM requests
WHERE provider = ? AND ` + where
	var u QuotaUsage
	err := r.db.QueryRowContext(ctx, q, append([]interface{}{provider}, args...)...).
		Scan(&u.Tokens, &u.CacheReadTokens)
	if err != nil {
		return QuotaUsage{}, fmt.Errorf("quota usage of provider %q: %w", provider, err)
	}
	return u, nil
}

// QuotaSampleHistory returns the recorded samples observed at or after since,
// ordered by provider, credential, window, then observed_at ascending (the
// order a sparkline draws them in).
func (r *Reader) QuotaSampleHistory(ctx context.Context, since time.Time) ([]QuotaSample, error) {
	const q = `
SELECT provider, credential, upstream, window, utilization, status, reset_at, observed_at, polled_at
FROM quota_samples
WHERE observed_at >= ?
ORDER BY provider, credential, window, observed_at ASC`
	rows, err := r.db.QueryContext(ctx, q, since.UTC())
	if err != nil {
		return nil, fmt.Errorf("quota sample history: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []QuotaSample
	for rows.Next() {
		var (
			s       QuotaSample
			resetAt sql.NullTime
		)
		if err := rows.Scan(&s.Provider, &s.Credential, &s.Upstream, &s.Window,
			&s.Utilization, &s.Status, &resetAt, &s.ObservedAt, &s.PolledAt); err != nil {
			return nil, fmt.Errorf("scan quota sample: %w", err)
		}
		if resetAt.Valid {
			s.ResetAt = resetAt.Time
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
