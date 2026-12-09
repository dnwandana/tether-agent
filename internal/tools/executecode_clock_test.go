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
