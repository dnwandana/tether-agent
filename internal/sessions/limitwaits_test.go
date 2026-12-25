package sessions

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/provider"
)

// waitAt is the fixed clock of the wait tests.
var waitAt = time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

// putWait writes one waiting row of key that is due at next.
func putWait(t *testing.T, s *Store, key string, next time.Time) LimitWait {
	t.Helper()
	w, err := s.PutLimitWait(context.Background(), LimitWait{Key: key, SessionID: "s-" + key, UserID: "42", Entry: "primary",
		State: LimitWaiting, NextAt: next, Since: waitAt})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// sameWait compares two rows. It compares the times as moments.
func sameWait(a, b LimitWait) bool {
	if !a.ResetAt.Equal(b.ResetAt) || !a.NextAt.Equal(b.NextAt) || !a.Since.Equal(b.Since) {
		return false
	}
	a.ResetAt, a.NextAt, a.Since = b.ResetAt, b.NextAt, b.Since
	return a == b
}

func TestLimitWaitPutAndRead(t *testing.T) {
	s, ctx := New(openTestDB(t)), context.Background()
	if w, err := s.LimitWaitByKey(ctx, "k1"); w != nil || err != nil {
		t.Fatal(w, err)
	}
	in := LimitWait{Key: "k1", SessionID: "s1", UserID: "42", Entry: "primary", State: LimitWaiting,
		ResetAt: waitAt.Add(time.Hour), NextAt: waitAt.Add(61 * time.Minute), Since: waitAt, Tries: 2, Continues: 1,
		Outside: `{"Sources":["web_fetch"]}`}
	first, err := s.PutLimitWait(ctx, in)
	if err != nil || first.ID == 0 || !regexp.MustCompile(`^[0-9a-f]{4}$`).MatchString(first.Stamp) {
		t.Fatalf("%+v %v", first, err)
	}
	in.ID, in.Stamp = first.ID, first.Stamp
	got, err := s.LimitWaitByKey(ctx, "k1")
	if err != nil || got == nil || !sameWait(*got, in) || !sameWait(first, in) {
		t.Fatalf("%+v %v", got, err)
	}
	// A second put replaces the row and gives a new id. An unknown reset reads as the zero time.
	second := putWait(t, s, "k1", waitAt)
	got, err = s.LimitWaitByKey(ctx, "k1")
	if err != nil || got.ID != second.ID || second.ID == first.ID || !got.ResetAt.IsZero() || got.Outside != "{}" || second.Outside != "{}" {
		t.Fatalf("%+v %v", got, err)
	}
	if all, err := s.LimitWaits(ctx); err != nil || len(all) != 1 {
		t.Fatal(all, err)
	}
}

func TestDueLimitWaits(t *testing.T) {
	s, ctx := New(openTestDB(t)), context.Background()
	putWait(t, s, "late", waitAt)
	putWait(t, s, "early", waitAt.Add(-time.Hour))
	putWait(t, s, "future", waitAt.Add(time.Millisecond))
	for key, state := range map[string]string{"running": LimitRunning, "stopped": LimitStopped} {
		w := putWait(t, s, key, waitAt.Add(-time.Hour))
		next := w
		next.State = state
		if ok, err := s.ChangeLimitWait(ctx, w, next); !ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	due, err := s.DueLimitWaits(ctx, waitAt)
	if err != nil || len(due) != 2 || due[0].Key != "early" || due[1].Key != "late" {
		t.Fatalf("%+v %v", due, err)
	}
	// The rows are closed, so another query can run in the loop.
	for _, w := range due {
		if ok, err := s.DeleteLimitWait(ctx, w); !ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	if all, err := s.LimitWaits(ctx); err != nil || len(all) != 3 {
		t.Fatal(all, err)
	}
}

// Each state change compares the id, the stamp, and the old state. The second change loses.
func TestChangeLimitWaitCompares(t *testing.T) {
	s, ctx := New(openTestDB(t)), context.Background()
	w := putWait(t, s, "k1", waitAt)
	run := w
	run.State, run.Continues, run.Tries, run.Stamp = LimitRunning, 1, 3, "ffff"
	run.ResetAt, run.NextAt, run.Since = waitAt.Add(time.Hour), waitAt.Add(2*time.Hour), waitAt.Add(time.Minute)
	run.SessionID, run.UserID, run.Entry, run.Outside = "s2", "43", "fallback", `{"Hosts":["a.example"]}`
	if ok, err := s.ChangeLimitWait(ctx, w, run); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if got, err := s.LimitWaitByKey(ctx, "k1"); err != nil || !sameWait(*got, run) {
		t.Fatalf("%+v %v", got, err)
	}
	if ok, err := s.ChangeLimitWait(ctx, w, run); ok || err != nil {
		t.Fatal("the second change must lose:", ok, err)
	}
	for name, change := range map[string]func(*LimitWait){
		"id":    func(x *LimitWait) { x.ID++ },
		"stamp": func(x *LimitWait) { x.Stamp = "0000" },
		"state": func(x *LimitWait) { x.State = LimitWaiting },
	} {
		old := run
		change(&old)
		if ok, err := s.ChangeLimitWait(ctx, old, w); ok || err != nil {
			t.Fatalf("change with another %s: %v %v", name, ok, err)
		}
		if ok, err := s.DeleteLimitWait(ctx, old); ok || err != nil {
			t.Fatalf("delete with another %s: %v %v", name, ok, err)
		}
	}
	if ok, err := s.DeleteLimitWait(ctx, run); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := s.DeleteLimitWait(ctx, run); ok || err != nil {
		t.Fatal(ok, err)
	}
}

func TestDeleteLimitWaitKeyAndPrune(t *testing.T) {
	s, ctx := New(openTestDB(t)), context.Background()
	putWait(t, s, "k1", waitAt)
	if ok, err := s.DeleteLimitWaitKey(ctx, "k1"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := s.DeleteLimitWaitKey(ctx, "k1"); ok || err != nil {
		t.Fatal(ok, err)
	}
	old := waitAt.Add(-31 * 24 * time.Hour)
	putWait(t, s, "old waiting", old)
	// The planned time is old, but the stop is new.
	late := putWait(t, s, "late stopped", old)
	asked := late
	asked.State = LimitStopped
	if ok, err := s.ChangeLimitWait(ctx, late, asked); !ok || err != nil {
		t.Fatal(ok, err)
	}
	for key, next := range map[string]time.Time{"old stopped": old, "new stopped": waitAt} {
		w := putWait(t, s, key, next)
		stop := w
		stop.State, stop.Since = LimitStopped, next
		if ok, err := s.ChangeLimitWait(ctx, w, stop); !ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	if n, err := s.PruneLimitWaits(ctx, waitAt.Add(-30*24*time.Hour)); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	if w, err := s.LimitWaitByKey(ctx, "old stopped"); w != nil || err != nil {
		t.Fatal(w, err)
	}
	if all, err := s.LimitWaits(ctx); err != nil || len(all) != 3 {
		t.Fatal(all, err)
	}
}

func TestMemberWroteSince(t *testing.T) {
	d := openTestDB(t)
	s, ctx := New(d), context.Background()
	add := func(session string, at time.Time, meta MessageMeta) {
		t.Helper()
		id, err := s.Append(ctx, session, provider.Message{Role: provider.RoleUser, Content: "x"}, meta)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.ExecContext(ctx, `UPDATE messages SET timestamp = ? WHERE id = ?`, at.UnixMilli(), id); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want bool) {
		t.Helper()
		if got, err := s.MemberWroteSince(ctx, "s1", waitAt); got != want || err != nil {
			t.Fatal(got, err)
		}
	}
	check(false)
	add("s1", waitAt.Add(-time.Minute), MessageMeta{Member: true}) // before the wait
	add("s1", waitAt.Add(time.Minute), MessageMeta{})              // the owner
	add("s2", waitAt.Add(time.Minute), MessageMeta{Member: true})  // another session
	check(false)
	for _, meta := range []MessageMeta{{Member: true}, {Observed: true}} {
		if _, err := d.ExecContext(ctx, `DELETE FROM messages WHERE session_id = 's1'`); err != nil {
			t.Fatal(err)
		}
		check(false)
		add("s1", waitAt, meta)
		check(true)
	}
}
