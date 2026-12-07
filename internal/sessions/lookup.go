package sessions

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/dnwandana/tether-agent/internal/db"
)

// HasMessage reports whether the session has a message with an id that compares to ref by op.
// The op must be one of <, <=, >, or >=. Any other op gives an error and runs no query, because
// the op goes into the SQL text.
func (s *Store) HasMessage(ctx context.Context, id, op string, ref int64) (bool, error) {
	switch op {
	case "<", "<=", ">", ">=":
	default:
		return false, fmt.Errorf("sessions: has message: bad operator %q", op)
	}
	got, err := db.Column[bool](ctx, s.db, `SELECT EXISTS (SELECT 1 FROM messages WHERE session_id = ? AND id `+op+` ?)`, id, ref)
	if err != nil {
		return false, fmt.Errorf("sessions: has message of %s: %w", id, err)
	}
	return len(got) > 0 && got[0], nil
}

// ToolResult returns the first tool row of the session with the tool call id. The error wraps
// ErrNotFound when no row matches.
func (s *Store) ToolResult(ctx context.Context, id, call string) (StoredMessage, error) {
	var m StoredMessage
	var at int64
	err := s.db.QueryRowContext(ctx, `SELECT id, tool_name, content, timestamp FROM messages
		WHERE session_id = ? AND role = 'tool' AND tool_call_id = ? ORDER BY id LIMIT 1`, id, call).
		Scan(&m.ID, &m.Msg.ToolName, &m.Msg.Content, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return m, fmt.Errorf("sessions: no tool result %s in %s: %w", call, id, ErrNotFound)
	}
	if err != nil {
		return m, fmt.Errorf("sessions: tool result of %s: %w", id, err)
	}
	m.Msg.Role = "tool"
	m.Msg.ToolCallID = call
	m.At = time.UnixMilli(at).UTC()
	return m, nil
}

// ToolCallArgs returns the arguments and the time of the newest assistant row whose tool calls
// hold the call id. A beforeID above 0 limits the search to rows with a lower id. A name that is
// not empty limits the search to calls of that tool. The error wraps ErrNotFound when no row
// matches.
func (s *Store) ToolCallArgs(ctx context.Context, id, call string, beforeID int64, name string) (json.RawMessage, time.Time, error) {
	query := `SELECT json_extract(j.value, '$.Args'), a.timestamp FROM messages a, json_each(a.tool_calls) j
		WHERE a.session_id = ? AND a.role = 'assistant' AND json_extract(j.value, '$.ID') = ?`
	args := []any{id, call}
	if beforeID > 0 {
		query += ` AND a.id < ?`
		args = append(args, beforeID)
	}
	if name != "" {
		query += ` AND json_extract(j.value, '$.Name') = ?`
		args = append(args, name)
	}
	query += ` ORDER BY a.id DESC LIMIT 1`
	var raw sql.NullString
	var at int64
	err := s.db.QueryRowContext(ctx, query, args...).Scan(&raw, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, time.Time{}, fmt.Errorf("sessions: no tool call %s in %s: %w", call, id, ErrNotFound)
	}
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("sessions: tool call of %s: %w", id, err)
	}
	return json.RawMessage(raw.String), time.UnixMilli(at).UTC(), nil
}

// LastMessageID returns the highest message id of the session, or 0 when it has no message.
func (s *Store) LastMessageID(ctx context.Context, id string) (int64, error) {
	got, err := db.Column[int64](ctx, s.db, `SELECT COALESCE(MAX(id), 0) FROM messages WHERE session_id = ?`, id)
	if err != nil {
		return 0, fmt.Errorf("sessions: last message of %s: %w", id, err)
	}
	if len(got) == 0 {
		return 0, nil
	}
	return got[0], nil
}
