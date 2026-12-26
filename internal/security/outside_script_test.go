package security

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestAutoScriptOutside(t *testing.T) {
	for _, stored := range []bool{true, false} {
		g, checker, scope := autoOrderGate(t, "smart", stored)
		var judged int
		g.Judge = countJudge{n: &judged}
		p := &countingPrompter{answer: ScopeDeny}
		req := func(code string, outside bool) ApprovalRequest {
			return ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "execute_code", Scope: scope, Command: code, Outside: outside}
		}
		source := func() string {
			t.Helper()
			rows, err := g.ListLog(ctx, scope, false, 1)
			if err != nil || len(rows) != 1 {
				t.Fatal(err, rows)
			}
			return rows[0].Source
		}
		wantSource := "mode-default"
		if stored {
			wantSource = "mode-auto"
		}
		// With no mark, a script with no rule runs by the mode.
		if err := g.CheckScript(ctx, req("print(1)", false), p); err != nil || checker.calls() != 0 || source() != wantSource {
			t.Fatal(stored, err, checker.calls(), source())
		}
		// With the mark, the same script goes to the check model with the rule line of execute_code.
		if err := g.CheckScript(ctx, req("print(1)", true), p); err != nil || p.n != 0 || checker.calls() != 1 || source() != "auto-check" {
			t.Fatal(stored, err, p.n, checker.calls(), source())
		}
		in := checker.input(0)
		if in.Tool != "execute_code" || in.Command != "print(1)" || !slices.Equal(in.Rules, []string{"run a Python script on the host"}) {
			t.Fatalf("%+v", in)
		}
		if rows, _ := g.ListLog(ctx, scope, false, 1); rows[0].Rule != ScriptPatternID {
			t.Fatalf("%+v", rows[0])
		}
		// A literal match of a script rule is a check rule only with the mark.
		const inline = "import os\nos.system(\"python3 -c 'print(1)'\")"
		if err := g.CheckScript(ctx, req(inline, false), p); err != nil || checker.calls() != 1 || source() != wantSource {
			t.Fatal(stored, err, checker.calls(), source())
		}
		if err := g.CheckScript(ctx, req(inline, true), p); err != nil || checker.calls() != 2 || source() != "auto-check" {
			t.Fatal(stored, err, checker.calls(), source())
		}
		if in := checker.input(1); !slices.Equal(in.Rules, []string{"script execution via -e/-c flag"}) {
			t.Fatalf("%q", in.Rules)
		}
		// A block of the check is the result of the script call.
		checker.set(false, "not asked")
		reason := blockedReason(t, g.CheckScript(ctx, req("print(2)", true), p))
		if !strings.HasPrefix(reason, "BLOCKED by auto mode: not asked. ") || p.n != 0 {
			t.Fatal(reason, p.n)
		}
		// A core match keeps the card, also with the mark.
		checker.set(true, "ok")
		env := filepath.Join(os.Getenv("HOME"), ".tether", ".env")
		calls := checker.calls()
		if err := g.CheckScript(ctx, req("import os\nopen('"+env+"').read()", true), p); err == nil || p.n != 1 || checker.calls() != calls {
			t.Fatal(stored, err, p.n, checker.calls())
		}
		if judged != 0 {
			t.Fatal("the smart judge must not run in an auto chat")
		}
	}
}

func TestScriptOutsideChangesNoGuardedCronOrOffRequest(t *testing.T) {
	// A guarded chat asks with the script card.
	g := newGate(t, "manual", "deny")
	g.ChatMode = "guarded"
	p := &countingPrompter{answer: ScopeDeny}
	guarded := ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "execute_code", Scope: "cli", Command: "print(1)", Outside: true}
	if err := g.CheckScript(ctx, guarded, p); err == nil || p.n != 1 || p.last.PatternID != ScriptPatternID {
		t.Fatal(err, p.n, p.last.PatternID)
	}
	// approvals.mode: off runs the script with no check.
	off, checker, scope := autoOrderGate(t, "off", true)
	req := ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "execute_code", Scope: scope, Command: "print(1)", Outside: true}
	if err := off.CheckScript(ctx, req, nil); err != nil || checker.calls() != 0 {
		t.Fatal(err, checker.calls())
	}
	// A cron run follows approvals.cron_mode.
	c, cchecker, _ := autoOrderGate(t, "manual", false)
	cron := ApprovalRequest{SessionID: "c", Kind: "cron", Tool: "execute_code", Scope: "cli", Command: "print(1)", Outside: true}
	if reason := blockedReason(t, c.CheckScript(ctx, cron, nil)); !strings.HasPrefix(reason, "BLOCKED: execute_code runs Python on the host") || cchecker.calls() != 0 {
		t.Fatal(reason, cchecker.calls())
	}
}
