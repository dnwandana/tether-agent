package agent

import (
	"strconv"
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/security"
)

// testNote returns a restore note of one file in the form that /rollback writes.
func testNote(file string) string {
	return RollbackNotePrefix + `the owner restored 1 file in "app" to the state before the turn "fix the tests". ` +
		`The changes of that turn are gone from these files: "` + file + `"]`
}

// wrappedNote returns a restore note with a list that is long enough for the untrusted block.
func wrappedNote() string {
	var names []string
	for i := range 30 {
		names = append(names, `"internal/pkg`+strconv.Itoa(i)+`/file.go"`)
	}
	return RollbackNotePrefix + `the owner restored 30 files in "app" to the state before the turn "fix the tests". ` +
		`The changes of that turn are gone from these files: ` +
		security.WrapUntrusted("restored file names", strings.Join(names, ", ")) + "]"
}

func TestRollbackNoteGoesInFrontOfTheNextUserMessage(t *testing.T) {
	fp := scripted(text("ok"), text("ok again"))
	a, sess := newAgent(t, fp)
	n1, n2 := testNote("a.go"), testNote("b.go")
	if err := a.AddRollbackNote(ctx, sess.ID, n1); err != nil {
		t.Fatal(err)
	}
	if err := a.AddRollbackNote(ctx, sess.ID, n2); err != nil {
		t.Fatal(err)
	}
	if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go on", Toolsets: all(), System: "SYS"}); err != nil {
		t.Fatal(err)
	}
	want := n1 + "\n" + n2 + "\n\ngo on"
	if msgs := messages(t, a, sess.ID); msgs[0].Msg.Content != want {
		t.Fatalf("the saved user row is %q, want %q", msgs[0].Msg.Content, want)
	}
	if got := fp.requests[0].Messages[0].Content; got != want {
		t.Fatalf("the request has %q", got)
	}
	if fp.requests[0].System != "SYS" {
		t.Fatal("the note must not change the system prompt:", fp.requests[0].System)
	}
	if _, ok, err := a.DB.KVGet(ctx, "rollback_note:"+sess.ID); err != nil || ok {
		t.Fatalf("the key must be gone after the save: ok %v, err %v", ok, err)
	}
	if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "next", Toolsets: all(), System: "SYS"}); err != nil {
		t.Fatal(err)
	}
	msgs := messages(t, a, sess.ID)
	if last := msgs[len(msgs)-2].Msg.Content; last != "next" {
		t.Fatalf("the second turn gets no note: %q", last)
	}
}

func TestRollbackNoteIsForItsSessionOnly(t *testing.T) {
	fp := scripted(text("ok"))
	a, sess := newAgent(t, fp)
	other, err := a.Store.Create(ctx, sessionsFor("cli:other"))
	if err != nil {
		t.Fatal(err)
	}
	if err := a.AddRollbackNote(ctx, other.ID, testNote("a.go")); err != nil {
		t.Fatal(err)
	}
	if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go", Toolsets: all(), System: "SYS"}); err != nil {
		t.Fatal(err)
	}
	if got := messages(t, a, sess.ID)[0].Msg.Content; got != "go" {
		t.Fatalf("another session got the note: %q", got)
	}
	if v, ok, err := a.DB.KVGet(ctx, "rollback_note:"+other.ID); err != nil || !ok || v != testNote("a.go") {
		t.Fatalf("the note of the other session must stay: %q %v %v", v, ok, err)
	}
}

func TestAddRollbackNoteNeedsTheDB(t *testing.T) {
	a := &Agent{}
	if err := a.AddRollbackNote(ctx, "s1", testNote("a.go")); err == nil {
		t.Fatal("an agent with no state.db must refuse the note")
	}
}

// TestTakeBackRollbackNote removes one recorded note from the waiting notes, at each place.
func TestTakeBackRollbackNote(t *testing.T) {
	a, sess := newAgent(t, scripted())
	n1, n2, n3 := testNote("a.go"), wrappedNote(), testNote("c.go")
	for i, n := range []string{n1, n2, n3} {
		if err := a.AddRollbackNoteFor(ctx, sess.ID, n, "undo"+strconv.Itoa(i)); err != nil {
			t.Fatal(err)
		}
	}
	steps := []struct {
		undo string
		ok   bool
		want string
	}{
		{"undo1", true, n1 + "\n" + n3},
		{"undo1", false, n1 + "\n" + n3},
		{"no-such-point", false, n1 + "\n" + n3},
		{"undo2", true, n1},
		{"undo0", true, ""},
	}
	for _, s := range steps {
		ok, err := a.TakeBackRollbackNote(ctx, sess.ID, s.undo)
		if err != nil || ok != s.ok {
			t.Fatalf("%s: got %v, %v; want %v", s.undo, ok, err, s.ok)
		}
		v, found, err := a.DB.KVGet(ctx, "rollback_note:"+sess.ID)
		if err != nil || v != s.want || found != (s.want != "") {
			t.Fatalf("%s: note %q (found %v), want %q", s.undo, v, found, s.want)
		}
	}
}

// TestTakeBackAfterTheTurnReadTheNote: the next turn removes the records, so a take back
// finds nothing.
func TestTakeBackAfterTheTurnReadTheNote(t *testing.T) {
	a, sess := newAgent(t, scripted(text("ok")))
	if err := a.AddRollbackNoteFor(ctx, sess.ID, testNote("a.go"), "undo"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go", Toolsets: all(), System: "SYS"}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := a.DB.KVGet(ctx, "rollback_note_undo:"+sess.ID); err != nil || ok {
		t.Fatalf("the turn must remove the records: ok %v, err %v", ok, err)
	}
	if ok, err := a.TakeBackRollbackNote(ctx, sess.ID, "undo"); err != nil || ok {
		t.Fatalf("got %v, %v; want false", ok, err)
	}
}
