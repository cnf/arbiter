package store

import (
	"context"
	"fmt"
)

// ToolDefPart is one tool definition's size in a request's tool list, as
// captured. The name is read out of the stored canonical JSON body; a body
// that is not valid JSON (captured before tool definitions were stored
// canonically, or a format this store does not know) lands under "".
type ToolDefPart struct {
	Name  string
	Bytes int64
}

// ToolDefsUsage returns the tool definitions of one request sized per tool —
// the input behind the session overview's "tools offered" card. It reads only
// the tool_def blocks and prefers the guardrailed capture when one exists, the
// same direction rule ContextUsage follows: the form that actually went
// upstream is what the reported prompt size describes.
//
// Grouping happens in SQL (by the body's own name field) so a long tool list
// costs one aggregate row per tool instead of every schema body transferred.
func (r *Reader) ToolDefsUsage(ctx context.Context, id int64) ([]ToolDefPart, error) {
	const q = `
WITH sent AS (
  SELECT CASE WHEN MAX(direction = 'request_guardrailed') THEN 'request_guardrailed' ELSE 'request' END AS dir
  FROM content_refs
  WHERE owner_kind = 'request' AND owner_id = ?
    AND block_type = 'tool_def'
    AND direction IN ('request', 'request_guardrailed')
)
SELECT CASE WHEN json_valid(CAST(c.body AS TEXT))
            THEN COALESCE(json_extract(CAST(c.body AS TEXT), '$.name'), '')
            ELSE '' END AS name,
       COALESCE(SUM(LENGTH(c.body)), 0) AS bytes
FROM content_refs cr
JOIN sent s ON s.dir = cr.direction
LEFT JOIN content c ON c.hash = cr.hash
WHERE cr.owner_kind = 'request' AND cr.owner_id = ? AND cr.block_type = 'tool_def'
GROUP BY 1
ORDER BY bytes DESC, name ASC`

	rows, err := r.db.QueryContext(ctx, q, id, id)
	if err != nil {
		return nil, fmt.Errorf("tool defs usage: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := []ToolDefPart{}
	for rows.Next() {
		var p ToolDefPart
		if err := rows.Scan(&p.Name, &p.Bytes); err != nil {
			return nil, fmt.Errorf("scan tool def usage: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
