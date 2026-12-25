package tools

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/dbtest"
	"github.com/dnwandana/tether-agent/internal/security"
)

// clockPrompter answers the script prompt at once. It answers each inner prompt after wait,
// with the answers in order. The last answer repeats.
type clockPrompter struct {
	wait    time.Duration
	answers []security.Scope
	onWait  func() time.Duration // called at the end of each inner wait; nil calls nothing

	mu    sync.Mutex
	asked int
	seen  []time.Duration // the values of onWait
}

func (p *clockPrompter) PromptApproval(ctx context.Context, req security.ApprovalRequest) (security.Scope, error) {
	if req.Tool == "execute_code" {
		return security.ScopeOnce, nil
	}
	p.mu.Lock()
	i := p.asked
	p.asked++
	p.mu.Unlock()
	select {
	case <-time.After(p.wait):
	case <-ctx.Done():
		return security.ScopeTimeout, ctx.Err()
	}
	if p.onWait != nil {
		d := p.onWait()
		p.mu.Lock()
		p.seen = append(p.seen, d)
		p.mu.Unlock()
	}
	return p.answers[min(i, len(p.answers)-1)], nil
}

func (p *clockPrompter) state() (int, []time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.asked, append([]time.Duration(nil), p.seen...)
}

// clockEnv returns an Env of a chat turn with the terminal tool visible and a manual gate
// with its own state.db.
func clockEnv(t *testing.T, p security.Prompter) (*Env, *security.Gate) {
	t.Helper()
	g := &security.Gate{Mode: "manual", Timeout: 5 * time.Second, DB: dbtest.Open(t)}
	env := visEnv("terminal")
	env.Kind, env.Gate = "chat", GateApprover{Gate: g, Prompter: p}
	return env, g
}

// termReq returns an RPC request of the terminal tool.
func termReq(cmd string) string {
	return mustJSON(map[string]any{"id": 1, "tool": "terminal", "args": map[string]string{"command": cmd}})
}

func termReg() *Registry { return regWith(&TerminalTool{DefaultTimeout: 10 * time.Second}) }

func TestRPCPausedCountsThePromptWait(t *testing.T) {
	p := &clockPrompter{wait: 300 * time.Millisecond, answers: []security.Scope{security.ScopeOnce}}
	env, _ := clockEnv(t, p)
	s := &RPCServer{Reg: termReg(), Env: env, Visible: vis("terminal"), MaxCalls: 50}
	p.onWait = s.Paused
	sock := listenRPC(t, s)
	if resp := rpc(t, sock, termReq("rm -rf "+filepath.Join(t.TempDir(), "gone"))); !resp.OK {
		t.Fatal(resp)
	}
	if _, seen := p.state(); len(seen) != 1 || seen[0] < 300*time.Millisecond {
		t.Fatalf("Paused during the wait = %v, want 300ms or more", seen)
	}
	after := s.Paused()
	if after < 300*time.Millisecond {
		t.Fatalf("Paused after the wait = %v", after)
	}
	time.Sleep(50 * time.Millisecond)
	if s.Paused() != after {
		t.Fatal("Paused must not grow when no prompt waits")
	}
	if ran, failed := s.Counts(); ran != 1 || failed != 0 {
		t.Fatalf("Counts = %d, %d", ran, failed)
	}
}

func TestRPCDenyStopsTheLaterPrompts(t *testing.T) {
	const refusal = "BLOCKED: the owner denied an earlier call of this script; do not try it again."
	for _, c := range []struct {
		name        string
		wait, limit time.Duration
		answer      security.Scope
		source      string
	}{
		{"deny", 0, 5 * time.Second, security.ScopeDeny, "owner"},
		{"timeout", 5 * time.Second, 100 * time.Millisecond, security.ScopeOnce, "timeout"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := &clockPrompter{wait: c.wait, answers: []security.Scope{c.answer}}
			env, g := clockEnv(t, p)
			g.Timeout = c.limit
			s := &RPCServer{Reg: termReg(), Env: env, Visible: vis("terminal"), MaxCalls: 50}
			conn, r := rpcConn(t, listenRPC(t, s))
			dir := t.TempDir()
			if resp := rpcSend(t, conn, r, termReq("rm -rf "+filepath.Join(dir, "a"))); resp.OK {
				t.Fatal(resp)
			}
			if resp := rpcSend(t, conn, r, termReq("rm -rf "+filepath.Join(dir, "b"))); resp.OK || !strings.Contains(resp.Error, refusal) {
				t.Fatal(resp)
			}
			if resp := rpcSend(t, conn, r, termReq("echo safe-ran")); !resp.OK || !strings.Contains(resp.Result, "safe-ran") {
				t.Fatal("a call with no prompt must still run:", resp)
			}
			if asked, _ := p.state(); asked != 1 {
				t.Fatalf("%d inner prompts, want 1", asked)
			}
			rows, err := g.ListLog(context.Background(), "", true, 15)
			if err != nil {
				t.Fatal(err)
			}
			var first, refused int
			for _, row := range rows {
				switch {
				case row.Source == c.source && row.Decision == security.DecisionDenied:
					first++
				case row.Source == "script-denied" && row.Decision == security.DecisionDenied:
					refused++
				}
			}
			if first != 1 || refused != 1 {
				t.Fatalf("rows %+v", rows)
			}
			if ran, failed := s.Counts(); ran != 3 || failed != 2 {
				t.Fatalf("Counts = %d, %d", ran, failed)
			}
		})
	}
}

func TestScriptClockPausesAtAPrompt(t *testing.T) {
	pythonOrSkip(t)
	p := &clockPrompter{wait: 2 * time.Second, answers: []security.Scope{security.ScopeOnce}}
	env, _ := clockEnv(t, p)
	src := fmt.Sprintf("from tether_tools import terminal\nterminal(%q)\nprint('done')", "rm -rf "+filepath.Join(t.TempDir(), "gone"))
	out := runToolEnv(t, scriptTool(t, termReg()), mustJSON(map[string]any{"code": src, "timeout_s": 1}), env)
	if strings.TrimSpace(out) != "done" {
		t.Fatalf("a prompt of 2 s must not stop a script with timeout_s 1: %q", out)
	}
}

func TestScriptPausedTimeHasALimit(t *testing.T) {
	pythonOrSkip(t)
	p := &clockPrompter{wait: 2 * time.Second, answers: []security.Scope{security.ScopeOnce}}
	env, _ := clockEnv(t, p)
	tool := scriptTool(t, termReg())
	tool.MaxPauseS = 2
	src := fmt.Sprintf("from tether_tools import terminal\nfor i in range(3):\n    terminal(%q)\nprint('end')", "rm -rf "+filepath.Join(t.TempDir(), "gone"))
	start := time.Now()
	out := runToolEnv(t, tool, mustJSON(map[string]any{"code": src, "timeout_s": 1}), env)
	el := time.Since(start)
	if !strings.Contains(out, "[timed out after 1s]") || strings.Contains(out, "end") {
		t.Fatalf("%q", out)
	}
	if el < 2500*time.Millisecond || el > 5500*time.Millisecond {
		t.Fatalf("the script stopped after %v, want about 3s", el)
	}
}

func TestScriptNoteCountsTheCalls(t *testing.T) {
	pythonOrSkip(t)
	reg := regWith(fakeFetch(map[string]string{"a": "A"}))
	failing := "from tether_tools import web_fetch, ToolError\nweb_fetch(['a'])\ntry:\n    web_fetch(['missing'])\nexcept ToolError:\n    pass\nraise SystemExit(3)"
	// A web_fetch call marks the run as outside, so the lines of the host go into the note.
	if res := dispatch(t, scriptTool(t, reg), code(failing), visEnv("web_fetch")); !strings.HasPrefix(res.Note, "[exit code: 3]\n[2 tool calls ran, 1 failed]") {
		t.Fatalf("%q %q", res.Text, res.Note)
	}
	hung := "from tether_tools import web_fetch\nimport time\nweb_fetch(['a'])\ntime.sleep(30)"
	if res := dispatch(t, scriptTool(t, reg), mustJSON(map[string]any{"code": hung, "timeout_s": 1}), visEnv("web_fetch")); !strings.HasPrefix(res.Note, "[timed out after 1s]\n[1 tool calls ran, 0 failed]") {
		t.Fatalf("%q %q", res.Text, res.Note)
	}
	if res := dispatch(t, scriptTool(t, reg), code("from tether_tools import web_fetch\nprint(web_fetch(['a']))"), visEnv("web_fetch")); strings.Contains(res.Text+res.Note, "tool calls ran") {
		t.Fatalf("a script that ends with exit code 0 gets no note: %q %q", res.Text, res.Note)
	}
}

func TestExecuteCodeSchemaNamesThePause(t *testing.T) {
	if d := (ExecuteCodeTool{}).Schema().Description; !strings.Contains(d, "The time at an approval prompt does not count.") || !strings.Contains(d, "Helpers: call(tool, **args) parses a JSON result, attempt(tool, **args) returns a ToolResult and never raises, and parallel([(tool, args), ...]) runs independent calls at the same time.") {
		t.Fatal(d)
	}
}

// clockChecker is the check model of an auto chat in these tests. It waits, then gives the
// answers in order. The last answer repeats. onWait runs at the end of each wait.
type clockChecker struct {
	wait   time.Duration
	allows []bool
	onWait func() time.Duration

	mu   sync.Mutex
	n    int
	seen []time.Duration
}

func (c *clockChecker) Check(ctx context.Context, _ security.AutoInput) (bool, string, bool, string) {
	c.mu.Lock()
	i := c.n
	c.n++
	c.mu.Unlock()
	select {
	case <-time.After(c.wait):
	case <-ctx.Done():
		return false, "", false, "timeout"
	}
	if c.onWait != nil {
		d := c.onWait()
		c.mu.Lock()
		c.seen = append(c.seen, d)
		c.mu.Unlock()
	}
	if c.allows[min(i, len(c.allows)-1)] {
		return true, "a usual step of the work", true, ""
	}
	return false, "the owner did not ask for this delete", true, ""
}

func (c *clockChecker) state() (int, []time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n, append([]time.Duration(nil), c.seen...)
}

// autoClockEnv returns the Env of a chat turn in a scope with a stored auto row, and its gate
// with the checker c.
func autoClockEnv(t *testing.T, p security.Prompter, c security.AutoChecker) (*Env, *security.Gate) {
	t.Helper()
	const scope = "telegram:42:7"
	env, g := clockEnv(t, p)
	g.ChatMode, g.AutoCheck = "guarded", c
	if err := g.SetMode(context.Background(), scope, security.ModeAuto); err != nil {
		t.Fatal(err)
	}
	env.ModeScope = scope
	return env, g
}

func TestRPCPausedCountsTheCheckCall(t *testing.T) {
	c := &clockChecker{wait: 300 * time.Millisecond, allows: []bool{true}}
	p := &clockPrompter{answers: []security.Scope{security.ScopeDeny}}
	env, _ := autoClockEnv(t, p, c)
	s := &RPCServer{Reg: termReg(), Env: env, Visible: vis("terminal"), MaxCalls: 50}
	c.onWait = s.Paused
	sock := listenRPC(t, s)
	// rm -rf is a check case in an auto chat: the check model decides, and no card goes out.
	if resp := rpc(t, sock, termReq("rm -rf "+filepath.Join(t.TempDir(), "gone"))); !resp.OK {
		t.Fatal(resp)
	}
	if calls, seen := c.state(); calls != 1 || len(seen) != 1 || seen[0] < 300*time.Millisecond {
		t.Fatalf("%d check calls, Paused during the call = %v, want 300ms or more", calls, seen)
	}
	after := s.Paused()
	if after < 300*time.Millisecond {
		t.Fatalf("Paused after the call = %v", after)
	}
	time.Sleep(50 * time.Millisecond)
	if s.Paused() != after {
		t.Fatal("Paused must not grow when no check call runs")
	}
	if asked, _ := p.state(); asked != 0 {
		t.Fatalf("%d cards, want 0", asked)
	}
	if ran, failed := s.Counts(); ran != 1 || failed != 0 {
		t.Fatalf("Counts = %d, %d", ran, failed)
	}
}

func TestRPCCheckBlockIsTheErrorText(t *testing.T) {
	// The first call gets a block. The second call gets an allow.
	c := &clockChecker{allows: []bool{false, true}}
	p := &clockPrompter{answers: []security.Scope{security.ScopeDeny}}
	env, g := autoClockEnv(t, p, c)
	s := &RPCServer{Reg: termReg(), Env: env, Visible: vis("terminal"), MaxCalls: 50}
	conn, r := rpcConn(t, listenRPC(t, s))
	dir := t.TempDir()
	const blockText = "BLOCKED by auto mode: the owner did not ask for this delete. The owner did not see this command. " +
		"Go on with the other steps of the task."
	if resp := rpcSend(t, conn, r, termReq("rm -rf "+filepath.Join(dir, "a"))); resp.OK || !strings.Contains(resp.Error, blockText) {
		t.Fatal(resp)
	}
	// A block of the check is not a denial of the owner: the next gated call of the script still
	// gets its own decision.
	if resp := rpcSend(t, conn, r, termReq("rm -rf "+filepath.Join(dir, "b"))); !resp.OK || strings.Contains(resp.Error, scriptDeniedText) {
		t.Fatal("a block of the check must not refuse the later calls:", resp)
	}
	if calls, _ := c.state(); calls != 2 {
		t.Fatalf("%d check calls, want 2", calls)
	}
	if asked, _ := p.state(); asked != 0 {
		t.Fatalf("%d cards, want 0", asked)
	}
	rows, err := g.ListLog(context.Background(), "", true, 15)
	if err != nil {
		t.Fatal(err)
	}
	var blocked, allowed int
	for _, row := range rows {
		switch {
		case row.Source == "auto-block" && row.Decision == security.DecisionBlocked:
			blocked++
		case row.Source == "auto-check" && row.Decision == security.DecisionAllowed:
			allowed++
		case row.Source == "script-denied":
			t.Fatalf("%+v", row)
		}
	}
	if blocked != 1 || allowed != 1 {
		t.Fatalf("rows %+v", rows)
	}
	if ran, failed := s.Counts(); ran != 2 || failed != 1 {
		t.Fatalf("Counts = %d, %d", ran, failed)
	}
}
