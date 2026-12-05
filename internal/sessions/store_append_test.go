package sessions

import (
	"context"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/dbtest"
	"github.com/dnwandana/tether-agent/internal/provider"
)

// TestAppendIsAtomic checks that a failed last_active update leaves no message row. The
// deadline makes a wait on the one connection fail the test, not hang it.
func TestAppendIsAtomic(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	d := dbtest.Open(t)
	s := New(d)
	sess, err := s.Create(ctx, Session{Key: "cli:user", Source: "cli", Kind: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `CREATE TRIGGER test_abort_last_active
		BEFORE UPDATE OF last_active ON sessions
		BEGIN SELECT RAISE(ABORT, 'test: the last_active update is refused'); END`); err != nil {
		t.Fatal(err)
	}
	msg := provider.Message{Role: provider.RoleUser, Content: "hi"}
	id, err := s.Append(ctx, sess.ID, msg, MessageMeta{})
	if ctx.Err() != nil {
		t.Fatal("Append waited on the one connection:", ctx.Err())
	}
	if err == nil {
		t.Fatal("Append must fail when the last_active update fails")
	}
	if id != 0 {
		t.Fatalf("Append returned id %d, want 0", id)
	}
	var n int
	if err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE session_id = ?`, sess.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("%d message rows stay after the failed Append, want 0", n)
	}
	// The rollback frees the connection, so the next Append works.
	if _, err := d.ExecContext(ctx, `DROP TRIGGER test_abort_last_active`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(ctx, sess.ID, msg, MessageMeta{}); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE session_id = ?`, sess.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("%d message rows, want 1", n)
	}
}
