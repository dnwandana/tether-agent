package sessions

import (
	"context"
	"fmt"
	"time"

	"github.com/dnwandana/tether-agent/internal/db"
)

// forkBeforeTx runs just before Fork starts its transaction. Tests set it to write in
// that gap. It is nil in the program.
var forkBeforeTx func()

// Fork copies the session with the id into a new session with parent_id set to id. The
// copy has all the messages in order, all the compaction rows, and all the script call rows.
// The compaction rows get the message ids of the copies. An empty title gives
// "<old title> (fork)", or "New session (fork)" when the old session has no title, so no
// title shows an id.
// All copies happen in one transaction, so a failure leaves no partial session.
// The copies keep their old timestamps and their token counts. The compactor reads the
// counts. The usage report does not count a copy, because the copy is older than the fork.
func (s *Store) Fork(ctx context.Context, id, title string) (*Session, error) {
	return s.fork(ctx, id, title, false, nil)
}

// ForkInto is Fork into another key. The copy gets the key, the source, and the chat
// id, an empty thread and user, and the kind "chat", so the rules of the new key apply
// to it. The new source and user hide who wrote the user rows, so the rows of a source that
// has no owner words get the member flag.
func (s *Store) ForkInto(ctx context.Context, id, key, source, chatID, title string) (*Session, error) {
	return s.fork(ctx, id, title, true, func(f *Session) {
		f.Key, f.Source, f.ChatID = key, source, chatID
		f.ThreadID, f.UserID = "", ""
		f.Kind = "chat"
	})
}

// ownerSource reports whether the user rows of a session with this source and user id can come
// from an owner.
func (s *Store) ownerSource(source, userID string) bool {
	if s.OwnerSource != nil {
		return s.OwnerSource(source, userID)
	}
	return source == "cli" || source == "dashboard"
}

// fork copies the session with the id. set, when not nil, changes the fields of the
// copy before the insert. newSource is true when set changes the source and the user.
func (s *Store) fork(ctx context.Context, id, title string, newSource bool, set func(f *Session)) (*Session, error) {
	orig, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if title == "" {
		title = orig.Title + " (fork)"
		if orig.Title == "" {
			title = "New session (fork)"
		}
	}
	// A run that is not a chat has a user text of the program or of the model. OwnerSource can
	// query the database, so it runs before the transaction.
	notOwner := orig.Kind != "chat" || (newSource && !s.ownerSource(orig.Source, orig.UserID))
	if forkBeforeTx != nil {
		forkBeforeTx()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("sessions: fork %s: %w", id, err)
	}
	defer tx.Rollback()
	// The database has one connection, so no message of the original can be written
	// after this time and before the copy. A row can still have the same millisecond as
	// now, or a later time after a clock step. So the fork starts 1 ms after the newest
	// copied row at the earliest, and each copy is older than the fork.
	var newest int64
	if err := tx.QueryRowContext(ctx, `SELECT MAX(
		COALESCE((SELECT MAX(timestamp) FROM messages WHERE session_id = ?), 0),
		COALESCE((SELECT MAX(created_at) FROM compactions WHERE session_id = ?), 0))`,
		id, id).Scan(&newest); err != nil {
		return nil, fmt.Errorf("sessions: fork %s: %w", id, err)
	}
	now := time.Now().UTC()
	if after := time.UnixMilli(newest + 1).UTC(); now.Before(after) {
		now = after
	}
	f := *orig
	f.ID = newID(now)
	f.ParentID = orig.ID
	f.Title = title
	f.StartedAt, f.LastActive = now, now
	f.Archived = false
	if set != nil {
		set(&f)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO sessions (`+sessionCols+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?)`,
		f.ID, f.Key, f.Source, f.ChatID, f.ThreadID, f.UserID, f.Title, f.ModelOverride,
		f.PromptOverride, f.ParentID, f.Kind, now.UnixMilli(), now.UnixMilli(), f.Effort); err != nil {
		return nil, fmt.Errorf("sessions: fork %s: %w", id, err)
	}

	// Read all the ids first: the connection pool has one connection, so the rows must
	// close before the next statement.
	ids, err := db.Column[int64](ctx, tx, `SELECT id FROM messages WHERE session_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, fmt.Errorf("sessions: fork %s: %w", id, err)
	}
	newIDs := make(map[int64]int64, len(ids))
	for _, old := range ids {
		res, err := tx.ExecContext(ctx, `INSERT INTO messages (session_id, role, content, tool_call_id,
			tool_calls, tool_name, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, latency_ms,
			latency_first_ms, cost_usd, model, provider, finish_reason, compacted, observed, timestamp,
			reasoning, outside, member, is_error, duration_ms)
			SELECT ?, role, content, tool_call_id, tool_calls, tool_name, input_tokens, output_tokens,
			cache_read_tokens, cache_write_tokens, latency_ms, latency_first_ms, cost_usd, model, provider, finish_reason,
			compacted, observed, timestamp, reasoning, outside,
			CASE WHEN ? AND role = 'user' THEN 1 ELSE member END, is_error, duration_ms
			FROM messages WHERE id = ?`, f.ID, notOwner, old)
		if err != nil {
			return nil, fmt.Errorf("sessions: fork %s: copy message %d: %w", id, old, err)
		}
		if newIDs[old], err = res.LastInsertId(); err != nil {
			return nil, fmt.Errorf("sessions: fork %s: copy message %d: %w", id, old, err)
		}
	}

	// One statement copies the script calls, so no rows stay open. The copies keep at, so the
	// time windows of the readers still match the copied messages.
	if _, err := tx.ExecContext(ctx, `INSERT INTO code_calls (session_id, tool_call_id, seq, tool,
		args_head, result_bytes, is_error, duration_ms, at)
		SELECT ?, tool_call_id, seq, tool, args_head, result_bytes, is_error, duration_ms, at
		FROM code_calls WHERE session_id = ?`, f.ID, id); err != nil {
		return nil, fmt.Errorf("sessions: fork %s: copy the script calls: %w", id, err)
	}

	type compaction struct {
		from, upto, at int64
		summary        string
	}
	rows, err := tx.QueryContext(ctx, `SELECT from_message_id, upto_message_id, summary, created_at
		FROM compactions WHERE session_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, fmt.Errorf("sessions: fork %s: %w", id, err)
	}
	var comps []compaction
	for rows.Next() {
		var c compaction
		if err := rows.Scan(&c.from, &c.upto, &c.summary, &c.at); err != nil {
			rows.Close()
			return nil, fmt.Errorf("sessions: fork %s: %w", id, err)
		}
		comps = append(comps, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sessions: fork %s: %w", id, err)
	}
	for _, c := range comps {
		if _, err := tx.ExecContext(ctx, `INSERT INTO compactions (session_id, from_message_id,
			upto_message_id, summary, created_at) VALUES (?, ?, ?, ?, ?)`,
			f.ID, newIDs[c.from], newIDs[c.upto], c.summary, c.at); err != nil {
			return nil, fmt.Errorf("sessions: fork %s: copy a compaction: %w", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("sessions: fork %s: %w", id, err)
	}
	return &f, nil
}
