package ctxmgr

import (
	"context"
	"fmt"
	"time"

	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// Selection is the compaction that the model view of one session uses.
type Selection struct {
	Comps   []Compaction // no row, or the one row that the view uses
	Skipped int64        // the id of the newest row when the view does not use it, else 0
}

// SelectCompaction returns the newest compaction of the session when its summary is usable
// (UsableSummary). Else it returns the last usable one, or no row. When that repaired view is
// larger than window, it returns the newest row, because a request over the window fails. fixed
// is the estimate of the system prompt and the tool schemas (EstimateFixed), or 0. A window of 0
// or less skips the test of the size.
func SelectCompaction(ctx context.Context, d *db.DB, sessionID string, stored []sessions.StoredMessage, window, fixed int) (Selection, error) {
	if d == nil {
		return Selection{}, nil
	}
	newest, usable, err := newestAndUsable(ctx, d, sessionID)
	if err != nil || newest == nil {
		return Selection{}, err
	}
	// The newest row is usable.
	if usable != nil && usable.ID == newest.ID {
		return Selection{Comps: []Compaction{*newest}}, nil
	}
	sel := Selection{Skipped: newest.ID}
	if usable != nil {
		sel.Comps = []Compaction{*usable}
	}
	if window > 0 && ViewSize(0, 0, fixed, BuildStoredView(stored, sel.Comps)) > window {
		return Selection{Comps: []Compaction{*newest}}, nil
	}
	return sel, nil
}

// newestAndUsable returns the newest compaction of the session and the newest one with a usable
// summary. Each is nil when there is no such row. It closes the rows before it returns, because
// state.db has one connection.
func newestAndUsable(ctx context.Context, d *db.DB, sessionID string) (newest, usable *Compaction, err error) {
	fail := func(err error) (*Compaction, *Compaction, error) {
		return nil, nil, fmt.Errorf("compaction: read the compactions of %s: %w", sessionID, err)
	}
	rows, err := d.QueryContext(ctx, `SELECT id, from_message_id, upto_message_id, summary, created_at
		FROM compactions WHERE session_id = ? ORDER BY id DESC`, sessionID)
	if err != nil {
		return fail(err)
	}
	defer rows.Close()
	for usable == nil && rows.Next() {
		var (
			c  Compaction
			at int64
		)
		if err := rows.Scan(&c.ID, &c.FromMessageID, &c.UptoMessageID, &c.Summary, &at); err != nil {
			return fail(err)
		}
		c.CreatedAt = time.UnixMilli(at).UTC()
		if newest == nil {
			newest = &c
		}
		if UsableSummary(c.Summary) {
			usable = &c
		}
	}
	if err := rows.Err(); err != nil {
		return fail(err)
	}
	return newest, usable, nil
}

// promptCount returns the result of lastPrompt for the selection. When a row is skipped and the
// full estimate of view is larger than the size from the count, it returns 0, 0. An old count can
// be from the small view of the skipped row, so it does not hold the messages that came back.
func promptCount(stored []sessions.StoredMessage, sel Selection, fixed int, view []StoredView) (tokens int, atMessage int64) {
	tokens, atMessage = lastPrompt(stored, sel.Comps)
	if sel.Skipped != 0 && ViewSize(0, 0, fixed, view) > ViewSize(tokens, atMessage, fixed, view) {
		return 0, 0
	}
	return tokens, atMessage
}

// logRepair writes one warning for each session whose view does not use the newest summary.
func (c *Compactor) logRepair(sessionID string, sel Selection) {
	if sel.Skipped == 0 {
		return
	}
	c.mu.Lock()
	done := c.repaired[sessionID]
	if !done {
		if c.repaired == nil {
			c.repaired = map[string]bool{}
		}
		c.repaired[sessionID] = true
	}
	c.mu.Unlock()
	if done {
		return
	}
	var used int64
	if len(sel.Comps) > 0 {
		used = sel.Comps[0].ID
	}
	c.logger().Warn("the newest compaction summary is not usable; the view uses the last usable one",
		"session", sessionID, "skipped", sel.Skipped, "used", used)
}
