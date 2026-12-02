package sessions

import (
	"context"
	"errors"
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
// subagent k1 and the review r1 started in turn B, and the fork f1 does not count.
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
		{"f1", "s1", "chat", ts(106)},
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
		{"s1", "", "cron-mode", ts(115)}, // no tool call: no count
		{"s2", "c2", "owner", ts(110)},   // another session: no count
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
	if !reflect.DeepEqual(tr.Approvals, map[string]int{"mode-full": 2, "owner": 1}) {
		t.Fatalf("%+v", tr.Approvals)
	}
	wantCalls := []TraceCall{
		{At: time.UnixMilli(ts(101)).UTC(), Role: "assistant", Model: "m1", Cost: 1.00, Time: 6 * time.Second, HasTime: true},
		{At: time.UnixMilli(ts(110)).UTC(), Role: "tool", Name: "terminal", Time: 9 * time.Second, HasTime: true, IsError: true},
		{At: time.UnixMilli(ts(111)).UTC(), Role: "tool", Name: "patch", Time: 4 * time.Second, HasTime: true},
		{At: time.UnixMilli(ts(112)).UTC(), Role: "tool", Name: "patch", Time: 500 * time.Millisecond, HasTime: true, IsError: true},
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
			!near(tr.Cost, 0.20) || len(tr.Tools) != 0 || len(tr.Approvals) != 0 {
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
		!reflect.DeepEqual(tr.Approvals, map[string]int{"owner": 1}) {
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
