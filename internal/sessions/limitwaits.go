package sessions

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

// The states of a wait row.
const (
	LimitWaiting = "waiting" // the next start is planned
	LimitRunning = "running" // a continuation runs
	LimitStopped = "stopped" // the wait does not start again without the owner
)

// LimitWait is the wait of one session key for the reset of a limit.
type LimitWait struct {
	ID        int64
	Stamp     string // 4 hex characters that a button holds together with the id
	Key       string // the session key, with at most one row
	SessionID string
	UserID    string // the owner who started the turn
	Entry     string // the provider entry that reached the limit
	State     string // LimitWaiting, LimitRunning, or LimitStopped
	ResetAt   time.Time
	NextAt    time.Time // the time of the next start
	Since     time.Time // the start of this wait
	Tries     int       // the tries in a row
	Continues int       // the continuations since the last message of the owner
	Outside   string    // a JSON text that the store does not read
}

// NewLimitStamp returns 4 random lower-case hex characters.
func NewLimitStamp() string {
	var b [2]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// limitWaitCols is the column list that scanLimitWait reads, in order.
const limitWaitCols = `id, stamp, session_key, session_id, user_id, entry, state, reset_at, next_at, since,
	tries, continues, outside`

// limitMS returns t as Unix ms. The zero time gives 0.
func limitMS(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

// limitTime is the reverse of limitMS. It returns the time in UTC.
func limitTime(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// limitOutside returns the text to store. An empty text is an empty JSON object.
func limitOutside(s string) string {
	if s == "" {
		return "{}"
	}
	return s
}

func scanLimitWait(row interface{ Scan(...any) error }) (LimitWait, error) {
	var w LimitWait
	var reset, next, since int64
	err := row.Scan(&w.ID, &w.Stamp, &w.Key, &w.SessionID, &w.UserID, &w.Entry, &w.State, &reset, &next, &since,
		&w.Tries, &w.Continues, &w.Outside)
	w.ResetAt, w.NextAt, w.Since = limitTime(reset), limitTime(next), limitTime(since)
	return w, err
}

// queryLimitWaits returns the rows of query. It closes the rows before it returns.
func (s *Store) queryLimitWaits(ctx context.Context, query string, args ...any) ([]LimitWait, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("sessions: read the limit waits: %w", err)
	}
	defer rows.Close()
	var out []LimitWait
	for rows.Next() {
		w, err := scanLimitWait(rows)
		if err != nil {
			return nil, fmt.Errorf("sessions: read the limit waits: %w", err)
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sessions: read the limit waits: %w", err)
	}
	return out, nil
}

// LimitWaitByKey returns the wait of key, or nil when the key has none.
func (s *Store) LimitWaitByKey(ctx context.Context, key string) (*LimitWait, error) {
	w, err := scanLimitWait(s.db.QueryRowContext(ctx,
		`SELECT `+limitWaitCols+` FROM limit_waits WHERE session_key = ?`, key))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("sessions: read the limit wait of %s: %w", key, err)
	}
	return &w, nil
}

// LimitWaits returns all waits in the order of their next start.
func (s *Store) LimitWaits(ctx context.Context) ([]LimitWait, error) {
	return s.queryLimitWaits(ctx, `SELECT `+limitWaitCols+` FROM limit_waits ORDER BY next_at, id`)
}

// DueLimitWaits returns the waiting rows with a next start that is not later than now.
func (s *Store) DueLimitWaits(ctx context.Context, now time.Time) ([]LimitWait, error) {
	return s.queryLimitWaits(ctx, `SELECT `+limitWaitCols+` FROM limit_waits
		WHERE state = ? AND next_at <= ? ORDER BY next_at, id`, LimitWaiting, now.UnixMilli())
}

// PutLimitWait stores w in place of the row of its key. The new row has a new id and a new
// stamp, so a button of the old row matches nothing.
func (s *Store) PutLimitWait(ctx context.Context, w LimitWait) (LimitWait, error) {
	w.Stamp, w.Outside = NewLimitStamp(), limitOutside(w.Outside)
	res, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO limit_waits (stamp, session_key, session_id,
		user_id, entry, state, reset_at, next_at, since, tries, continues, outside)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		w.Stamp, w.Key, w.SessionID, w.UserID, w.Entry, w.State, limitMS(w.ResetAt), limitMS(w.NextAt),
		limitMS(w.Since), w.Tries, w.Continues, w.Outside)
	if err != nil {
		return LimitWait{}, fmt.Errorf("sessions: store the limit wait of %s: %w", w.Key, err)
	}
	if w.ID, err = res.LastInsertId(); err != nil {
		return LimitWait{}, fmt.Errorf("sessions: store the limit wait of %s: %w", w.Key, err)
	}
	return w, nil
}

// ChangeLimitWait writes next over the row that has the id, the stamp, and the state of old.
// It does not change the id and the key. ok is false when no row matches, because another
// change came first.
func (s *Store) ChangeLimitWait(ctx context.Context, old, next LimitWait) (ok bool, err error) {
	res, err := s.db.ExecContext(ctx, `UPDATE limit_waits SET stamp = ?, session_id = ?, user_id = ?, entry = ?,
		state = ?, reset_at = ?, next_at = ?, since = ?, tries = ?, continues = ?, outside = ?
		WHERE id = ? AND stamp = ? AND state = ?`,
		next.Stamp, next.SessionID, next.UserID, next.Entry, next.State, limitMS(next.ResetAt),
		limitMS(next.NextAt), limitMS(next.Since), next.Tries, next.Continues, limitOutside(next.Outside),
		old.ID, old.Stamp, old.State)
	if err != nil {
		return false, fmt.Errorf("sessions: change the limit wait of %s: %w", old.Key, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("sessions: change the limit wait of %s: %w", old.Key, err)
	}
	return n > 0, nil
}

// DeleteLimitWait deletes the row that has the id, the stamp, and the state of w. ok is false
// when no row matches.
func (s *Store) DeleteLimitWait(ctx context.Context, w LimitWait) (ok bool, err error) {
	n, err := s.deleteLimitWaits(ctx, `DELETE FROM limit_waits WHERE id = ? AND stamp = ? AND state = ?`,
		w.ID, w.Stamp, w.State)
	if err != nil {
		return false, fmt.Errorf("sessions: delete the limit wait of %s: %w", w.Key, err)
	}
	return n > 0, nil
}

// DeleteLimitWaitKey deletes the row of key in each state. ok is false when the key has none.
func (s *Store) DeleteLimitWaitKey(ctx context.Context, key string) (ok bool, err error) {
	n, err := s.deleteLimitWaits(ctx, `DELETE FROM limit_waits WHERE session_key = ?`, key)
	if err != nil {
		return false, fmt.Errorf("sessions: delete the limit wait of %s: %w", key, err)
	}
	return n > 0, nil
}

// PruneLimitWaits deletes the stopped rows that are older than before, and returns their
// number. The later one of since and next_at gives the age, because the planned time of a
// stopped row can be much older than its stop.
func (s *Store) PruneLimitWaits(ctx context.Context, before time.Time) (int, error) {
	n, err := s.deleteLimitWaits(ctx, `DELETE FROM limit_waits WHERE state = ? AND max(since, next_at) < ?`,
		LimitStopped, before.UnixMilli())
	if err != nil {
		return 0, fmt.Errorf("sessions: prune the limit waits: %w", err)
	}
	return int(n), nil
}

// deleteLimitWaits runs one DELETE and returns the number of rows that it deleted.
func (s *Store) deleteLimitWaits(ctx context.Context, query string, args ...any) (int64, error) {
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// MemberWroteSince reports whether the session holds a user row of a member, or an observed row,
// from since or later. The model reads an observed row with the next user message, so it also
// counts as a message of another person.
func (s *Store) MemberWroteSince(ctx context.Context, sessionID string, since time.Time) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM messages
		WHERE session_id = ? AND role = 'user' AND (member = 1 OR observed = 1) AND timestamp >= ?)`,
		sessionID, since.UnixMilli()).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("sessions: read the member messages of %s: %w", sessionID, err)
	}
	return found, nil
}
