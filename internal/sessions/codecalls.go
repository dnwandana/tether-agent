package sessions

import (
	"context"
	"fmt"
	"time"
)

// CodeCall is one tool call that an execute_code script made through the RPC server.
type CodeCall struct {
	SessionID   string    // the session of the script
	ToolCallID  string    // the id of the execute_code call
	Seq         int       // the start order in the script, from 1
	Tool        string    // the real tool name
	ArgsHead    string    // the cleaned main argument, at most 200 runes
	ResultBytes int       // the size of the result text
	IsError     bool      // true when the call failed
	DurationMS  int64     // the run time in milliseconds
	At          time.Time // the start of the call
}

// RecordCodeCall stores one script call.
func (s *Store) RecordCodeCall(ctx context.Context, c CodeCall) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO code_calls (session_id, tool_call_id, seq, tool, args_head,
		result_bytes, is_error, duration_ms, at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.SessionID, c.ToolCallID, c.Seq, c.Tool, c.ArgsHead, c.ResultBytes, boolInt(c.IsError),
		c.DurationMS, c.At.UnixMilli())
	if err != nil {
		return fmt.Errorf("sessions: record a script call of %s: %w", c.ToolCallID, err)
	}
	return nil
}

// CodeCalls returns the script calls of one execute_code call, ordered by seq. The id of a call
// can repeat in a session, so from and to limit the start time. Both are Unix ms and inclusive.
// The value to == 0 means no upper bound.
func (s *Store) CodeCalls(ctx context.Context, sessionID, callID string, from, to int64) ([]CodeCall, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT session_id, tool_call_id, seq, tool, args_head, result_bytes,
		is_error, duration_ms, at FROM code_calls
		WHERE session_id = ? AND tool_call_id = ? AND at >= ? AND (? = 0 OR at <= ?)
		ORDER BY seq, id`, sessionID, callID, from, to, to)
	if err != nil {
		return nil, fmt.Errorf("sessions: read the script calls of %s: %w", callID, err)
	}
	var out []CodeCall
	for rows.Next() {
		var c CodeCall
		var isErr int
		var at int64
		if err := rows.Scan(&c.SessionID, &c.ToolCallID, &c.Seq, &c.Tool, &c.ArgsHead, &c.ResultBytes,
			&isErr, &c.DurationMS, &at); err != nil {
			rows.Close()
			return nil, fmt.Errorf("sessions: read the script calls of %s: %w", callID, err)
		}
		c.IsError = isErr != 0
		c.At = time.UnixMilli(at).UTC()
		out = append(out, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sessions: read the script calls of %s: %w", callID, err)
	}
	return out, nil
}

// ClearCodeCallArgs empties args_head of the rows that start before the cutoff. The rows stay,
// so the tool names, the counts, the errors, and the times stay with the session. It returns the
// number of rows that it changed.
func (s *Store) ClearCodeCallArgs(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE code_calls SET args_head = '' WHERE at < ? AND args_head <> ''`,
		before.UnixMilli())
	if err != nil {
		return 0, fmt.Errorf("sessions: clear the script call args: %w", err)
	}
	return res.RowsAffected()
}
