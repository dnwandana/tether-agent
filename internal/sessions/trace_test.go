package sessions

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"testing"
	"time"
)

// traceBase is the start of the trace fixture.
var traceBase = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC).UnixMilli()

// ts returns the Unix ms time sec seconds after traceBase.
func ts(sec float64) int64 { return traceBase + int64(sec*1000) }

// traceRow is one messages row of the fixture. A nil isErr or dur writes NULL.
type traceRow struct {
	sess, role, content, callID, tool, model string
	cost                                     any
	latency                                  int64
	isErr, dur                               any
	observed, compacted                      int
	at                                       int64
}

// traceFixture writes the sessions and the rows of the trace tests.
//
// Session s1 has three turns. Turn A starts at 0 s and has an observed user row at 20 s. Turn
// B starts at 100 s, its first rows have compacted = 1, and a steer sits inside a tool row.
// Turn C is a background delegation result at 200 s. The subagent k0 started in turn A, the
// subagent k1 and the review r1 started in turn B, and the fork f1 does not count. The subagent
// g1 is a child of k1, so its rows do not count.
func traceFixture(t *testing.T) *Store {
	t.Helper()
	ctx := context.Background()
	st := New(openTestDB(t))
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := st.db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(q, err)
		}
	}
	for _, s := range []struct {
		id, parent, kind string
		started          int64
	}{
		{"s1", "", "chat", ts(0)}, {"s2", "", "chat", ts(0)}, {"s3", "", "chat", ts(0)}, {"empty", "", "chat", ts(0)},
		{"k0", "s1", "subagent", ts(50)}, {"k1", "s1", "subagent", ts(105)}, {"r1", "s1", "review", ts(125)},
		{"f1", "s1", "chat", ts(106)}, {"g1", "k1", "subagent", ts(108)},
	} {
		exec(`INSERT INTO sessions (id, parent_id, kind, started_at) VALUES (?, ?, ?, ?)`, s.id, s.parent, s.kind, s.started)
	}
	for _, r := range []traceRow{
		{sess: "s1", role: "user", content: "first task", at: ts(0)},
		{sess: "s1", role: "assistant", model: "m1", cost: 0.10, latency: 5000, at: ts(5)},
		{sess: "s1", role: "tool", callID: "c1", tool: "terminal", isErr: 0, dur: 4000, at: ts(9)},
		{sess: "s1", role: "assistant", model: "m1", cost: 0.05, latency: 3000, at: ts(12)},
		{sess: "s1", role: "user", content: "observed text", observed: 1, at: ts(20)},
		{sess: "s1", role: "user", content: "fix the deploy script", compacted: 1, at: ts(100)},
		{sess: "s1", role: "assistant", model: "m1", cost: 1.00, latency: 6000, compacted: 1, at: ts(101)},
		{sess: "s1", role: "tool", content: "boom\n[exit code: 1]\n\nUser guidance: use make", callID: "c2", tool: "terminal",
			isErr: 1, dur: 9000, compacted: 1, at: ts(110)},
		{sess: "s1", role: "tool", callID: "c3", tool: "patch", isErr: 0, dur: 4000, at: ts(111)},
		{sess: "s1", role: "tool", callID: "c4", tool: "patch", isErr: 1, dur: 500, at: ts(112)},
		{sess: "s1", role: "assistant", model: "m1", cost: 0.50, latency: 2000, at: ts(120)},
		{sess: "s1", role: "user", content: "[Background delegation 1 finished]\nresult", at: ts(200)},
		{sess: "s1", role: "assistant", model: "m1", cost: 0.20, latency: 1000, at: ts(205)},
		{sess: "k0", role: "assistant", cost: 9.00, at: ts(60)},
		{sess: "k1", role: "assistant", cost: 3.00, at: ts(130)},
		{sess: "k1", role: "assistant", cost: 2.00, at: ts(160)},
		{sess: "r1", role: "assistant", cost: 0.40, at: ts(126)},
		{sess: "f1", role: "assistant", cost: 100.0, at: ts(107)},
		{sess: "s3", role: "user", content: "old turn", at: ts(0)},
		{sess: "s3", role: "assistant", model: "m1", at: ts(1)},
		{sess: "s3", role: "tool", callID: "o1", tool: "terminal", at: ts(2)},
		{sess: "s3", role: "tool", callID: "o2", tool: "patch", at: ts(3)},
	} {
		exec(`INSERT INTO messages (session_id, role, content, tool_call_id, tool_name, model, cost_usd,
			latency_ms, is_error, duration_ms, observed, compacted, timestamp)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, r.sess, r.role, r.content, r.callID, r.tool, r.model,
			r.cost, r.latency, r.isErr, r.dur, r.observed, r.compacted, r.at)
	}
	for _, a := range []struct {
		sess, callID, source string
		at                   int64
	}{
		{"s1", "c1", "owner", ts(9)},
		{"s1", "c2", "mode-full", ts(110)},
		{"s1", "c2", "mode-full", ts(110)},
		{"s1", "c3", "owner", ts(111)},
		{"s1", "", "cron-mode", ts(115)},     // no tool call: no count
		{"s2", "c2", "owner", ts(110)},       // another session: no count
		{"k0", "", "auto-check", ts(60)},     // a child row in turn A
		{"k1", "", "auto-check", ts(130)},    // a child row in turn B, with no tool call
		{"k1", "x1", "auto-block", ts(160)},  // a child row in turn B
		{"k0", "", "auto-noanswer", ts(150)}, // the child started in turn A, and the row is in turn B
		{"k1", "", "auto-check", ts(210)},    // a child row in turn C, which has no tool call
		{"g1", "", "child", ts(131)},         // a child of a child: no count
		{"f1", "", "auto-check", ts(107)},    // a fork: no count
	} {
		exec(`INSERT INTO approval_log (at, session_id, decision, source, tool_call_id) VALUES (?, ?, 'allowed', ?, ?)`,
			a.at, a.sess, a.source, a.callID)
	}
	return st
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestTraceTurnB(t *testing.T) {
	ctx := context.Background()
	st := traceFixture(t)
	tr, err := st.Trace(ctx, "s1", 2, false)
	if err != nil {
		t.Fatal(err)
	}
	if tr.SessionID != "s1" || tr.UserText != "fix the deploy script" || !tr.Start.Equal(time.UnixMilli(ts(100))) ||
		!tr.End.Equal(time.UnixMilli(ts(120))) || tr.NoTimes {
		t.Fatalf("%+v", tr)
	}
	if !near(tr.Cost, 6.90) || tr.Model.Count != 2 || !near(tr.Model.Cost, 1.50) || tr.Model.Time != 8*time.Second {
		t.Fatalf("cost %v, model %+v", tr.Cost, tr.Model)
	}
	if tr.Subagents.Count != 1 || !near(tr.Subagents.Cost, 5.00) || tr.Subagents.Time != 55*time.Second {
		t.Fatalf("subagents %+v", tr.Subagents)
	}
	if tr.Reviews.Count != 1 || !near(tr.Reviews.Cost, 0.40) || tr.Reviews.Time != time.Second {
		t.Fatalf("reviews %+v", tr.Reviews)
	}
	wantTools := []TraceTool{
		{Name: "terminal", Count: 1, Errors: 1, Time: 9 * time.Second},
		{Name: "patch", Count: 2, Errors: 1, Time: 4500 * time.Millisecond},
	}
	if !reflect.DeepEqual(tr.Tools, wantTools) {
		t.Fatalf("%+v", tr.Tools)
	}
	if !reflect.DeepEqual(tr.Approvals, map[string]int{"mode-full": 2, "owner": 1, "auto-check": 1, "auto-block": 1, "auto-noanswer": 1}) {
		t.Fatalf("%+v", tr.Approvals)
	}
	wantCalls := []TraceCall{
		{At: time.UnixMilli(ts(101)).UTC(), Role: "assistant", Model: "m1", Cost: 1.00, Time: 6 * time.Second, HasTime: true},
		{At: time.UnixMilli(ts(110)).UTC(), Role: "tool", Name: "terminal", ToolCallID: "c2", Time: 9 * time.Second, HasTime: true, IsError: true},
		{At: time.UnixMilli(ts(111)).UTC(), Role: "tool", Name: "patch", ToolCallID: "c3", Time: 4 * time.Second, HasTime: true},
		{At: time.UnixMilli(ts(112)).UTC(), Role: "tool", Name: "patch", ToolCallID: "c4", Time: 500 * time.Millisecond, HasTime: true, IsError: true},
		{At: time.UnixMilli(ts(120)).UTC(), Role: "assistant", Model: "m1", Cost: 0.50, Time: 2 * time.Second, HasTime: true},
	}
	if !reflect.DeepEqual(tr.Calls, wantCalls) {
		t.Fatalf("%+v", tr.Calls)
	}
}

func TestTraceBoundsAndBack(t *testing.T) {
	ctx := context.Background()
	st := traceFixture(t)
	// The last turn is the background result: it starts its own turn.
	for _, back := range []int{0, 1} {
		tr, err := st.Trace(ctx, "s1", back, false)
		if err != nil || tr.UserText != "[Background delegation 1 finished]\nresult" || tr.Model.Count != 1 ||
			!near(tr.Cost, 0.20) || len(tr.Tools) != 0 ||
			!reflect.DeepEqual(tr.Approvals, map[string]int{"auto-check": 1}) {
			t.Fatalf("back %d: %+v %v", back, tr, err)
		}
	}
	// A running turn is skipped, so the last finished turn is turn B.
	tr, err := st.Trace(ctx, "s1", 1, true)
	if err != nil || tr.UserText != "fix the deploy script" {
		t.Fatalf("%+v %v", tr, err)
	}
	// Turn A ends at the observed user row, and its child k0 counts only here.
	tr, err = st.Trace(ctx, "s1", 3, false)
	if err != nil || tr.UserText != "first task" || !tr.End.Equal(time.UnixMilli(ts(20))) || tr.Model.Count != 2 ||
		tr.Subagents.Count != 1 || !near(tr.Subagents.Cost, 9.00) || tr.Reviews.Count != 0 ||
		!reflect.DeepEqual(tr.Approvals, map[string]int{"owner": 1, "auto-check": 1}) {
		t.Fatalf("%+v %v", tr, err)
	}
	if _, err := st.Trace(ctx, "s1", 4, false); !errors.Is(err, ErrNoTurn) {
		t.Fatal(err)
	}
	if _, err := st.Trace(ctx, "empty", 1, false); !errors.Is(err, ErrNoTurn) {
		t.Fatal(err)
	}
	if _, err := st.Trace(ctx, "nope", 1, false); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestTraceNullRows(t *testing.T) {
	ctx := context.Background()
	st := traceFixture(t)
	tr, err := st.Trace(ctx, "s3", 1, false)
	if err != nil || !tr.NoTimes {
		t.Fatalf("%+v %v", tr, err)
	}
	// The tools with no time sort by count, then by name.
	want := []TraceTool{{Name: "patch", Count: 1}, {Name: "terminal", Count: 1}}
	if !reflect.DeepEqual(tr.Tools, want) {
		t.Fatalf("%+v", tr.Tools)
	}
	for _, c := range tr.Calls {
		if c.HasTime || c.IsError {
			t.Fatalf("a NULL row has no time and no error flag: %+v", c)
		}
	}
}

// TestTraceScriptCalls reads the inner calls of each execute_code call of a turn. Two calls share
// the id call_0 in two rounds, and a third call_0 has no tool row (a crash). Each call shows only
// the rows of its own window, and a row of the next turn does not count.
func TestTraceScriptCalls(t *testing.T) {
	ctx := context.Background()
	st := New(openTestDB(t))
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := st.db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(q, err)
		}
	}
	exec(`INSERT INTO sessions (id, parent_id, kind, started_at) VALUES ('s4', '', 'chat', ?)`, ts(300))
	calls := `[{"ID":"call_0","Name":"execute_code","Args":"{\"code\":\"print(1)\"}"}]`
	user := func(text string, at int64) {
		exec(`INSERT INTO messages (session_id, role, content, timestamp) VALUES ('s4', 'user', ?, ?)`, text, at)
	}
	assistant := func(at int64) {
		exec(`INSERT INTO messages (session_id, role, content, model, tool_calls, timestamp)
			VALUES ('s4', 'assistant', '', 'm1', ?, ?)`, calls, at)
	}
	toolRow := func(dur, at int64) {
		exec(`INSERT INTO messages (session_id, role, content, tool_call_id, tool_name, is_error, duration_ms, timestamp)
			VALUES ('s4', 'tool', 'out', 'call_0', 'execute_code', 0, ?, ?)`, dur, at)
	}
	user("run the scripts", ts(300))
	assistant(ts(301))
	toolRow(3000, ts(304))
	assistant(ts(305))
	toolRow(1000, ts(307))
	assistant(ts(308)) // no tool row: the gateway stopped during the script
	user("next", ts(400))
	for _, c := range []CodeCall{
		{Seq: 1, Tool: "web_fetch", ArgsHead: "https://a.test", DurationMS: 1000, At: time.UnixMilli(ts(302))},
		{Seq: 2, Tool: "terminal", ArgsHead: "curl x", IsError: true, DurationMS: 200, At: time.UnixMilli(ts(303))},
		{Seq: 1, Tool: "read_file", ArgsHead: "notes.txt", DurationMS: 100, At: time.UnixMilli(ts(306))},
		{Seq: 1, Tool: "patch", ArgsHead: "main.go", DurationMS: 100, At: time.UnixMilli(ts(309))},
		{Seq: 1, Tool: "web_search", ArgsHead: "next turn", DurationMS: 100, At: time.UnixMilli(ts(401))},
	} {
		c.SessionID, c.ToolCallID, c.ResultBytes = "s4", "call_0", 10
		if err := st.RecordCodeCall(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	inner := func(c TraceCall) []string {
		var out []string
		for _, r := range c.Inner {
			out = append(out, fmt.Sprintf("%d %s", r.Seq, r.Tool))
		}
		return out
	}
	tr, err := st.Trace(ctx, "s4", 2, false)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Script != (TraceScript{Calls: 4, Failed: 1}) {
		t.Fatalf("script %+v", tr.Script)
	}
	if !reflect.DeepEqual(tr.Tools, []TraceTool{{Name: "execute_code", Count: 2, Time: 4 * time.Second}}) {
		t.Fatalf("tools %+v", tr.Tools)
	}
	if len(tr.Calls) != 6 {
		t.Fatalf("%+v", tr.Calls)
	}
	first, second, crashed := tr.Calls[1], tr.Calls[3], tr.Calls[5]
	if first.ToolCallID != "call_0" || first.Interrupted ||
		!reflect.DeepEqual(inner(first), []string{"1 web_fetch", "2 terminal"}) || !first.Inner[1].IsError {
		t.Fatalf("first %+v", first)
	}
	if second.ToolCallID != "call_0" || second.Interrupted || !reflect.DeepEqual(inner(second), []string{"1 read_file"}) {
		t.Fatalf("second %+v", second)
	}
	if crashed.Role != "tool" || crashed.Name != "execute_code" || crashed.ToolCallID != "call_0" || !crashed.Interrupted ||
		crashed.HasTime || !crashed.At.Equal(time.UnixMilli(ts(308))) || !reflect.DeepEqual(inner(crashed), []string{"1 patch"}) {
		t.Fatalf("crashed %+v", crashed)
	}
	// The next turn has no execute_code call, so its row does not show.
	tr, err = st.Trace(ctx, "s4", 1, false)
	if err != nil || tr.Script != (TraceScript{}) {
		t.Fatalf("%+v %v", tr.Script, err)
	}
}

// TestTraceOpenScriptEndsAtTheNextSameID checks the window of a script with no tool row when a
// later script of the same turn has the same id. Each row counts once.
func TestTraceOpenScriptEndsAtTheNextSameID(t *testing.T) {
	ctx := context.Background()
	st := New(openTestDB(t))
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := st.db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(q, err)
		}
	}
	exec(`INSERT INTO sessions (id, parent_id, kind, started_at) VALUES ('s5', '', 'chat', ?)`, ts(500))
	calls := `[{"ID":"call_0","Name":"execute_code","Args":"{\"code\":\"print(1)\"}"}]`
	exec(`INSERT INTO messages (session_id, role, content, timestamp) VALUES ('s5', 'user', 'go', ?)`, ts(500))
	for _, at := range []int64{ts(501), ts(505)} {
		exec(`INSERT INTO messages (session_id, role, content, model, tool_calls, timestamp)
			VALUES ('s5', 'assistant', '', 'm1', ?, ?)`, calls, at)
	}
	exec(`INSERT INTO messages (session_id, role, content, tool_call_id, tool_name, is_error, duration_ms, timestamp)
		VALUES ('s5', 'tool', 'out', 'call_0', 'execute_code', 0, 1000, ?)`, ts(507))
	for _, c := range []CodeCall{
		{Seq: 1, Tool: "web_fetch", At: time.UnixMilli(ts(502))},
		{Seq: 1, Tool: "read_file", At: time.UnixMilli(ts(506))},
	} {
		c.SessionID, c.ToolCallID = "s5", "call_0"
		if err := st.RecordCodeCall(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	tr, err := st.Trace(ctx, "s5", 1, false)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Script.Calls != 2 {
		t.Fatalf("script %+v", tr.Script)
	}
	var open, done *TraceCall
	for i := range tr.Calls {
		c := &tr.Calls[i]
		switch {
		case c.Interrupted:
			open = c
		case c.Role == "tool":
			done = c
		}
	}
	if open == nil || len(open.Inner) != 1 || open.Inner[0].Tool != "web_fetch" {
		t.Fatalf("open %+v", open)
	}
	if done == nil || len(done.Inner) != 1 || done.Inner[0].Tool != "read_file" {
		t.Fatalf("done %+v", done)
	}
}
