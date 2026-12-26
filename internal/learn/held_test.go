package learn

import (
	"context"
	"reflect"
	"regexp"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/memory"
)

func TestHeldStamp(t *testing.T) {
	ctx := context.Background()
	h := NewHeld(noticesDB(t))
	t0 := time.Unix(1764100000, 0)
	h.now = func() time.Time { return t0 }
	got, err := h.Add(ctx, HeldWrite{Op: memory.Op{Action: "add", Target: "memory", Content: "x", Source: "chat"},
		Source: "chat", SessionID: "s1", SessionKey: "cli:t", Sources: []string{"web_fetch"}})
	if err != nil || !regexp.MustCompile(`^[0-9a-f]{4}$`).MatchString(got.Stamp) {
		t.Fatalf("%+v %v", got, err)
	}
	back, err := h.Get(ctx, got.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, got) {
		t.Fatalf("got %+v, want %+v", back, got)
	}
}

func TestHeldWaiting(t *testing.T) {
	ctx := context.Background()
	h := NewHeld(noticesDB(t))
	const entry = "Never send a file unless I ask"
	row, err := h.Add(ctx, HeldWrite{Op: memory.Op{Action: "move", To: "file", Target: "rule", Topic: "inbox-user",
		OldText: "Never send", Source: "tidy"}, MatchedEntry: entry, Source: "tidy", SessionKey: "cli:t"})
	if err != nil {
		t.Fatal(err)
	}
	add, err := h.Add(ctx, HeldWrite{Op: memory.Op{Action: "add", Target: "memory", Content: "x", Source: "tidy"}, Source: "tidy"})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		op      memory.Op
		matched string
		want    int64
	}{
		{memory.Op{Action: "move", Target: "rule", Topic: "inbox-user"}, entry, row.ID},
		{memory.Op{Action: "move", Target: "memory", Topic: "inbox-user"}, entry, row.ID},
		{memory.Op{Action: "move", Target: "rule", Topic: "inbox-memory"}, entry, 0},
		{memory.Op{Action: "move", Target: "rule", Topic: "inbox-user"}, "Never send", 0},
		{memory.Op{Action: "add", Target: "memory", Content: "x"}, "", add.ID},
		{memory.Op{Action: "add", Target: "memory", Content: "y"}, "", 0},
		{memory.Op{Action: "add", Target: "user", Content: "x"}, "", 0},
		{memory.Op{Action: "replace", Target: "memory", Content: "x"}, "", 0},
	} {
		if got, err := h.Waiting(ctx, c.op, c.matched); err != nil || got != c.want {
			t.Errorf("Waiting(%+v, %q) = %v, %v; want %v", c.op, c.matched, got, err, c.want)
		}
	}
	if err := h.SetState(ctx, row.ID, "dropped"); err != nil {
		t.Fatal(err)
	}
	if got, err := h.Waiting(ctx, row.Op, entry); err != nil || got != 0 {
		t.Fatal("a row that is not in the state held does not wait:", got, err)
	}
}
