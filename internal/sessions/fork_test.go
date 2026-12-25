package sessions

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/provider"
)

func TestForkCopiesAndIsolates(t *testing.T) {
	ctx := context.Background()
	s := New(openTestDB(t))
	orig := seedSession(t, s, 6)
	if err := s.SetModel(ctx, orig.ID, "cheap"); err != nil {
		t.Fatal(err)
	}
	f, err := s.Fork(ctx, orig.ID, "try B")
	if err != nil || f.ParentID != orig.ID || f.Title != "try B" || f.ID == orig.ID {
		t.Fatal(f, err)
	}
	if f.Key != orig.Key || f.Source != orig.Source || f.ModelOverride != "cheap" {
		t.Fatalf("%+v", f)
	}
	if got, err := s.Get(ctx, f.ID); err != nil || got.ParentID != orig.ID || got.Title != "try B" {
		t.Fatal(got, err)
	}
	if _, err := s.Append(ctx, f.ID, provider.Message{Role: provider.RoleUser, Content: "only in fork"}, MessageMeta{}); err != nil {
		t.Fatal(err)
	}
	a, _ := s.Messages(ctx, orig.ID)
	b, _ := s.Messages(ctx, f.ID)
	if len(a) != 6 || len(b) != 7 {
		t.Fatal(len(a), len(b))
	}
	for i := range a {
		if a[i].Msg.Content != b[i].Msg.Content || a[i].Msg.Role != b[i].Msg.Role || a[i].ID == b[i].ID {
			t.Fatalf("message %d: %+v vs %+v", i, a[i], b[i])
		}
	}
}

func TestForkDefaultTitle(t *testing.T) {
	ctx := context.Background()
	s := New(openTestDB(t))
	orig := seedSession(t, s, 2)
	f, err := s.Fork(ctx, orig.ID, "")
	if err != nil || f.Title != "infra talk (fork)" {
		t.Fatal(f, err)
	}
	if _, err := s.Fork(ctx, "nope", ""); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestForkUntitledTitle(t *testing.T) {
	ctx := context.Background()
	s := New(openTestDB(t))
	untitled, err := s.Create(ctx, Session{Key: "telegram:dm:1"})
	if err != nil {
		t.Fatal(err)
	}
	f, err := s.Fork(ctx, untitled.ID, "")
	if err != nil || f.Title != "New session (fork)" {
		t.Fatal(f, err)
	}
	titled, err := s.Create(ctx, Session{Key: "telegram:dm:1", Title: "Plan the Bali trip"})
	if err != nil {
		t.Fatal(err)
	}
	if f, err = s.Fork(ctx, titled.ID, ""); err != nil || f.Title != "Plan the Bali trip (fork)" {
		t.Fatal(f, err)
	}
}

func TestForkRemapsCompactionRows(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	s := New(d)
	orig := seedSession(t, s, 6)
	msgs, _ := s.Messages(ctx, orig.ID)
	if _, err := d.ExecContext(ctx, `INSERT INTO compactions (session_id, from_message_id, upto_message_id, summary, created_at)
		VALUES (?, ?, ?, 'sum', 5)`, orig.ID, msgs[1].ID, msgs[3].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `UPDATE messages SET compacted = 1 WHERE id = ?`, msgs[2].ID); err != nil {
		t.Fatal(err)
	}
	f, err := s.Fork(ctx, orig.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	fm, _ := s.Messages(ctx, f.ID)
	var from, upto, at int64
	var sum string
	if err := d.QueryRowContext(ctx, `SELECT from_message_id, upto_message_id, summary, created_at FROM compactions
		WHERE session_id = ?`, f.ID).Scan(&from, &upto, &sum, &at); err != nil {
		t.Fatal(err)
	}
	if from != fm[1].ID || upto != fm[3].ID || sum != "sum" || at != 5 {
		t.Fatal(from, upto, sum, at, fm[1].ID, fm[3].ID)
	}
	if !fm[2].Compacted {
		t.Fatal("the compacted flag must be copied")
	}
}

func TestForkKeepsEffortAndReasoning(t *testing.T) {
	ctx := context.Background()
	st, sess := newStoreSession(t)
	if err := st.SetEffort(ctx, sess.ID, "xhigh"); err != nil {
		t.Fatal(err)
	}
	r := &provider.Reasoning{Issuer: "anthropic https://api.anthropic.com claude", Output: []json.RawMessage{json.RawMessage(`{"type":"thinking","thinking":"t","signature":"S"}`)}}
	if _, err := st.Append(ctx, sess.ID, provider.Message{Role: provider.RoleUser, Content: "q"}, MessageMeta{}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append(ctx, sess.ID, provider.Message{Role: provider.RoleAssistant, Content: "a", Reasoning: r}, MessageMeta{}); err != nil {
		t.Fatal(err)
	}
	f, err := st.Fork(ctx, sess.ID, "")
	if err != nil || f.Effort != "xhigh" {
		t.Fatal(f, err)
	}
	got, err := st.Get(ctx, f.ID)
	if err != nil || got.Effort != "xhigh" {
		t.Fatal(got, err)
	}
	ms, err := st.Messages(ctx, f.ID)
	if err != nil || len(ms) != 2 || ms[0].Msg.Reasoning != nil || !reflect.DeepEqual(ms[1].Msg.Reasoning, r) {
		t.Fatal(err, ms)
	}
}

// The fork keeps the error flag and the duration of each tool row, so /trace in the fork shows
// the tool times. A NULL stays NULL.
func TestForkKeepsToolErrorAndDuration(t *testing.T) {
	ctx := context.Background()
	st, sess := newStoreSession(t)
	failed, ms := true, int64(1234)
	if _, err := st.Append(ctx, sess.ID, provider.Message{Role: provider.RoleUser, Content: "q"}, MessageMeta{}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append(ctx, sess.ID, provider.Message{Role: provider.RoleTool, Content: "exit code 1", ToolCallID: "c1", ToolName: "terminal"},
		MessageMeta{IsError: &failed, DurationMS: &ms}); err != nil {
		t.Fatal(err)
	}
	f, err := st.Fork(ctx, sess.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		isErr, dur sql.NullInt64
	}
	read := func(id string) []row {
		t.Helper()
		rs, err := st.db.QueryContext(ctx, `SELECT is_error, duration_ms FROM messages WHERE session_id = ? ORDER BY id`, id)
		if err != nil {
			t.Fatal(err)
		}
		defer rs.Close()
		var out []row
		for rs.Next() {
			var r row
			if err := rs.Scan(&r.isErr, &r.dur); err != nil {
				t.Fatal(err)
			}
			out = append(out, r)
		}
		if err := rs.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	want := []row{{}, {sql.NullInt64{Int64: 1, Valid: true}, sql.NullInt64{Int64: 1234, Valid: true}}}
	if got := read(sess.ID); !reflect.DeepEqual(got, want) {
		t.Fatalf("original: %+v", got)
	}
	if got := read(f.ID); !reflect.DeepEqual(got, want) {
		t.Fatalf("fork: got %+v, want %+v", got, want)
	}
}

// A row of the original can have the same millisecond as the fork, or a later time after a
// clock step. The fork must start after the newest copied message and compaction, so the
// usage report never counts a copy.
func TestForkStartsAfterTheNewestCopy(t *testing.T) {
	ctx := context.Background()
	s := New(openTestDB(t))
	orig := seedSession(t, s, 2)
	ahead := time.Now().Add(5 * time.Second).UnixMilli()
	mid, err := s.Append(ctx, orig.ID, provider.Message{Role: provider.RoleAssistant, Content: "answer"}, MessageMeta{Model: "glm-5.3"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE messages SET timestamp = ? WHERE id = ?`, ahead, mid); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO compactions (session_id, from_message_id,
		upto_message_id, summary, created_at) VALUES (?, ?, ?, 'sum', ?)`, orig.ID, mid, mid, ahead+1); err != nil {
		t.Fatal(err)
	}
	f, err := s.Fork(ctx, orig.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.StartedAt.UnixMilli(); got <= ahead+1 {
		t.Fatalf("fork start %d is not after the newest copy %d", got, ahead+1)
	}
}

func TestForkTakesStartTimeAfterBeginTx(t *testing.T) {
	ctx := context.Background()
	s := New(openTestDB(t))
	orig := seedSession(t, s, 2)
	forkBeforeTx = func() {
		if _, err := s.Append(ctx, orig.ID, provider.Message{Role: provider.RoleAssistant, Content: "late answer"}, MessageMeta{Model: "glm-5.3"}); err != nil {
			t.Error(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Cleanup(func() { forkBeforeTx = nil })
	f, err := s.Fork(ctx, orig.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, f.ID)
	if err != nil || got.StartedAt.UnixMilli() != f.StartedAt.UnixMilli() {
		t.Fatal(got, err)
	}
	ms, err := s.Messages(ctx, f.ID)
	if err != nil || len(ms) != 3 || ms[2].Msg.Content != "late answer" {
		t.Fatal(ms, err)
	}
	for _, m := range ms {
		if m.At.UnixMilli() >= got.StartedAt.UnixMilli() {
			t.Fatalf("copy %d at %d is not older than the fork start %d", m.ID, m.At.UnixMilli(), got.StartedAt.UnixMilli())
		}
	}
}

func TestForkIntoResetsSourceFields(t *testing.T) {
	ctx := context.Background()
	s := New(openTestDB(t))
	orig, err := s.Create(ctx, Session{Key: "telegram:-100:7", Source: "telegram", ChatID: "-100", ThreadID: "7",
		UserID: "42", Title: "infra talk"})
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"one", "two", "three"} {
		if _, err := s.Append(ctx, orig.ID, provider.Message{Role: provider.RoleUser, Content: text}, MessageMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetModel(ctx, orig.ID, "cheap"); err != nil {
		t.Fatal(err)
	}
	f, err := s.ForkInto(ctx, orig.ID, "dashboard:owner", "dashboard", "owner", "")
	if err != nil {
		t.Fatal(err)
	}
	check := func(got *Session) {
		t.Helper()
		if got.Key != "dashboard:owner" || got.Source != "dashboard" || got.ChatID != "owner" || got.ThreadID != "" ||
			got.UserID != "" || got.Kind != "chat" || got.ParentID != orig.ID || got.Title != "infra talk (fork)" ||
			got.ModelOverride != "cheap" || got.ID == orig.ID {
			t.Fatalf("%+v", got)
		}
	}
	check(f)
	stored, err := s.Get(ctx, f.ID)
	if err != nil {
		t.Fatal(err)
	}
	check(stored)
	if msgs, _ := s.Messages(ctx, f.ID); len(msgs) != 3 || msgs[2].Msg.Content != "three" {
		t.Fatalf("%+v", msgs)
	}
	if o, _ := s.Get(ctx, orig.ID); o.Key != "telegram:-100:7" || o.Source != "telegram" || o.UserID != "42" {
		t.Fatalf("the original must not change: %+v", o)
	}
	// A cron run becomes a chat session of the new key.
	run, _ := s.Create(ctx, Session{Key: "cron:j1", Source: "cron", Kind: "cron", Title: "nightly"})
	c, err := s.ForkInto(ctx, run.ID, "dashboard:owner", "dashboard", "owner", "nightly copy")
	if err != nil || c.Kind != "chat" || c.Title != "nightly copy" || c.Source != "dashboard" {
		t.Fatalf("%+v %v", c, err)
	}
	if _, err := s.ForkInto(ctx, "nope", "dashboard:owner", "dashboard", "owner", ""); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

// A fork copies the cache writes of each row.
func TestForkKeepsCacheWriteTokens(t *testing.T) {
	ctx := context.Background()
	st, sess := newStoreSession(t)
	if _, err := st.Append(ctx, sess.ID, provider.Message{Role: provider.RoleUser, Content: "q"}, MessageMeta{}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append(ctx, sess.ID, provider.Message{Role: provider.RoleAssistant, Content: "a"},
		MessageMeta{Usage: provider.Usage{InputTokens: 12, CacheReadTokens: 400, CacheWriteTokens: 1000}, Model: "claude-x"}); err != nil {
		t.Fatal(err)
	}
	f, err := st.Fork(ctx, sess.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	got, err := st.Messages(ctx, f.ID)
	if err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	if u := got[1].Meta.Usage; u.InputTokens != 12 || u.CacheReadTokens != 400 || u.CacheWriteTokens != 1000 {
		t.Fatalf("fork: %+v", u)
	}
	if got[0].Meta.Usage.CacheWriteTokens != 0 {
		t.Fatalf("fork user row: %+v", got[0].Meta.Usage)
	}
}

// codeCallRow is one code_calls row with no id and no session.
type codeCallRow struct {
	call, tool, args  string
	seq, bytes, isErr int
	dur, at           int64
}

// codeCallRows returns the code_calls rows of the session in the order of seq.
func codeCallRows(t *testing.T, s *Store, sessionID string) []codeCallRow {
	t.Helper()
	rows, err := s.db.QueryContext(context.Background(), `SELECT tool_call_id, tool, args_head, seq,
		result_bytes, is_error, duration_ms, at FROM code_calls WHERE session_id = ? ORDER BY seq, id`, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []codeCallRow
	for rows.Next() {
		var r codeCallRow
		if err := rows.Scan(&r.call, &r.tool, &r.args, &r.seq, &r.bytes, &r.isErr, &r.dur, &r.at); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestForkCopiesCodeCalls(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	s := New(d)
	orig := seedSession(t, s, 2)
	other := seedSession(t, s, 1)
	for _, q := range []struct {
		session, call, tool, args string
		seq, isErr                int
		at                        int64
	}{
		{orig.ID, "call_0", "web_fetch", "https://a.io", 1, 0, 1000},
		{orig.ID, "call_0", "terminal", "ls -la", 2, 1, 1005},
		{other.ID, "call_0", "read_file", "/tmp/x", 1, 0, 1000},
	} {
		if _, err := d.ExecContext(ctx, `INSERT INTO code_calls (session_id, tool_call_id, seq, tool, args_head,
			result_bytes, is_error, duration_ms, at) VALUES (?, ?, ?, ?, ?, 42, ?, 9, ?)`,
			q.session, q.call, q.seq, q.tool, q.args, q.isErr, q.at); err != nil {
			t.Fatal(err)
		}
	}
	want := []codeCallRow{
		{call: "call_0", tool: "web_fetch", args: "https://a.io", seq: 1, bytes: 42, isErr: 0, dur: 9, at: 1000},
		{call: "call_0", tool: "terminal", args: "ls -la", seq: 2, bytes: 42, isErr: 1, dur: 9, at: 1005},
	}
	f, err := s.Fork(ctx, orig.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := codeCallRows(t, s, f.ID); !reflect.DeepEqual(got, want) {
		t.Fatalf("fork rows %+v, want %+v (the copy keeps at)", got, want)
	}
	if got := codeCallRows(t, s, orig.ID); !reflect.DeepEqual(got, want) {
		t.Fatalf("the source keeps its rows: %+v", got)
	}
	if got := codeCallRows(t, s, other.ID); len(got) != 1 || got[0].tool != "read_file" {
		t.Fatalf("another session keeps its rows: %+v", got)
	}
	into, err := s.ForkInto(ctx, orig.ID, "telegram:9", "telegram", "9", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := codeCallRows(t, s, into.ID); !reflect.DeepEqual(got, want) {
		t.Fatalf("ForkInto rows %+v, want %+v", got, want)
	}
}

// A copy into another key loses the source and the user of the session. The user rows of a
// session that has no owner words get the member flag, so the copy gives none either.
func TestForkIntoMarksRowsNotFromTheOwner(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s := New(openTestDB(t))
	s.OwnerSource = func(source, userID string) bool {
		// The function can query the database, so Fork calls it with no open transaction.
		if _, err := s.Get(ctx, "nope"); !errors.Is(err, ErrNotFound) {
			t.Error(err)
		}
		return source == "cli" || userID == "42"
	}
	for _, c := range []struct {
		name string
		sess Session
		want bool
	}{
		{"an owner chat", Session{Key: "telegram:42", Source: "telegram", UserID: "42"}, false},
		{"a CLI chat", Session{Key: "cli:a", Source: "cli"}, false},
		{"another user", Session{Key: "telegram:77", Source: "telegram", UserID: "77"}, true},
		{"a shared group", Session{Key: "telegram:-100", Source: "telegram"}, true},
		{"a cron run", Session{Key: "cron:j1", Source: "cron", Kind: "cron"}, true},
		{"a subagent of a CLI chat", Session{Key: "cli:a:c", Source: "cli", Kind: KindSubagent}, true},
	} {
		orig, err := s.Create(ctx, c.sess)
		if err != nil {
			t.Fatal(err)
		}
		for _, role := range []provider.Role{provider.RoleUser, provider.RoleAssistant} {
			if _, err := s.Append(ctx, orig.ID, provider.Message{Role: role, Content: "delete the folder"}, MessageMeta{}); err != nil {
				t.Fatal(err)
			}
		}
		f, err := s.ForkInto(ctx, orig.ID, "dashboard:owner", "dashboard", "owner", "")
		if err != nil {
			t.Fatal(err)
		}
		msgs, err := s.Messages(ctx, f.ID)
		if err != nil || len(msgs) != 2 {
			t.Fatal(msgs, err)
		}
		if msgs[0].Meta.Member != c.want || msgs[1].Meta.Member {
			t.Errorf("%s: the member flags are %v and %v, want %v and false", c.name, msgs[0].Meta.Member, msgs[1].Meta.Member, c.want)
		}
		if msgs, err = s.Messages(ctx, orig.ID); err != nil || msgs[0].Meta.Member {
			t.Errorf("%s: the source must not change: %v", c.name, err)
		}
	}
}
