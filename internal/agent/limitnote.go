package agent

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// LimitNote is the text of a turn that continues the work after the reset of a limit.
const LimitNote = "[System note: A usage limit of the model provider stopped your previous turn in this session. The limit is reset now. The conversation history is intact. Continue the task from the point where it stopped. When the user sent a message after the stop, that message has priority. Check the effect of your last tool call before you run a tool with a side effect again. Do not repeat finished work.]"

// TitleText returns the owner words of the first user row of the session that has some, or
// "". A session title comes from it, so LimitNote never becomes a title.
func (a *Agent) TitleText(ctx context.Context, sessionID string) string {
	msgs, err := a.Store.Messages(ctx, sessionID)
	if err != nil {
		slog.Warn("cannot read the messages for the title", "session", sessionID, "err", err)
		return ""
	}
	for _, m := range msgs {
		if m.Msg.Role != provider.RoleUser || m.Meta.Observed || m.Meta.Member {
			continue
		}
		if words := OwnerWords(m.Msg.Content); words != "" {
			return words
		}
	}
	return ""
}

// lastNote returns the last row of the session when a turn with the text content can use it
// as its user row. prefix is the time prefix that is due at now. A turn with no reuse saves
// a new row, so a read error only adds a row.
func (a *Agent) lastNote(ctx context.Context, sessionID, content, prefix string, now time.Time) (m sessions.StoredMessage, ok bool) {
	if a.DB == nil {
		return m, false
	}
	var (
		role, text       string
		observed, member bool
		at               int64
	)
	// Scan closes the row, so the one connection is free after this call.
	err := a.DB.QueryRowContext(ctx, `SELECT id, role, content, observed, member, timestamp FROM messages
		WHERE session_id = ? ORDER BY id DESC LIMIT 1`, sessionID).Scan(&m.ID, &role, &text, &observed, &member, &at)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			slog.Warn("cannot read the last message", "session", sessionID, "err", err)
		}
		return m, false
	}
	if provider.Role(role) != provider.RoleUser || observed || member || nowPrefixRe.ReplaceAllString(text, "") != content {
		return m, false
	}
	m.Msg = provider.Message{Role: provider.RoleUser, Content: text}
	m.At = time.UnixMilli(at)
	y, mon, d := m.At.In(now.Location()).Date()
	ny, nmon, nd := now.Date()
	if prefix != "" && (y != ny || mon != nmon || d != nd) {
		return m, false
	}
	return m, true
}
