package agent

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/ctxmgr"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// appendRow stores m in the session and returns its id.
func appendRow(t *testing.T, a *Agent, sessID string, m provider.Message, meta sessions.MessageMeta) int64 {
	t.Helper()
	id, err := a.Store.Append(ctx, sessID, m, meta)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestTurnHistoryRefreshReadsOnlyNewRows(t *testing.T) {
	a, sess := newAgent(t, scripted())
	first := appendRow(t, a, sess.ID, user("one"), sessions.MessageMeta{})
	appendRow(t, a, sess.ID, assistant("two"), sessions.MessageMeta{})
	h := newTurnHistory(a.Store, sess.ID)
	if err := h.load(ctx); err != nil || len(h.rows()) != 2 {
		t.Fatal(len(h.rows()), err)
	}
	// Production never deletes a row of a running session. The delete here shows that
	// refresh does not read the old rows again.
	if _, err := a.DB.ExecContext(ctx, `DELETE FROM messages WHERE id = ?`, first); err != nil {
		t.Fatal(err)
	}
	third := appendRow(t, a, sess.ID, user("three"), sessions.MessageMeta{})
	if err := h.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	got := h.rows()
	if len(got) != 3 || got[0].ID != first || got[2].ID != third || got[2].Msg.Content != "three" {
		t.Fatalf("refresh must add only the new row: %+v", got)
	}
	if err := h.refresh(ctx); err != nil || len(h.rows()) != 3 {
		t.Fatal("a refresh with no new row adds nothing:", len(h.rows()), err)
	}
}

func TestTurnHistorySteerRowFinalText(t *testing.T) {
	a, sess := newAgent(t, scripted())
	appendRow(t, a, sess.ID, user("go"), sessions.MessageMeta{})
	h := newTurnHistory(a.Store, sess.ID)
	if err := h.load(ctx); err != nil {
		t.Fatal(err)
	}
	appendRow(t, a, sess.ID, asst("c1"), sessions.MessageMeta{})
	toolID := appendRow(t, a, sess.ID, res("c1"), sessions.MessageMeta{})
	// steerStored changes the new tool row before the refresh of the next round.
	const final = "ok\n\nalso check y"
	if _, err := a.DB.ExecContext(ctx, `UPDATE messages SET content = ? WHERE id = ?`, final, toolID); err != nil {
		t.Fatal(err)
	}
	if err := h.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	rows := h.rows()
	if last := rows[len(rows)-1]; last.ID != toolID || last.Msg.Content != final {
		t.Fatalf("the steer row must show with its final text: %+v", last)
	}
}

func TestTurnHistoryRowOfAnotherWriter(t *testing.T) {
	a, sess := newAgent(t, scripted())
	appendRow(t, a, sess.ID, user("go"), sessions.MessageMeta{})
	h := newTurnHistory(a.Store, sess.ID)
	if err := h.load(ctx); err != nil {
		t.Fatal(err)
	}
	// Telegram saves an observed row of the shared session while the turn runs.
	obs := appendRow(t, a, sess.ID, user("[Carol|333]\nlate talk"), sessions.MessageMeta{Observed: true})
	if err := h.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	rows := h.rows()
	if last := rows[len(rows)-1]; last.ID != obs || !last.Meta.Observed {
		t.Fatalf("the row of another writer must show after refresh: %+v", last)
	}
}

// TestTurnHistoryMidTurnCompaction compacts the session in round 2. The request of round 3
// from turnHistory must equal the request that a full read gives, byte for byte.
func TestTurnHistoryMidTurnCompaction(t *testing.T) {
	fp := scripted(
		toolCalls(tc("c1", "big", `{}`)), // round 1: under the compaction limit
		text("SUM"),                      // round 2: the summary call of the compaction
		toolCalls(tc("c2", "echo", `{"s":"y"}`)),
		text("done"), // round 3
	)
	a, sess := newAgent(t, fp, bigTool{n: 1600}, echoTool{})
	a.Cfg.Providers["primary"] = config.Provider{Format: "openai", Model: "test-model", ContextWindow: 2000}
	a.Compactor = &ctxmgr.Compactor{Store: a.Store, DB: a.DB, Cfg: a.Cfg.Context}
	// 40 rows stay under the trigger in round 1. The tool output puts round 2 over it, and
	// after the compaction the view is under it again, so round 3 does not compact.
	seedHistory(t, a, sess.ID, 40)
	var full []sessions.StoredMessage
	a.beforeCall = func(round int) {
		if round == 3 {
			// No steer waits, so this read sees the rows that the refresh of round 3 sees.
			var err error
			if full, err = a.Store.Messages(ctx, sess.ID); err != nil {
				t.Error(err)
			}
		}
	}
	res, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go", Toolsets: all(), Sink: &recSink{}})
	if err != nil || res.Final != "done" {
		t.Fatal(res, err)
	}
	if len(fp.requests) != 4 || fp.requests[0].System == ctxmgr.SummaryPrompt ||
		fp.requests[1].System != ctxmgr.SummaryPrompt {
		t.Fatalf("want round 1, the summary call in round 2, round 2, and round 3, got %d requests", len(fp.requests))
	}
	view, err := a.viewOf(ctx, sess.ID, full, nil)
	if err != nil {
		t.Fatal(err)
	}
	view = withObserved(view, lastAddressed(view))
	want := make([]provider.Message, len(view))
	for i, sm := range view {
		want[i] = sm.Msg
	}
	got, _ := json.Marshal(fp.requests[3].Messages)
	exp, _ := json.Marshal(want)
	if !bytes.Equal(got, exp) {
		t.Fatalf("the request of round 3 differs from a full read:\ngot  %s\nwant %s", got, exp)
	}
}
