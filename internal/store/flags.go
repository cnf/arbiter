package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/cnf/arbiter/pkg/types"
)

func insertReplyFlags(ctx context.Context, db execer, requestID int64, flags []types.ReplyFlag) error {
	for i, f := range flags {
		if _, err := db.ExecContext(ctx, `
INSERT INTO reply_flags (request_id, position, guardrail, phrase, place, excerpt)
VALUES (?, ?, ?, ?, ?, ?)`,
			requestID, i, f.Guardrail, f.Phrase, f.Place, nullStr(f.Excerpt)); err != nil {
			return fmt.Errorf("insert reply flag: %w", err)
		}
	}
	return nil
}

// ReplyFlags returns the phrases found in each request's reply (#165), in the
// order they were found. A request with none is absent from the map.
func (r *Reader) ReplyFlags(ctx context.Context, ids []int64) (map[int64][]types.ReplyFlag, error) {
	out := map[int64][]types.ReplyFlag{}
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]interface{}, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := r.db.QueryContext(ctx, `
SELECT request_id, guardrail, phrase, place, COALESCE(excerpt, '')
FROM reply_flags
WHERE request_id IN (?`+strings.Repeat(", ?", len(ids)-1)+`)
ORDER BY request_id, position`, args...)
	if err != nil {
		return nil, fmt.Errorf("reply flags: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var id int64
		var f types.ReplyFlag
		if err := rows.Scan(&id, &f.Guardrail, &f.Phrase, &f.Place, &f.Excerpt); err != nil {
			return nil, fmt.Errorf("scan reply flag: %w", err)
		}
		out[id] = append(out[id], f)
	}
	return out, rows.Err()
}
