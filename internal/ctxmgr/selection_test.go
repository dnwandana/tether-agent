package ctxmgr

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// addRow saves one compaction row that is older than each message of the session. It returns
// the row as SelectCompaction reads it.
func addRow(t *testing.T, c *Compactor, sessID string, from, upto int64, summary string) Compaction {
	t.Helper()
	res, err := c.DB.ExecContext(ctx, `INSERT INTO compactions (session_id, from_message_id, upto_message_id, summary, created_at)
		VALUES (?, ?, ?, ?, 5)`, sessID, from, upto, summary)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return Compaction{ID: id, FromMessageID: from, UptoMessageID: upto, Summary: summary, CreatedAt: time.UnixMilli(5).UTC()}
}

// storedOf returns the stored messages of the session.
func storedOf(t *testing.T, c *Compactor, sessID string) []sessions.StoredMessage {
	t.Helper()
	stored, err := c.Store.Messages(ctx, sessID)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

// The 80 messages of the session are about 1520 tokens.
func TestSelectCompaction(t *testing.T) {
	const bad = "##"
	for _, tc := range []struct {
		name          string
		rows          []string // the summaries, oldest first
		window, fixed int
		use           int  // the index of the row in use, or -1
		skipped       bool // Skipped is the id of the newest row
	}{
		{"no row", nil, 2000, 0, -1, false},
		{"one good row", []string{okSummary}, 2000, 0, 0, false},
		{"a good row over the window", []string{okSummary}, 100, 0, 0, false},
		{"a good row on a bad row", []string{bad, okSummary}, 2000, 0, 1, false},
		{"one bad row on top", []string{okSummary, bad}, 2000, 0, 0, true},
		{"two bad rows on top", []string{okSummary, bad, bad}, 2000, 0, 0, true},
		{"the last of two good rows", []string{okSummary, okSummary, bad}, 2000, 0, 1, true},
		{"only bad rows", []string{bad, bad}, 2000, 0, -1, true},
		{"the repaired view is over the window", []string{okSummary, bad, bad}, 1000, 0, 2, false},
		{"all messages are over the window", []string{bad, bad}, 1000, 0, 1, false},
		{"the fixed part is over the window", []string{okSummary, bad}, 2000, 1000, 1, false},
		{"no window", []string{okSummary, bad}, 0, 5000, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, sess, _ := compactorWithSession(t, 80)
			stored := storedOf(t, c, sess.ID)
			var want Selection
			for i, summary := range tc.rows {
				row := addRow(t, c, sess.ID, stored[3].ID, stored[9+10*i].ID, summary)
				if i == tc.use {
					want.Comps = []Compaction{row}
				}
				if tc.skipped {
					want.Skipped = row.ID
				}
			}
			got, err := SelectCompaction(ctx, c.DB, sess.ID, stored, tc.window, tc.fixed)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("got %+v %v, want %+v", got, err, want)
			}
			// The state.db has one connection, so this read blocks when the rows are open.
			storedOf(t, c, sess.ID)
		})
	}
}

func TestSelectCompactionWithNoDatabase(t *testing.T) {
	if got, err := SelectCompaction(ctx, nil, "s", nil, 2000, 0); err != nil || !reflect.DeepEqual(got, Selection{}) {
		t.Fatal(got, err)
	}
}

func TestSelectCompactionReadError(t *testing.T) {
	c, sess, _ := compactorWithSession(t, 4)
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := SelectCompaction(cctx, c.DB, sess.ID, nil, 0, 0); err == nil || !strings.Contains(err.Error(), "compaction: read the compactions of "+sess.ID) {
		t.Fatal(err)
	}
}

// A fork copies all rows, so its view has the same repair.
func TestSelectCompactionInAFork(t *testing.T) {
	c, sess, _ := compactorWithSession(t, 80)
	stored := storedOf(t, c, sess.ID)
	addRow(t, c, sess.ID, stored[3].ID, stored[9].ID, okSummary)
	addRow(t, c, sess.ID, stored[3].ID, stored[59].ID, "##")
	f, err := c.Store.Fork(ctx, sess.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	copies := storedOf(t, c, f.ID)
	sel, err := SelectCompaction(ctx, c.DB, f.ID, copies, 2000, 0)
	if err != nil || sel.Skipped == 0 || len(sel.Comps) != 1 || sel.Comps[0].Summary != okSummary {
		t.Fatalf("%+v %v", sel, err)
	}
	// 3 messages, the summary of 7 messages, and the 70 messages after it.
	view := BuildStoredView(copies, sel.Comps)
	if len(view) != 3+1+70 || view[4].ID != copies[10].ID {
		t.Fatal(len(view), view[4])
	}
}

// addAnswer appends one response whose prompt had tokens tokens. It returns its id.
func addAnswer(t *testing.T, c *Compactor, sessID string, tokens int) int64 {
	t.Helper()
	id, err := c.Store.Append(ctx, sessID, provider.Message{Role: provider.RoleAssistant, Content: "answer"},
		sessions.MessageMeta{Usage: provider.Usage{InputTokens: tokens}})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// A count from the small view of the bad row is too low for the repaired view, so it does
// not count. The count of the first call after the repair counts.
func TestPromptCount(t *testing.T) {
	c, sess, _ := compactorWithSession(t, 80)
	stored := storedOf(t, c, sess.ID)
	good := addRow(t, c, sess.ID, stored[3].ID, stored[9].ID, okSummary)
	bad := addRow(t, c, sess.ID, stored[3].ID, stored[59].ID, "##")
	sel := Selection{Comps: []Compaction{good}, Skipped: bad.ID}

	old := addAnswer(t, c, sess.ID, 500)
	stored = storedOf(t, c, sess.ID)
	view := BuildStoredView(stored, sel.Comps)
	if tokens, at := promptCount(stored, sel, 0, view); tokens != 0 || at != 0 {
		t.Fatal("before the first call, the count is from the small view:", tokens, at)
	}
	if tokens, at := promptCount(stored, Selection{Comps: sel.Comps}, 0, view); tokens != 500 || at != old-1 {
		t.Fatal("with no skipped row, the count is the count of lastPrompt:", tokens, at)
	}

	first := addAnswer(t, c, sess.ID, 1900)
	stored = storedOf(t, c, sess.ID)
	view = BuildStoredView(stored, sel.Comps)
	if tokens, at := promptCount(stored, sel, 0, view); tokens != 1900 || at != first-1 {
		t.Fatal("after the first call, the count is correct:", tokens, at)
	}
}

// Maybe uses the last good summary: its size check counts the messages that come back, and
// the new range starts at the start of the good row.
func TestMaybeCompactsARepairedSession(t *testing.T) {
	c, sess, fp := compactorWithSession(t, 30)
	if _, err := c.Store.Append(ctx, sess.ID, provider.Message{Role: provider.RoleUser, Content: "message 030 from the web"},
		sessions.MessageMeta{Outside: []string{"web_fetch"}}); err != nil {
		t.Fatal(err)
	}
	appendPlain(t, c.Store, sess.ID, 31, 49)
	stored := storedOf(t, c, sess.ID)
	good := addRow(t, c, sess.ID, stored[3].ID, stored[9].ID, okSummary)
	// Another start shows which row gives the range.
	addRow(t, c, sess.ID, stored[5].ID, stored[59].ID, "##")
	addAnswer(t, c, sess.ID, 500)
	stored = storedOf(t, c, sess.ID)
	var outside []string
	c.OnCompact = func(_ context.Context, _ *sessions.Session, _ []provider.Message, _, _ int, out []string) {
		outside = out
	}
	view := BuildStoredView(stored, []Compaction{good})

	// The trigger is 1000 tokens. The old count of 500 does not trigger, but the view does.
	res, _, err := c.Maybe(ctx, sess, fp, 2000, false, stored, 0)
	if err != nil || res.Replaced == 0 {
		t.Fatal(res, err)
	}
	all, err := LoadCompactions(ctx, c.DB, sess.ID)
	if err != nil || len(all) != 3 {
		t.Fatal(all, err)
	}
	if all[2].FromMessageID != good.FromMessageID || all[2].UptoMessageID != stored[60].ID {
		t.Fatalf("the range is %d to %d", all[2].FromMessageID, all[2].UptoMessageID)
	}
	if want := ViewSize(0, 0, 0, view); res.TokensBefore != want {
		t.Fatalf("TokensBefore %d, want %d", res.TokensBefore, want)
	}
	if want := ViewSize(0, 0, 0, BuildStoredView(stored, all)); res.TokensAfter != want {
		t.Fatalf("TokensAfter %d, want %d", res.TokensAfter, want)
	}
	body := fp.requests[0].Messages[0].Content
	if !strings.Contains(body, "[PREVIOUS SUMMARY]:\n"+okSummary) || !strings.Contains(body, "message 010") {
		t.Fatal(body)
	}
	if !reflect.DeepEqual(outside, []string{"web_fetch"}) {
		t.Fatal(outside)
	}
}

// Each session with a skipped row gives one warning in the log of the process.
func TestMaybeLogsTheRepairOnce(t *testing.T) {
	for _, tc := range []struct {
		name string
		good bool // a good row is under the bad row
	}{{"with a good row", true}, {"with no good row", false}} {
		t.Run(tc.name, func(t *testing.T) {
			c, sess, fp := compactorWithSession(t, 80)
			var logs bytes.Buffer
			c.Log = slog.New(slog.NewTextHandler(&logs, nil))
			stored := storedOf(t, c, sess.ID)
			var want []Compaction
			var used int64
			if tc.good {
				row := addRow(t, c, sess.ID, stored[3].ID, stored[9].ID, okSummary)
				want, used = []Compaction{row}, row.ID
			}
			bad := addRow(t, c, sess.ID, stored[3].ID, stored[59].ID, "##")
			for range 2 {
				res, comps, err := c.Maybe(ctx, sess, fp, 1_000_000, false, stored, 0)
				if err != nil || res != (Result{}) || !reflect.DeepEqual(comps, want) {
					t.Fatalf("%+v %+v %v", res, comps, err)
				}
			}
			line := fmt.Sprintf("session=%s skipped=%d used=%d\n", sess.ID, bad.ID, used)
			if n := strings.Count(logs.String(), "level=WARN"); n != 1 || !strings.Contains(logs.String(), line) {
				t.Fatalf("want one warning with %q, got:\n%s", line, logs.String())
			}
		})
	}
}
