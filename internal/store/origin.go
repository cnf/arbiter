package store

import (
	"context"
	"encoding/hex"
	"fmt"
	"strings"
)

// FirstSeen finds, for each content hash, the earliest client request of one
// conversation thread that carried it (#119): the turn that first sent a
// message, or whose reply first contained it. A stateless chat API resends the
// whole history every turn, so a block's first appearance is where it entered
// the conversation; every later sighting is a resend.
//
// "Earliest" is the lowest request id, not arrival order: ids are assigned when
// a row is written, which within one thread follows the turns (inferred: a
// thread's turns do not overlap). Only requests at or before beforeID are
// considered. A hash nothing in the thread carries is absent from the result.
func (r *Reader) FirstSeen(ctx context.Context, sessionKey, threadKey string, beforeID int64, hashes []string) (map[string]int64, error) {
	out := map[string]int64{}
	if sessionKey == "" || len(hashes) == 0 {
		return out, nil
	}
	args := []interface{}{}
	ph := make([]string, 0, len(hashes))
	for _, h := range hashes {
		raw, err := hex.DecodeString(h)
		if err != nil {
			continue
		}
		ph = append(ph, "?")
		args = append(args, raw)
	}
	if len(ph) == 0 {
		return out, nil
	}
	args = append(args, sessionKey, threadKey, beforeID)
	q := `
SELECT cr.hash, MIN(r.id)
FROM content_refs cr
JOIN requests r ON r.id = cr.owner_id
WHERE cr.owner_kind = 'request' AND cr.hash IN (` + strings.Join(ph, ", ") + `)
  AND cr.direction IN ('request', 'response')
  AND r.session_key = ? AND r.kind = 'client' AND COALESCE(r.thread_key, '') = ?
  AND r.id <= ?
GROUP BY cr.hash`
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("first seen: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			hash []byte
			id   int64
		)
		if err := rows.Scan(&hash, &id); err != nil {
			return nil, fmt.Errorf("scan first seen: %w", err)
		}
		out[hex.EncodeToString(hash)] = id
	}
	return out, rows.Err()
}

// TurnNumbers returns each request id's turn number in its session: its rank
// among the session's client rows in (arrival_ts, id) order, the numbering
// SessionClientPage and SessionTurnAt use. Ids that are not client rows of the
// session are absent.
func (r *Reader) TurnNumbers(ctx context.Context, sessionKey string, ids []int64) (map[int64]int, error) {
	out := map[int64]int{}
	if sessionKey == "" || len(ids) == 0 {
		return out, nil
	}
	ph := make([]string, len(ids))
	args := []interface{}{sessionKey}
	for i, id := range ids {
		ph[i] = "?"
		args = append(args, id)
	}
	q := `
SELECT id, n FROM (
  SELECT id, ROW_NUMBER() OVER (ORDER BY arrival_ts ASC, id ASC) AS n
  FROM requests WHERE session_key = ? AND kind = 'client'
) WHERE id IN (` + strings.Join(ph, ", ") + `)`
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("turn numbers: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, fmt.Errorf("scan turn numbers: %w", err)
		}
		out[id] = n
	}
	return out, rows.Err()
}
