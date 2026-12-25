package store

import (
	"context"
	"fmt"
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
