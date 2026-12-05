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
// by the rule of CostSum.
type ListRow struct {
	SessionSummary
	CostUSD  float64
	Unpriced bool
}

// costColumns are two subqueries on the index messages_session_id. They give the cost and the
// number of unpriced rows by the rule of CostSum. The alias s is the session row.
const costColumns = `,
		(SELECT COALESCE(SUM(a.cost_usd), 0) FROM messages a WHERE a.session_id = s.id
			AND a.role = 'assistant' AND a.model != '' AND a.timestamp >= s.started_at),
		(SELECT COUNT(*) - COUNT(a.cost_usd) FROM messages a WHERE a.session_id = s.id
			AND a.role = 'assistant' AND a.model != '' AND a.timestamp >= s.started_at)`

// ListAll returns one page of the sessions of all keys, most recently active first, and the
// number of matches on all pages.
func (s *Store) ListAll(ctx context.Context, q ListAllQuery) ([]SessionSummary, int, error) {
	rows, total, err := s.ListAllRows(ctx, q)
	if err != nil {
		return nil, 0, err
	}
	var out []SessionSummary
	for _, r := range rows {
		out = append(out, r.SessionSummary)
	}
	return out, total, nil
}

// ListAllRows returns one page of the sessions of all keys, most recently active first, with the
// message count and the cost of each row, and the number of matches on all pages.
func (s *Store) ListAllRows(ctx context.Context, q ListAllQuery) ([]ListRow, int, error) {
	where := `s.archived = ? AND s.kind != ?`
	args := []any{boolInt(q.Archived), KindAux}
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
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM sessions s WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("sessions: list all: %w", err)
	}
	if total == 0 || q.Offset >= total {
		return nil, total, nil
	}
	limit := q.Limit
	if limit <= 0 {
		limit = -1 // SQLite reads a negative LIMIT as no limit.
	}
	page, err := s.queryListRows(ctx, `SELECT `+prefixCols("s.")+`,
		(SELECT count(*) FROM messages m WHERE m.session_id = s.id)`+costColumns+`
		FROM sessions s WHERE `+where+`
		ORDER BY s.last_active DESC, s.id DESC LIMIT ? OFFSET ?`, append(args, limit, q.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	return page, total, nil
}

// childrenQuery selects the hidden children of one parent, oldest first. It searches the index
// sessions_parent.
var childrenQuery = `SELECT ` + prefixCols("s.") + `,
		(SELECT count(*) FROM messages m WHERE m.session_id = s.id)
		FROM sessions s WHERE s.parent_id = ? AND s.kind IN (?, ?, ?, ?)
		ORDER BY s.started_at, s.id`

// childrenOfQuery selects the hidden children of n parents with the cost of each child. It
// searches the index sessions_parent.
func childrenOfQuery(n int) string {
	return `SELECT ` + prefixCols("s.") + `,
		(SELECT count(*) FROM messages m WHERE m.session_id = s.id)` + costColumns + `
		FROM sessions s WHERE s.parent_id IN (` + placeholders(n) + `) AND s.kind IN (?, ?, ?, ?)
		ORDER BY s.parent_id, s.started_at, s.id`
}

// Children returns the hidden child sessions (subagent, review, goal_judge, tidy) of the parent,
// oldest first.
func (s *Store) Children(ctx context.Context, parentID string) ([]SessionSummary, error) {
	return s.querySummaries(ctx, childrenQuery, parentID, KindSubagent, KindReview, KindGoalJudge, KindTidy)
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
	rows, err := s.queryListRows(ctx, childrenOfQuery(len(parentIDs)), args...)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.ParentID] = append(out[r.ParentID], r)
	}
	return out, nil
}

// queryListRows runs a query that selects the session columns, a message count, the cost, and
// the number of unpriced rows. It reads all rows and closes them before it returns.
func (s *Store) queryListRows(ctx context.Context, query string, args ...any) ([]ListRow, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("sessions: list all: %w", err)
	}
	defer rows.Close()
	var out []ListRow
	for rows.Next() {
		var count, missing int
		var cost float64
		sess, err := scanSession(rows, &count, &cost, &missing)
		if err != nil {
			return nil, fmt.Errorf("sessions: list all: %w", err)
		}
		out = append(out, ListRow{SessionSummary: SessionSummary{Session: *sess, MessageCount: count}, CostUSD: cost, Unpriced: missing > 0})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sessions: list all: %w", err)
	}
	return out, nil
}

// querySummaries runs a query that selects the session columns and a message count. It reads
// all rows and closes them before it returns.
func (s *Store) querySummaries(ctx context.Context, query string, args ...any) ([]SessionSummary, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("sessions: list all: %w", err)
	}
	defer rows.Close()
	var out []SessionSummary
	for rows.Next() {
		var count int
		sess, err := scanSession(rows, &count)
		if err != nil {
			return nil, fmt.Errorf("sessions: list all: %w", err)
		}
		out = append(out, SessionSummary{Session: *sess, MessageCount: count})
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

// CostSum returns the stored cost of the model calls of the session. A row older than the
// start of the session is a fork copy, and it does not count.
func (s *Store) CostSum(ctx context.Context, sessionID string) (usd float64, unpriced bool, err error) {
	var missing int
	err = s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(m.cost_usd), 0), COUNT(*) - COUNT(m.cost_usd)
		FROM messages m JOIN sessions s ON s.id = m.session_id
		WHERE m.session_id = ? AND m.role = 'assistant' AND m.model != '' AND m.timestamp >= s.started_at`,
		sessionID).Scan(&usd, &missing)
	if err != nil {
		return 0, false, fmt.Errorf("sessions: cost of %s: %w", sessionID, err)
	}
	return usd, missing > 0, nil
}
