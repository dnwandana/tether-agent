package sessions

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// ListAllQuery selects one page of the sessions of all keys, for the dashboard sessions page.
// An empty Source or Kind matches all. Search matches the title. A Limit of 0 or less gives
// all rows from Offset.
type ListAllQuery struct {
	Source, Kind, Search string
	Archived             bool
	Limit, Offset        int
}

// The page size of MessagesPage.
const (
	pageDefault = 50
	pageMax     = 200
)

// ListRow is one row of the dashboard sessions list: a session, its message count, and its cost
// by the rule of costColumns. Only Row fills ParentTitle.
type ListRow struct {
	SessionSummary
	CostUSD     float64
	Unpriced    bool
	ParentTitle string
}

// ListTotals is the number of active and of archived sessions that match a ListAllQuery, with
// the archived term left out.
type ListTotals struct{ Active, Archived int }

// costColumns are two subqueries on the index messages_session_id. They give the cost and the
// number of unpriced rows. Only assistant rows with a model count. A row older than the start of
// the session is a fork copy, and it does not count. The alias s is the session row.
const costColumns = `,
		(SELECT COALESCE(SUM(a.cost_usd), 0) FROM messages a WHERE a.session_id = s.id
			AND a.role = 'assistant' AND a.model != '' AND a.timestamp >= s.started_at),
		(SELECT COUNT(*) - COUNT(a.cost_usd) FROM messages a WHERE a.session_id = s.id
			AND a.role = 'assistant' AND a.model != '' AND a.timestamp >= s.started_at)`

// ListAll returns one page of the sessions of all keys, most recently active first, and the
// number of matches on all pages on the side that q.Archived selects.
func (s *Store) ListAll(ctx context.Context, q ListAllQuery) ([]SessionSummary, int, error) {
	rows, totals, err := s.ListAllRows(ctx, q)
	if err != nil {
		return nil, 0, err
	}
	var out []SessionSummary
	for _, r := range rows {
		out = append(out, r.SessionSummary)
	}
	return out, totals.side(q.Archived), nil
}

// side returns the total of the archived or of the active sessions.
func (t ListTotals) side(archived bool) int {
	if archived {
		return t.Archived
	}
	return t.Active
}

// ListAllRows returns one page of the sessions of all keys, most recently active first, with the
// message count and the cost of each row, and the number of matches on each side of the archive.
func (s *Store) ListAllRows(ctx context.Context, q ListAllQuery) ([]ListRow, ListTotals, error) {
	where := `s.kind != ?`
	args := []any{KindAux}
	if q.Kind == "" {
		// A hidden child shows under its parent. One that lost its parent stays in the list.
		where += ` AND NOT (s.kind IN (?, ?, ?, ?) AND s.parent_id != '')`
		args = append(args, KindSubagent, KindReview, KindGoalJudge, KindTidy)
	} else {
		where += ` AND s.kind = ?`
		args = append(args, q.Kind)
	}
	if q.Source != "" {
		where += ` AND s.source = ?`
		args = append(args, q.Source)
	}
	if q.Search != "" {
		where += ` AND s.title LIKE ? ESCAPE '\' COLLATE NOCASE`
		args = append(args, "%"+escapeLike(q.Search)+"%")
	}
	// The count query ends before the page query starts. The pool has one connection.
	var totals ListTotals
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(s.archived = 0), 0), COALESCE(SUM(s.archived = 1), 0)
		FROM sessions s WHERE `+where, args...).Scan(&totals.Active, &totals.Archived); err != nil {
		return nil, ListTotals{}, fmt.Errorf("sessions: list all: %w", err)
	}
	total := totals.side(q.Archived)
	if total == 0 || q.Offset >= total {
		return nil, totals, nil
	}
	limit := q.Limit
	if limit <= 0 {
		limit = -1 // SQLite reads a negative LIMIT as no limit.
	}
	page, err := s.queryListRows(ctx, false, `SELECT `+prefixCols("s.")+`,
		(SELECT count(*) FROM messages m WHERE m.session_id = s.id)`+costColumns+`
		FROM sessions s WHERE s.archived = ? AND `+where+`
		ORDER BY s.last_active DESC, s.id DESC LIMIT ? OFFSET ?`, append([]any{boolInt(q.Archived)}, append(args, limit, q.Offset)...)...)
	if err != nil {
		return nil, ListTotals{}, err
	}
	return page, totals, nil
}

// rowQuery selects one session with its message count and its cost. It searches the primary
// key of sessions.
var rowQuery = `SELECT ` + prefixCols("s.") + `,
		(SELECT count(*) FROM messages m WHERE m.session_id = s.id)` + costColumns + `,
		COALESCE((SELECT p.title FROM sessions p WHERE p.id = s.parent_id), '')
		FROM sessions s WHERE s.id = ?`

// Row returns one session with its message count and its cost by the rule of costColumns. The error
// wraps ErrNotFound for an unknown id.
func (s *Store) Row(ctx context.Context, id string) (ListRow, error) {
	rows, err := s.queryListRows(ctx, true, rowQuery, id)
	if err != nil {
		return ListRow{}, err
	}
	if len(rows) == 0 {
		return ListRow{}, fmt.Errorf("sessions: no session %s: %w", id, ErrNotFound)
	}
	return rows[0], nil
}

// childrenOfQuery selects the hidden children of n parents with the cost of each child. It
// searches the index sessions_parent.
func childrenOfQuery(n int) string {
	return `SELECT ` + prefixCols("s.") + `,
		(SELECT count(*) FROM messages m WHERE m.session_id = s.id)` + costColumns + `
		FROM sessions s WHERE s.parent_id IN (` + placeholders(n) + `) AND s.kind IN (?, ?, ?, ?)
		ORDER BY s.parent_id, s.started_at, s.id`
}

// ChildrenOf returns the hidden children of each parent in one query, oldest first, with the
// message count and the cost of each child. An empty list of ids runs no query.
func (s *Store) ChildrenOf(ctx context.Context, parentIDs []string) (map[string][]ListRow, error) {
	out := map[string][]ListRow{}
	if len(parentIDs) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(parentIDs)+4)
	for _, id := range parentIDs {
		args = append(args, id)
	}
	args = append(args, KindSubagent, KindReview, KindGoalJudge, KindTidy)
	rows, err := s.queryListRows(ctx, false, childrenOfQuery(len(parentIDs)), args...)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.ParentID] = append(out[r.ParentID], r)
	}
	return out, nil
}

// queryListRows runs a query that selects the session columns, a message count, the cost, and
// the number of unpriced rows, and when withParent is true, the title of the parent. It reads
// all rows and closes them before it returns.
func (s *Store) queryListRows(ctx context.Context, withParent bool, query string, args ...any) ([]ListRow, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("sessions: list all: %w", err)
	}
	defer rows.Close()
	var out []ListRow
	for rows.Next() {
		var count, missing int
		var cost float64
		var parentTitle string
		extra := []any{&count, &cost, &missing}
		if withParent {
			extra = append(extra, &parentTitle)
		}
		sess, err := scanSession(rows, extra...)
		if err != nil {
			return nil, fmt.Errorf("sessions: list all: %w", err)
		}
		out = append(out, ListRow{SessionSummary: SessionSummary{Session: *sess, MessageCount: count}, CostUSD: cost, Unpriced: missing > 0, ParentTitle: parentTitle})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sessions: list all: %w", err)
	}
	return out, nil
}

// MessagesPage returns at most one page of the messages of the session, in id order.
func (s *Store) MessagesPage(ctx context.Context, sessionID string, beforeID, afterID int64, limit int) ([]StoredMessage, error) {
	if beforeID > 0 && afterID > 0 {
		return nil, errors.New("sessions: messages page: use before or after, not both")
	}
	if limit <= 0 {
		limit = pageDefault
	}
	limit = min(limit, pageMax)
	if afterID > 0 {
		return s.queryMessages(ctx, `SELECT `+messageCols+` FROM messages
			WHERE session_id = ? AND id > ? ORDER BY id LIMIT ?`, sessionID, afterID, limit)
	}
	var out []StoredMessage
	var err error
	if beforeID > 0 {
		out, err = s.queryMessages(ctx, `SELECT `+messageCols+` FROM messages
			WHERE session_id = ? AND id < ? ORDER BY id DESC LIMIT ?`, sessionID, beforeID, limit)
	} else {
		out, err = s.queryMessages(ctx, `SELECT `+messageCols+` FROM messages
			WHERE session_id = ? ORDER BY id DESC LIMIT ?`, sessionID, limit)
	}
	if err != nil {
		return nil, err
	}
	slices.Reverse(out)
	return out, nil
}
