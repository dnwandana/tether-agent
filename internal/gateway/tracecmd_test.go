package gateway

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/sessions"
)

// traceSec returns a Unix ms time sec seconds after a fixed start.
func traceSec(sec int) int64 {
	return time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC).UnixMilli() + int64(sec)*1000
}

// seedTrace writes two turns into the active session of the key of c and returns the session.
// Turn 1 at 0 s has one model call. Turn 2 at 100 s has two model calls, three tool calls, a
// subagent, a review, three approvals, and three approvals of the subagent.
func seedTrace(t *testing.T, c *CommandCtx, firstText, lastText string) *sessions.Session {
	t.Helper()
	ctx := context.Background()
	sess, err := c.Deps.Store.ActiveOrCreate(ctx, c.Key, sessions.Session{Title: "deploy"})
	if err != nil {
		t.Fatal(err)
	}
	d := c.Deps.Agent.DB
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := d.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(q, err)
		}
	}
	msg := func(sess, role, content, callID, tool string, cost any, latency int64, isErr, dur any, at int64) {
		exec(`INSERT INTO messages (session_id, role, content, tool_call_id, tool_name, model, cost_usd,
			latency_ms, is_error, duration_ms, timestamp) VALUES (?, ?, ?, ?, ?, 'm1', ?, ?, ?, ?, ?)`,
			sess, role, content, callID, tool, cost, latency, isErr, dur, at)
	}
	msg(sess.ID, "user", firstText, "", "", nil, 0, nil, nil, traceSec(0))
	msg(sess.ID, "assistant", "ok", "", "", 0.10, 5000, nil, nil, traceSec(5))
	msg(sess.ID, "user", lastText, "", "", nil, 0, nil, nil, traceSec(100))
	msg(sess.ID, "assistant", "", "", "", 1.00, 6000, nil, nil, traceSec(101))
	msg(sess.ID, "tool", "boom", "c2", "terminal", nil, 0, 1, 9000, traceSec(110))
	msg(sess.ID, "tool", "ok", "c3", "patch", nil, 0, 0, 4000, traceSec(111))
	msg(sess.ID, "tool", "no match", "c4", "patch", nil, 0, 1, 1000, traceSec(112))
	msg(sess.ID, "assistant", "done", "", "", 0.50, 2000, nil, nil, traceSec(120))
	exec(`INSERT INTO sessions (id, parent_id, kind, started_at) VALUES ('k1', ?, 'subagent', ?), ('r1', ?, 'review', ?)`,
		sess.ID, traceSec(105), sess.ID, traceSec(125))
	msg("k1", "assistant", "", "", "", 3.00, 0, nil, nil, traceSec(130))
	msg("k1", "assistant", "", "", "", 2.00, 0, nil, nil, traceSec(160))
	msg("r1", "assistant", "", "", "", 0.40, 0, nil, nil, traceSec(126))
	for _, a := range []struct{ callID, source string }{{"c2", "mode-full"}, {"c2", "mode-full"}, {"c3", "owner"}} {
		exec(`INSERT INTO approval_log (at, session_id, decision, source, tool_call_id) VALUES (?, ?, 'allowed', ?, ?)`,
			traceSec(110), sess.ID, a.source, a.callID)
	}
	for _, a := range []struct {
		source string
		sec    int
	}{{"auto-check", 130}, {"auto-check", 131}, {"auto-block", 140}} {
		exec(`INSERT INTO approval_log (at, session_id, decision, source, tool_call_id) VALUES (?, 'k1', 'allowed', ?, '')`,
			traceSec(a.sec), a.source)
	}
	return sess
}

const traceLastWant = "🔍 **Last turn · 20s · $6.90**\n" +
	"\"fix the deploy script\"\n" +
	"```\n" +
	"model       2 calls     8s   $1.50\n" +
	"subagents   1 run      55s   $5.00\n" +
	"reviews     1 run       1s   $0.40\n" +
	"tools (slowest)\n" +
	"terminal        ×1   1 ✗        9s\n" +
	"patch           ×2   1 ✗        5s\n" +
	"approvals: 2 by auto check, 2 by mode full, 1 by auto block, 1 by owner\n" +
	"```"

func TestTraceReply(t *testing.T) {
	c, sent := interactiveCtx(t)
	seedTrace(t, c, "first task", "fix the deploy script")
	run(t, c, "/trace")
	if r := lastSent(t, sent); r.Text != traceLastWant || r.Buttons != nil {
		t.Fatalf("got:\n%s", r.Text)
	}
	run(t, c, "/trace 2")
	want := "🔍 **Turn 2 from the end · 5s · $0.10**\n\"first task\"\n```\nmodel       1 call      5s   $0.10\n```"
	if r := lastSent(t, sent); r.Text != want {
		t.Fatalf("got:\n%s", r.Text)
	}
	run(t, c, "/trace 3")
	if r := lastSent(t, sent); r.Text != "This session has fewer than 3 finished turns." {
		t.Fatalf("%q", r.Text)
	}
	run(t, c, "/trace x_y")
	if r := lastSent(t, sent); r.Text != "⚠️ **Unknown argument: x\\_y**\nSend /trace for the last turn, or /trace <n> for an earlier turn." {
		t.Fatalf("%q", r.Text)
	}
}

// TestTraceCLI gives the CLI the same text.
func TestTraceCLI(t *testing.T) {
	c, out := cmdCtxDB(t, "cli:t")
	seedTrace(t, c, "first task", "fix the deploy script")
	run(t, c, "/trace")
	if out.String() != traceLastWant+"\n" {
		t.Fatalf("got:\n%s", out.String())
	}
}

// TestTraceTitle cuts the user text at 40 characters, escapes it outside the code block, and
// drops the time prefix.
func TestTraceTitle(t *testing.T) {
	c, sent := interactiveCtx(t)
	seedTrace(t, c, "[now: 2026-12-02 10:00 +00] hello", "fix *the* deploy_script and then run the tests again")
	run(t, c, "/trace")
	lines := strings.Split(lastSent(t, sent).Text, "\n")
	if lines[1] != `"fix \*the\* deploy\_script and then run th…"` {
		t.Fatalf("%q", lines[1])
	}
	run(t, c, "/trace 2")
	if lines := strings.Split(lastSent(t, sent).Text, "\n"); lines[1] != `"hello"` {
		t.Fatalf("%q", lines[1])
	}
}

// TestTraceSkipsRunningTurn shows the turn before a turn that still runs.
func TestTraceSkipsRunningTurn(t *testing.T) {
	ctx := context.Background()
	c, sent := interactiveCtx(t)
	sess := seedTrace(t, c, "first task", "fix the deploy script")
	if err := c.Deps.Store.UpsertMarker(ctx, c.Key, sess.ID, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	run(t, c, "/trace")
	if r := lastSent(t, sent); !strings.HasPrefix(r.Text, "🔍 **Last turn · 5s · $0.10**\n\"first task\"\n") {
		t.Fatalf("got:\n%s", r.Text)
	}
}

func TestTraceNoTurn(t *testing.T) {
	c, sent := interactiveCtx(t)
	run(t, c, "/trace")
	if r := lastSent(t, sent); r.Text != "No finished turn in this session yet." {
		t.Fatalf("%q", r.Text)
	}
}

// TestTraceOwnerOnly refuses a member, and the member help does not list the command.
func TestTraceOwnerOnly(t *testing.T) {
	cmd, ok := Commands()["trace"]
	if !ok || cmd.MemberOK || !cmd.WhileBusy {
		t.Fatalf("%+v", cmd)
	}
	g := &Gateway{Deps: testDeps(t, &fakeProv{})}
	r := &recRenderer{}
	if err := g.Handle(context.Background(), member("telegram:group:-100:7", "/trace"), func() Renderer { return r }); err != nil {
		t.Fatal(err)
	}
	if len(r.acks) != 1 || r.acks[0] != "⛔ Only the owner can use /trace." {
		t.Fatalf("%q", r.acks)
	}
	if strings.Contains(helpMember, "/trace") {
		t.Fatal("the member help must not list /trace")
	}
	for _, h := range []string{helpTelegram, helpCLI, helpDashboard} {
		if !strings.Contains(h, "/usage · see tokens and cost\n/trace · see the time and cost of a turn\n") {
			t.Fatal(h)
		}
	}
}

// TestTraceScriptLine shows the count of the inner calls of the scripts after the tools block.
func TestTraceScriptLine(t *testing.T) {
	start := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	tr := sessions.Trace{UserText: "run the scripts", Start: start, End: start.Add(5 * time.Second),
		Tools:     []sessions.TraceTool{{Name: "execute_code", Count: 1, Time: 4 * time.Second}},
		Approvals: map[string]int{"owner": 1}}
	if strings.Contains(traceReply(tr, 1), "script:") {
		t.Fatal("no inner call → no script line")
	}
	tr.Script = sessions.TraceScript{Calls: 42, Failed: 1}
	if out := traceReply(tr, 1); !strings.Contains(out, "\n  script: 42 calls, 1 failed\napprovals: 1 by owner\n```") {
		t.Fatalf("got:\n%s", out)
	}
	tr.Script = sessions.TraceScript{Calls: 1}
	if out := traceReply(tr, 1); !strings.Contains(out, "\n  script: 1 call, 0 failed\n") {
		t.Fatalf("got:\n%s", out)
	}
	tr.Script = sessions.TraceScript{Calls: 200, Failed: 200}
	for line := range strings.SplitSeq(traceReply(tr, 1), "\n") {
		if strings.Contains(line, "script:") && len(line) > 34 {
			t.Fatalf("the line is wider than the block: %q", line)
		}
	}
}

// TestTraceScriptLineWithNoToolRow checks a turn whose only script has no tool row: the
// indented script line still comes under the tools header.
func TestTraceScriptLineWithNoToolRow(t *testing.T) {
	start := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	tr := sessions.Trace{UserText: "run", Start: start, End: start.Add(time.Second),
		Script: sessions.TraceScript{Calls: 2}}
	if out := traceReply(tr, 1); !strings.Contains(out, "\ntools (slowest)\n  script: 2 calls, 0 failed\n") {
		t.Fatalf("got:\n%s", out)
	}
}
