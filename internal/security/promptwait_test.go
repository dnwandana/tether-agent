package security

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

const scriptDenied = "BLOCKED: the owner denied an earlier call of this script; do not try it again."

// waitRec records the calls of a PromptWait.
type waitRec struct {
	mu      sync.Mutex
	starts  int
	answers []PromptAnswer
}

func (r *waitRec) wait() PromptWait {
	return PromptWait{
		Start: func() { r.mu.Lock(); r.starts++; r.mu.Unlock() },
		End:   func(a PromptAnswer) { r.mu.Lock(); r.answers = append(r.answers, a); r.mu.Unlock() },
	}
}

func (r *waitRec) get() (int, []PromptAnswer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.starts, slices.Clone(r.answers)
}

// startCheck gives a fixed answer and records the number of starts at the time of its call.
type startCheck struct {
	rec          *waitRec
	answer       Scope
	err          error
	startsAtCall int
}

func (p *startCheck) PromptApproval(context.Context, ApprovalRequest) (Scope, error) {
	p.startsAtCall, _ = p.rec.get()
	return p.answer, p.err
}

func TestPromptWaitAnswers(t *testing.T) {
	for _, c := range []struct {
		name   string
		answer Scope
		err    error
		want   PromptAnswer
	}{
		{"once", ScopeOnce, nil, PromptAllowed},
		{"session", ScopeSession, nil, PromptAllowed},
		{"always", ScopeAlways, nil, PromptAllowed},
		{"deny", ScopeDeny, nil, PromptDenied},
		{"prompt error", "", errors.New("send failed"), PromptDenied},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newGate(t, "manual", "deny")
			rec := &waitRec{}
			p := &startCheck{rec: rec, answer: c.answer, err: c.err}
			_ = g.Check(WithPromptWait(ctx, rec.wait()), logReq("rm -rf build/"), p)
			starts, answers := rec.get()
			if p.startsAtCall != 1 || starts != 1 || !slices.Equal(answers, []PromptAnswer{c.want}) {
				t.Fatalf("start before the prompt %d, starts %d, answers %v, want [%d]", p.startsAtCall, starts, answers, c.want)
			}
		})
	}
}

func TestPromptWaitTimeout(t *testing.T) {
	g := newGate(t, "manual", "deny")
	g.Timeout = 50 * time.Millisecond
	rec := &waitRec{}
	_ = g.Check(WithPromptWait(ctx, rec.wait()), logReq("rm -rf build/"), neverAnswers{})
	if starts, answers := rec.get(); starts != 1 || !slices.Equal(answers, []PromptAnswer{PromptTimedOut}) {
		t.Fatalf("starts %d, answers %v", starts, answers)
	}
}

func TestPromptWaitMCPAndPin(t *testing.T) {
	g := newGate(t, "manual", "deny")
	rec := &waitRec{}
	wctx := WithPromptWait(ctx, rec.wait())
	if _, err := g.CheckMCP(wctx, ApprovalRequest{SessionID: "s", Kind: "chat"}, mcpCall("gh", "create_issue", "write"), mcpAnswer(ScopeDeny)); err == nil {
		t.Fatal("a denied MCP call must fail")
	}
	if ok, err := g.AskPin(wctx, pinReq(), &countingPrompter{answer: ScopeOnce}); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if starts, answers := rec.get(); starts != 2 || !slices.Equal(answers, []PromptAnswer{PromptDenied, PromptAllowed}) {
		t.Fatalf("starts %d, answers %v", starts, answers)
	}
}

func TestPromptWaitNotCalledWithNoPrompt(t *testing.T) {
	g := newGate(t, "manual", "deny")
	rec := &waitRec{}
	if err := g.Check(WithPromptWait(ctx, rec.wait()), logReq("ls -la"), alwaysApprove{}); err != nil {
		t.Fatal(err)
	}
	if starts, answers := rec.get(); starts != 0 || len(answers) != 0 {
		t.Fatalf("a command with no prompt called the hook: starts %d, answers %v", starts, answers)
	}
}

func TestNoPromptRefusesCommand(t *testing.T) {
	g := newGate(t, "manual", "deny")
	nctx := WithNoPrompt(ctx, scriptDenied)
	p := &countingPrompter{answer: ScopeOnce}
	if got := blockedReason(t, g.Check(nctx, logReq("rm -rf build/"), p)); got != scriptDenied || p.n != 0 {
		t.Fatalf("reason %q, %d prompts", got, p.n)
	}
	if err := g.Check(nctx, logReq("ls -la"), p); err != nil || p.n != 0 {
		t.Fatalf("a command with no prompt must still run: %v, %d prompts", err, p.n)
	}
	if rows := newestLog(t, g); !hasRow(rows, "script-denied", DecisionDenied) {
		t.Fatalf("no script-denied row: %+v", rows)
	}
}

func TestNoPromptRefusesMCPWrite(t *testing.T) {
	g := newGate(t, "manual", "deny")
	nctx := WithNoPrompt(ctx, scriptDenied)
	p := mcpAnswer(ScopeOnce)
	req := ApprovalRequest{SessionID: "s", Kind: "chat", Scope: logScope}
	_, err := g.CheckMCP(nctx, req, mcpCall("gh", "create_issue", "write"), p)
	if got := blockedReason(t, err); got != scriptDenied || len(p.reqs) != 0 {
		t.Fatalf("reason %q, %d prompts", got, len(p.reqs))
	}
	if _, err := g.CheckMCP(nctx, req, mcpCall("gh", "search", "read"), p); err != nil {
		t.Fatal("a read call must still run:", err)
	}
	if r := lastRow(t, g); r.Source != "script-denied" || r.Decision != DecisionDenied {
		t.Fatalf("%+v", r)
	}
}

func TestNoPromptRefusesPin(t *testing.T) {
	g := newGate(t, "manual", "deny")
	p := &countingPrompter{answer: ScopeOnce}
	ok, err := g.AskPin(WithNoPrompt(ctx, scriptDenied), pinReq(), p)
	if ok || p.n != 0 || blockedReason(t, err) != scriptDenied {
		t.Fatalf("ok %v, %d prompts, err %v", ok, p.n, err)
	}
	if r := lastRow(t, g); r.Source != "script-denied" || r.Decision != DecisionDenied || r.Tool != "exec_secret_pin" {
		t.Fatalf("%+v", r)
	}
}

// TestPromptWaitReportsTheFinalDecision checks two Allow answers that the gate then refuses: a
// change to read-only mode during the wait, and "send redacted" with no findings. Both report a
// denial, so a script asks no more questions.
func TestPromptWaitReportsTheFinalDecision(t *testing.T) {
	rec := &waitRec{}
	wctx := WithPromptWait(ctx, rec.wait())
	g := newGate(t, "manual", "deny")
	if err := g.Check(wctx, logReq("rm -rf build/"), logModeFlipper{g}); err == nil {
		t.Fatal("a change to read-only mode during the wait must block the command")
	}
	g = newGate(t, "manual", "deny")
	if _, err := g.CheckMCP(wctx, ApprovalRequest{SessionID: "s", Kind: "chat"}, mcpCall("gh", "create_issue", "write"), mcpAnswer(ScopeRedacted)); err == nil {
		t.Fatal("send redacted with no findings must fail")
	}
	if starts, answers := rec.get(); starts != 2 || !slices.Equal(answers, []PromptAnswer{PromptDenied, PromptDenied}) {
		t.Fatalf("starts %d, answers %v", starts, answers)
	}
}
