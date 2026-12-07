package sessions

import (
	"context"
	"strings"
	"testing"
	"time"
)

// codeCallAt returns a CodeCall of the session and the call, with the start at ms.
func codeCallAt(sessionID, callID string, seq int, tool string, ms int64) CodeCall {
	return CodeCall{SessionID: sessionID, ToolCallID: callID, Seq: seq, Tool: tool,
		ArgsHead: tool + " args", ResultBytes: 10 * seq, IsError: seq == 2, DurationMS: int64(5 * seq),
		At: time.UnixMilli(ms).UTC()}
}

func TestCodeCallsRoundTripInSeqOrder(t *testing.T) {
	ctx := context.Background()
	s := New(openTestDB(t))
	// The inserts come in another order than seq. The reader orders by seq.
	for _, c := range []CodeCall{
		codeCallAt("s1", "call_0", 2, "terminal", 2000),
		codeCallAt("s1", "call_0", 1, "web_fetch", 1000),
		codeCallAt("s1", "call_0", 3, "read_file", 3000),
		codeCallAt("s1", "call_1", 1, "web_search", 1500),
		codeCallAt("s2", "call_0", 1, "patch", 1500),
	} {
		if err := s.RecordCodeCall(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.CodeCalls(ctx, "s1", "call_0", 0, 0)
	if err != nil || len(got) != 3 {
		t.Fatal(got, err)
	}
	want := []CodeCall{
		codeCallAt("s1", "call_0", 1, "web_fetch", 1000),
		codeCallAt("s1", "call_0", 2, "terminal", 2000),
		codeCallAt("s1", "call_0", 3, "read_file", 3000),
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("row %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}

// Two execute_code calls with the id call_0 in one session: the window keeps them apart.
func TestCodeCallsWindow(t *testing.T) {
	ctx := context.Background()
	s := New(openTestDB(t))
	for _, c := range []CodeCall{
		codeCallAt("s1", "call_0", 1, "web_fetch", 1000),
		codeCallAt("s1", "call_0", 2, "web_fetch", 2000),
		codeCallAt("s1", "call_0", 1, "terminal", 5000),
	} {
		if err := s.RecordCodeCall(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	first, err := s.CodeCalls(ctx, "s1", "call_0", 1000, 2000)
	if err != nil || len(first) != 2 || first[0].At.UnixMilli() != 1000 || first[1].At.UnixMilli() != 2000 {
		t.Fatal("the window is inclusive at both ends:", first, err)
	}
	second, err := s.CodeCalls(ctx, "s1", "call_0", 4000, 0)
	if err != nil || len(second) != 1 || second[0].Tool != "terminal" {
		t.Fatal("to == 0 means no upper bound:", second, err)
	}
	none, err := s.CodeCalls(ctx, "s1", "call_9", 0, 0)
	if err != nil || len(none) != 0 {
		t.Fatal(none, err)
	}
}

func TestClearCodeCallArgsClearsOldRowsOnly(t *testing.T) {
	ctx := context.Background()
	s := New(openTestDB(t))
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	old := codeCallAt("s1", "call_0", 1, "web_fetch", now.Add(-200*24*time.Hour).UnixMilli())
	fresh := codeCallAt("s1", "call_0", 2, "terminal", now.Add(-24*time.Hour).UnixMilli())
	for _, c := range []CodeCall{old, fresh} {
		if err := s.RecordCodeCall(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	cutoff := now.Add(-180 * 24 * time.Hour)
	n, err := s.ClearCodeCallArgs(ctx, cutoff)
	if err != nil || n != 1 {
		t.Fatal(n, err)
	}
	// A row with an empty args_head does not count again.
	if n, err := s.ClearCodeCallArgs(ctx, cutoff); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	got, err := s.CodeCalls(ctx, "s1", "call_0", 0, 0)
	if err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	if got[0].ArgsHead != "" || got[0].Tool != "web_fetch" || got[0].ResultBytes != 10 {
		t.Fatalf("the old row keeps all fields except the args: %+v", got[0])
	}
	if got[1].ArgsHead != "terminal args" {
		t.Fatalf("a fresh row keeps its args: %+v", got[1])
	}
}

func TestRecordCodeCallKeepsNotNullColumns(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	s := New(d)
	if err := s.RecordCodeCall(ctx, CodeCall{SessionID: "s1", ToolCallID: "call_0", Seq: 1, Tool: "read_file",
		At: time.UnixMilli(1).UTC()}); err != nil {
		t.Fatal(err)
	}
	var args string
	var isErr, dur int
	if err := d.QueryRowContext(ctx, `SELECT args_head, is_error, duration_ms FROM code_calls`).
		Scan(&args, &isErr, &dur); err != nil || args != "" || isErr != 0 || dur != 0 {
		t.Fatal(args, isErr, dur, err)
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO code_calls (session_id, tool_call_id, seq, tool, args_head,
		result_bytes, is_error, duration_ms, at) VALUES ('s1', 'c', 1, 't', NULL, 0, 0, 0, 1)`); err == nil ||
		!strings.Contains(err.Error(), "NOT NULL") {
		t.Fatal("args_head must be NOT NULL:", err)
	}
}
