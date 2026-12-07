package sessions

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/provider"
)

func TestRow(t *testing.T) {
	ctx := context.Background()
	st, sess := newStoreSession(t)
	add := func(role provider.Role, meta MessageMeta) {
		t.Helper()
		if _, err := st.Append(ctx, sess.ID, provider.Message{Role: role, Content: "x"}, meta); err != nil {
			t.Fatal(err)
		}
	}
	add(provider.RoleUser, MessageMeta{})
	add(provider.RoleAssistant, MessageMeta{Model: "glm-4.7", CostUSD: new(0.25)})
	add(provider.RoleAssistant, MessageMeta{Model: "glm-4.7", CostUSD: new(0.5)})
	r, err := st.Row(ctx, sess.ID)
	if err != nil || r.CostUSD != 0.75 || r.Unpriced || r.MessageCount != 3 {
		t.Fatal(r, err)
	}
	add(provider.RoleAssistant, MessageMeta{Model: "glm-4.7"})
	if r, err := st.Row(ctx, sess.ID); err != nil || r.CostUSD != 0.75 || !r.Unpriced {
		t.Fatal(r, err)
	}
	// The copies of a fork are older than the fork, so they do not count for the fork.
	time.Sleep(2 * time.Millisecond)
	f, err := st.Fork(ctx, sess.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if r, err := st.Row(ctx, f.ID); err != nil || r.CostUSD != 0 || r.Unpriced {
		t.Fatal(r, err)
	}
	if _, err := st.Row(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestHasMessage(t *testing.T) {
	ctx := context.Background()
	st, sess := newStoreSession(t)
	a, err := st.Append(ctx, sess.ID, provider.Message{Role: provider.RoleUser, Content: "a"}, MessageMeta{})
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.Append(ctx, sess.ID, provider.Message{Role: provider.RoleAssistant, Content: "b"}, MessageMeta{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		op   string
		ref  int64
		want bool
	}{{"<", a, false}, {"<=", a, true}, {">", b, false}, {">=", b, true}, {"<", b, true}} {
		got, err := st.HasMessage(ctx, sess.ID, c.op, c.ref)
		if err != nil || got != c.want {
			t.Fatalf("%s %d: got %v, %v", c.op, c.ref, got, err)
		}
	}
	if _, err := st.HasMessage(ctx, sess.ID, "; DROP", a); err == nil {
		t.Fatal("want an error for a bad operator")
	}
	if n, err := st.LastMessageID(ctx, sess.ID); err != nil || n != b {
		t.Fatal("the messages table is damaged", n, err)
	}
}

func TestToolResultAndArgs(t *testing.T) {
	ctx := context.Background()
	st, sess := newStoreSession(t)
	asst, err := st.Append(ctx, sess.ID, provider.Message{Role: provider.RoleAssistant,
		ToolCalls: []provider.ToolCall{{ID: "c1", Name: "read_file", Args: `{"path":"a"}`}}}, MessageMeta{})
	if err != nil {
		t.Fatal(err)
	}
	tool, err := st.Append(ctx, sess.ID, provider.Message{Role: provider.RoleTool, ToolCallID: "c1", ToolName: "read_file", Content: "hi"}, MessageMeta{})
	if err != nil {
		t.Fatal(err)
	}
	m, err := st.ToolResult(ctx, sess.ID, "c1")
	if err != nil || m.ID != tool || m.Msg.ToolName != "read_file" || m.Msg.Content != "hi" {
		t.Fatal(m, err)
	}
	if _, err := st.ToolResult(ctx, sess.ID, "c9"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	args, at, err := st.ToolCallArgs(ctx, sess.ID, "c1", tool, "")
	if err != nil || string(args) != `{"path":"a"}` || at.IsZero() {
		t.Fatal(string(args), at, err)
	}
	if _, _, err := st.ToolCallArgs(ctx, sess.ID, "c1", 0, "execute_code"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, _, err := st.ToolCallArgs(ctx, sess.ID, "c1", asst, ""); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestLastMessageID(t *testing.T) {
	ctx := context.Background()
	st, sess := newStoreSession(t)
	if n, err := st.LastMessageID(ctx, sess.ID); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	var last int64
	for range 3 {
		id, err := st.Append(ctx, sess.ID, provider.Message{Role: provider.RoleUser, Content: "x"}, MessageMeta{})
		if err != nil {
			t.Fatal(err)
		}
		last = id
	}
	if n, err := st.LastMessageID(ctx, sess.ID); err != nil || n != last {
		t.Fatal(n, last, err)
	}
}
