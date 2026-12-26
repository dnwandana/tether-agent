package security

import (
	"strings"
	"testing"
)

func TestCronNeverTakesAStoredMode(t *testing.T) {
	g, checker, scope := autoOrderGate(t, "manual", true)
	cron := func(tool, cmd string) ApprovalRequest {
		return ApprovalRequest{SessionID: "c", Kind: "cron", Tool: tool, Scope: scope, Command: cmd}
	}
	if mode, source := g.liveMode(ctx, cron("terminal", "ls")); mode != "manual" || source != "mode-off" {
		t.Fatal(mode, source)
	}
	child := cron("terminal", "ls")
	child.Kind, child.RootKind = "subagent", "cron"
	if mode, source := g.liveMode(ctx, child); mode != "manual" || source != "mode-off" {
		t.Fatal("a child of a cron run:", mode, source)
	}
	lastSource := func() string {
		t.Helper()
		rows, err := g.ListLog(ctx, scope, false, 1)
		if err != nil || len(rows) != 1 {
			t.Fatal(err, rows)
		}
		return rows[0].Decision + "/" + rows[0].Source
	}
	const blocked = "BLOCKED: Command flagged as dangerous (recursive delete) but cron jobs run without a user present"
	// approvals.cron_mode: deny blocks a general rule, a script rule, and a script.
	for _, cmd := range []string{"rm -rf build", "python3 -c 'print(1)'"} {
		if reason := blockedReason(t, g.Check(ctx, cron("terminal", cmd), nil)); !strings.HasPrefix(reason, "BLOCKED: Command flagged as dangerous (") {
			t.Fatal(cmd, reason)
		}
		if got := lastSource(); got != "blocked/cron-mode" {
			t.Fatal(cmd, got)
		}
	}
	if reason := blockedReason(t, g.CheckScript(ctx, cron("execute_code", "import os\nos.system('rm -rf build')"), nil)); !strings.HasPrefix(reason, blocked) {
		t.Fatal(reason)
	}
	if reason := blockedReason(t, g.CheckScript(ctx, cron("execute_code", "print(1)"), nil)); !strings.HasPrefix(reason, "BLOCKED: execute_code runs Python on the host") {
		t.Fatal(reason)
	}
	mp := mcpAnswer(ScopeOnce)
	_, err := g.CheckMCP(ctx, cron("", ""), mcpCall("gh", "create_issue", "write"), mp)
	if reason := blockedReason(t, err); !strings.HasPrefix(reason, "BLOCKED: write call gh.create_issue in a cron run.") || len(mp.reqs) != 0 {
		t.Fatal(reason, len(mp.reqs))
	}
	if got := lastSource(); got != "blocked/cron-mode" {
		t.Fatal(got)
	}
	// approvals.cron_mode: approve runs each of them, with the source cron-mode.
	g.CronMode = "approve"
	if err := g.Check(ctx, cron("terminal", "rm -rf build"), nil); err != nil || lastSource() != "allowed/cron-mode" {
		t.Fatal(err, lastSource())
	}
	if err := g.CheckScript(ctx, cron("execute_code", "print(1)"), nil); err != nil || lastSource() != "allowed/cron-mode" {
		t.Fatal(err, lastSource())
	}
	if _, err := g.CheckMCP(ctx, cron("", ""), mcpCall("gh", "create_issue", "write"), mp); err != nil || lastSource() != "allowed/cron-mode" {
		t.Fatal(err, lastSource())
	}
	if hasRow(logRows(t, g), "mode-auto", DecisionAllowed) || checker.calls() != 0 {
		t.Fatal("a cron request took the stored mode")
	}
	// approvals.mode: off still runs a cron request.
	off, _, offScope := autoOrderGate(t, "off", true)
	req := ApprovalRequest{SessionID: "c", Kind: "cron", Tool: "terminal", Scope: offScope, Command: "rm -rf build"}
	if err := off.Check(ctx, req, nil); err != nil {
		t.Fatal(err)
	}
	if rows, _ := off.ListLog(ctx, offScope, false, 1); len(rows) != 1 || rows[0].Source != "mode-off" {
		t.Fatal(rows)
	}
}
