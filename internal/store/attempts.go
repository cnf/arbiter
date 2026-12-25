package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/cnf/arbiter/pkg/types"
)

// insertFailedAttempts writes the providers that failed ev's request before
// the one its row names (#145).
func insertFailedAttempts(ctx context.Context, db execer, requestID int64, ev Event) error {
	for i, a := range ev.FailedAttempts {
		if _, err := db.ExecContext(ctx, `
INSERT INTO failed_attempts (request_id, position, ts, provider, model, stream, status_code, latency_ms, error, too_long)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			requestID, i, ev.Ts, a.Provider, a.Model, ev.Stream, int64(a.StatusCode), a.LatencyMs, nullStr(a.Error), a.TooLong); err != nil {
			return fmt.Errorf("insert failed attempt: %w", err)
		}
	}
	return nil
}

// FailedAttempts returns the providers that failed each request before the one
// its row names (#145), in the order they were tried. A request with none is
// absent from the map.
func (r *Reader) FailedAttempts(ctx context.Context, ids []int64) (map[int64][]types.FailedAttempt, error) {
	out := map[int64][]types.FailedAttempt{}
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]interface{}, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := r.db.QueryContext(ctx, `
SELECT request_id, provider, model, status_code, latency_ms, COALESCE(error, ''), too_long
FROM failed_attempts
WHERE request_id IN (?`+strings.Repeat(", ?", len(ids)-1)+`)
ORDER BY request_id, position`, args...)
	if err != nil {
		return nil, fmt.Errorf("failed attempts: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var id int64
		var a types.FailedAttempt
		if err := rows.Scan(&id, &a.Provider, &a.Model, &a.StatusCode, &a.LatencyMs, &a.Error, &a.TooLong); err != nil {
			return nil, fmt.Errorf("scan failed attempt: %w", err)
		}
		out[id] = append(out[id], a)
	}
	return out, rows.Err()
}
