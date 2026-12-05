package sessions_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/dbtest"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// afterFixture makes two sessions, appends 5 messages to the first and 2 to the second,
// and returns the store, the two session ids, and the 5 ids of the first session.
func afterFixture(t *testing.T) (*sessions.Store, string, string, []int64) {
	t.Helper()
	s := sessions.New(dbtest.Open(t))
	ctx := context.Background()
	a, err := s.Create(ctx, sessions.Session{Key: "after:a", Source: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Create(ctx, sessions.Session{Key: "after:b", Source: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	call := provider.ToolCall{ID: "c1", Name: "terminal", Args: `{"command":"ls"}`}
	msgs := []provider.Message{
		{Role: provider.RoleUser, Content: "one"},
		{Role: provider.RoleAssistant, Content: "two", ToolCalls: []provider.ToolCall{call}},
		{Role: provider.RoleTool, Content: "three", ToolCallID: "c1", ToolName: "terminal"},
		{Role: provider.RoleAssistant, Content: "four"},
		{Role: provider.RoleUser, Content: "five"},
	}
	var ids []int64
	for _, m := range msgs {
		id, err := s.Append(ctx, a.ID, m, sessions.MessageMeta{})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	for _, c := range []string{"x", "y"} {
		if _, err := s.Append(ctx, b.ID, provider.Message{Role: provider.RoleUser, Content: c}, sessions.MessageMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	return s, a.ID, b.ID, ids
}

func TestMessagesAfterReturnsTheNewerRows(t *testing.T) {
	s, a, _, ids := afterFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	all, err := s.Messages(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.MessagesAfter(ctx, a, ids[2])
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, all[3:]) {
		t.Fatalf("want the rows after id %d as Messages reads them,\ngot  %+v\nwant %+v", ids[2], got, all[3:])
	}
}

func TestMessagesAfterZeroIsAll(t *testing.T) {
	s, a, _, _ := afterFixture(t)
	all, err := s.Messages(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.MessagesAfter(context.Background(), a, 0)
	if err != nil || !reflect.DeepEqual(got, all) {
		t.Fatalf("afterID 0 must give all rows: %v\n%+v", err, got)
	}
}

func TestMessagesAfterLastIsEmpty(t *testing.T) {
	s, a, _, ids := afterFixture(t)
	got, err := s.MessagesAfter(context.Background(), a, ids[4])
	if err != nil || len(got) != 0 {
		t.Fatalf("no row after the last id: %v %+v", err, got)
	}
}

func TestMessagesAfterKeepsOtherSessionsOut(t *testing.T) {
	s, a, b, _ := afterFixture(t)
	got, err := s.MessagesAfter(context.Background(), a, 0)
	if err != nil || len(got) != 5 {
		t.Fatalf("want the 5 rows of session %s, got %d (%v)", a, len(got), err)
	}
	other, err := s.MessagesAfter(context.Background(), b, 0)
	if err != nil || len(other) != 2 {
		t.Fatalf("want the 2 rows of session %s, got %d (%v)", b, len(other), err)
	}
}

// A second query right after MessagesAfter must not wait for the one connection. A rows
// value that stays open would make it wait until the deadline.
func TestMessagesAfterClosesItsRows(t *testing.T) {
	s, a, _, ids := afterFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := s.MessagesAfter(ctx, a, ids[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Messages(ctx, a); err != nil {
		t.Fatal("the next query must run at once:", err)
	}
}
