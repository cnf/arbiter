package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// ContextPart is one (role, block_type) slice of a request's input, as
// captured: how many blocks, how many body bytes, and how many of those blocks
// carry no body (binary blocks are hash-only by design, so they reference
// content without contributing bytes).
type ContextPart struct {
	Role       string
	BlockType  string
	Blocks     int
	Bytes      int64
	Uncaptured int
}

// ContextUsage sums every request-side block each id referenced — the whole
// resent conversation, every msg_index, not the newest-message view the
// transcript otherwise shows (#51) — grouped by role and block type. It is a
// byte aggregate, never a body fetch, so a long session's resent history costs
// one indexed scan rather than its full size in transferred rows.
//
// The direction follows ContentForRequests' default, guardrailed-if-present:
// the form that actually went upstream, which is the one the row's reported
// input tokens describe. An id with nothing captured is absent from the map.
func (r *Reader) ContextUsage(ctx context.Context, ids []int64) (map[int64][]ContextPart, error) {
	out := make(map[int64][]ContextPart, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	placeholders := make([]string, len(ids))
	args := make([]interface{}, 0, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args = append(args, id)
	}
	idList := strings.Join(placeholders, ", ")
	q := `
WITH sent AS (
  SELECT owner_id,
         CASE WHEN MAX(direction = 'request_guardrailed') THEN 'request_guardrailed' ELSE 'request' END AS dir
  FROM content_refs
  WHERE owner_kind = 'request' AND owner_id IN (` + idList + `)
    AND direction IN ('request', 'request_guardrailed')
  GROUP BY owner_id
)
SELECT cr.owner_id, COALESCE(cr.role, ''), cr.block_type,
       COUNT(*), COALESCE(SUM(LENGTH(c.body)), 0), SUM(c.body IS NULL)
FROM content_refs cr
JOIN sent s ON s.owner_id = cr.owner_id AND s.dir = cr.direction
LEFT JOIN content c ON c.hash = cr.hash
WHERE cr.owner_kind = 'request' AND cr.owner_id IN (` + idList + `)
GROUP BY cr.owner_id, cr.role, cr.block_type
ORDER BY cr.owner_id, cr.role, cr.block_type`

	allArgs := make([]interface{}, 0, len(args)*2)
	allArgs = append(allArgs, args...)
	allArgs = append(allArgs, args...)
	rows, err := r.db.QueryContext(ctx, q, allArgs...)
	if err != nil {
		return nil, fmt.Errorf("context usage: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var (
			id         int64
			p          ContextPart
			uncaptured sql.NullInt64
		)
		if err := rows.Scan(&id, &p.Role, &p.BlockType, &p.Blocks, &p.Bytes, &uncaptured); err != nil {
			return nil, fmt.Errorf("scan context usage: %w", err)
		}
		p.Uncaptured = int(uncaptured.Int64)
		out[id] = append(out[id], p)
	}
	return out, rows.Err()
}
