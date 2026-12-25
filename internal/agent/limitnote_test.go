package agent

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// failingNotes returns an Agent whose calls all fail before a good event, and its session.
func failingNotes(t *testing.T) (*Agent, *sessions.Session, *fakeProv) {
	t.Helper()
	fp := scriptedForever(step{err: errors.New("no")})
	a, sess := newAgent(t, fp)
	return a, sess, fp
}

// noteTurn runs one turn with the note and ReuseNote.
func noteTurn(t *testing.T, a *Agent, sess *sessions.Session, system string) {
	t.Helper()
	if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: LimitNote, System: system, ReuseNote: true}); err == nil {
		t.Fatal("the script must fail")
	}
}

func TestReuseNoteKeepsOneRow(t *testing.T) {
	a, sess, fp := failingNotes(t)
	if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "fix it", System: "SYS"}); err == nil {
		t.Fatal("the script must fail")
	}
	for range 25 {
		noteTurn(t, a, sess, "SYS")
	}
	msgs := messages(t, a, sess.ID)
	if len(msgs) != 2 || msgs[0].Msg.Content != "fix it" || msgs[1].Msg.Content != LimitNote {
		t.Fatalf("%d rows", len(msgs))
	}
	last := fp.requests[len(fp.requests)-1].Messages
	if len(last) != 2 || last[1].Content != LimitNote {
		t.Fatalf("the request has the note one time: %+v", last)
	}
	// Without ReuseNote, each turn saves its row.
	if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: LimitNote, System: "SYS"}); err == nil || len(messages(t, a, sess.ID)) != 3 {
		t.Fatal(err, len(messages(t, a, sess.ID)))
	}
}

// With a prefix due, the row of an earlier day gets no reuse.
func TestReuseNoteChecksTheDate(t *testing.T) {
	a, sess, _ := failingNotes(t)
	frozen := time.Now().Add(-72 * time.Hour)
	a.Prompts = NewPromptCache(func(context.Context, *sessions.Session, PromptKey, string) (string, time.Time) {
		return "FROZEN", frozen
	})
	noteTurn(t, a, sess, "")
	noteTurn(t, a, sess, "")
	msgs := messages(t, a, sess.ID)
	if len(msgs) != 1 || !strings.HasPrefix(msgs[0].Msg.Content, "[now: ") || !strings.HasSuffix(msgs[0].Msg.Content, LimitNote) {
		t.Fatalf("one row on one day: %+v", msgs)
	}
	yesterday := func() {
		t.Helper()
		if _, err := a.DB.ExecContext(ctx, `UPDATE messages SET timestamp = ?`, time.Now().Add(-24*time.Hour).UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}
	yesterday()
	noteTurn(t, a, sess, "")
	noteTurn(t, a, sess, "")
	if n := len(messages(t, a, sess.ID)); n != 2 {
		t.Fatal("the next day adds one row:", n)
	}
	// An explicit system prompt has no frozen time, so no prefix is due and an old row is good.
	yesterday()
	noteTurn(t, a, sess, "SYS")
	if n := len(messages(t, a, sess.ID)); n != 2 {
		t.Fatal("no prefix is due:", n)
	}
}

func TestReuseNoteNeedsTheSameLastRow(t *testing.T) {
	add := func(role provider.Role, content string, meta sessions.MessageMeta) func(*testing.T, *Agent, string) {
		return func(t *testing.T, a *Agent, id string) {
			if _, err := a.Store.Append(ctx, id, provider.Message{Role: role, Content: content}, meta); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, c := range []struct {
		name  string
		setup func(*testing.T, *Agent, string)
		saved int // the rows that the turn adds
	}{
		{"the note", add(provider.RoleUser, LimitNote, sessions.MessageMeta{}), 0},
		{"another text", add(provider.RoleUser, "hello", sessions.MessageMeta{}), 1},
		{"a partial answer", add(provider.RoleAssistant, LimitNote, sessions.MessageMeta{}), 1},
		{"a member row", add(provider.RoleUser, LimitNote, sessions.MessageMeta{Member: true}), 1},
		{"an observed row", add(provider.RoleUser, LimitNote, sessions.MessageMeta{Observed: true}), 1},
		{"no row", func(*testing.T, *Agent, string) {}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, sess, _ := failingNotes(t)
			c.setup(t, a, sess.ID)
			before := len(messages(t, a, sess.ID))
			noteTurn(t, a, sess, "SYS")
			if n := len(messages(t, a, sess.ID)) - before; n != c.saved {
				t.Fatal("rows added:", n)
			}
		})
	}
}

func TestReuseNoteWithAPendingRollbackNote(t *testing.T) {
	a, sess, _ := failingNotes(t)
	noteTurn(t, a, sess, "SYS")
	if err := a.AddRollbackNote(ctx, sess.ID, testNote("a.go")); err != nil {
		t.Fatal(err)
	}
	noteTurn(t, a, sess, "SYS")
	msgs := messages(t, a, sess.ID)
	if len(msgs) != 2 || msgs[1].Msg.Content != testNote("a.go")+"\n\n"+LimitNote {
		t.Fatalf("%+v", msgs)
	}
	if _, ok, err := a.DB.KVGet(ctx, "rollback_note:"+sess.ID); err != nil || ok {
		t.Fatal("the turn must take the note:", ok, err)
	}
}

func TestTurnOutsideFacts(t *testing.T) {
	a, sess := newAgent(t, scripted(text("ok")))
	a.queueOutside(sess.Key, tools.OutsideFacts{Sources: []string{"mcp_x"}})
	res, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go", OutsideFacts: tools.OutsideFacts{
		Sources: []string{"web_fetch"}, Hosts: []string{"a.example"}, ToolCounts: map[string]int{"web_fetch": 2}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{"web_fetch", "mcp_x"} {
		if !slices.Contains(res.Outside.Sources, src) || !slices.Contains(messages(t, a, sess.ID)[0].Meta.Outside, src) {
			t.Fatalf("%s is missing: %+v", src, res.Outside)
		}
	}
	if !slices.Contains(res.Outside.Hosts, "a.example") || res.Outside.ToolCounts["web_fetch"] != 2 {
		t.Fatalf("%+v", res.Outside)
	}
}

func TestTitleText(t *testing.T) {
	a, sess := newAgent(t, scripted())
	add := func(content string, meta sessions.MessageMeta) {
		if _, err := a.Store.Append(ctx, sess.ID, provider.Message{Role: provider.RoleUser, Content: content}, meta); err != nil {
			t.Fatal(err)
		}
	}
	if got := a.TitleText(ctx, sess.ID); got != "" {
		t.Fatal(got)
	}
	add(LimitNote, sessions.MessageMeta{})
	add("group talk", sessions.MessageMeta{Observed: true})
	add("member talk", sessions.MessageMeta{Member: true})
	if got := a.TitleText(ctx, sess.ID); got != "" {
		t.Fatal(got)
	}
	add("[now: 2026-12-25 09:14 +07] fix the build", sessions.MessageMeta{})
	add("later text", sessions.MessageMeta{})
	if got := a.TitleText(ctx, sess.ID); got != "fix the build" {
		t.Fatal(got)
	}
}
