package security

import (
	"slices"
	"testing"
)

func TestAutoCasePatsOutside(t *testing.T) {
	pats := []Pattern{
		{ID: "script_execution_via_e_c_flag", Description: "script execution via -e/-c flag"},
		{ID: "recursive_delete", Description: "recursive delete"},
	}
	if got := autoCasePats(pats, false); len(got) != 1 || got[0].ID != "recursive_delete" {
		t.Fatalf("with no mark: %+v", got)
	}
	if got := autoCasePats(pats, true); len(got) != 2 || got[0].ID != "script_execution_via_e_c_flag" {
		t.Fatalf("with the mark: %+v", got)
	}
	if got := autoCasePats(pats[:1], false); len(got) != 0 {
		t.Fatalf("a script rule with no mark is no check rule: %+v", got)
	}
}

func TestAutoScriptRulesAreCheckRulesOutside(t *testing.T) {
	for _, c := range []struct{ cmd, rule string }{
		{"python3 -c 'print(1)'", "script execution via -e/-c flag"},
		{"sh -c 'ls'", "shell command via -c/-lc flag"},
		{"python3 <<'EOF'\nprint(1)\nEOF", "script execution via heredoc"},
		{"chmod +x f.sh && ./f.sh", "chmod +x followed by immediate execution"},
	} {
		for _, stored := range []bool{true, false} {
			g, checker, scope := autoOrderGate(t, "smart", stored)
			var judged int
			g.Judge = countJudge{n: &judged}
			p := &countingPrompter{answer: ScopeDeny}
			req := ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "terminal", Scope: scope, Command: c.cmd, Workdir: t.TempDir()}
			// With no mark, the command runs by the mode.
			wantSource := "mode-default"
			if stored {
				wantSource = "mode-auto"
			}
			if err := g.Check(ctx, req, p); err != nil || p.n != 0 || checker.calls() != 0 {
				t.Fatal(c.cmd, stored, "with no mark:", err, p.n, checker.calls())
			}
			if rows, _ := g.ListLog(ctx, scope, false, 1); len(rows) != 1 || rows[0].Source != wantSource {
				t.Fatal(c.cmd, stored, rows)
			}
			// With the mark, the same command is a check case.
			req.Outside = true
			if err := g.Check(ctx, req, p); err != nil || p.n != 0 || checker.calls() != 1 || judged != 0 {
				t.Fatal(c.cmd, stored, "with the mark:", err, p.n, checker.calls(), judged)
			}
			if rows, _ := g.ListLog(ctx, scope, false, 1); len(rows) != 1 || rows[0].Source != "auto-check" {
				t.Fatal(c.cmd, stored, rows)
			}
			if in := checker.input(0); !slices.Equal(in.Rules, []string{c.rule}) {
				t.Fatalf("%s: rules %q", c.cmd, in.Rules)
			}
		}
	}
}

func TestAutoGrantNeverCoversScriptRuleOutside(t *testing.T) {
	wd := t.TempDir()
	for _, cmd := range []string{"python3 -c 'print(1)'", "python3 -c 'print(1)' && rm -rf build"} {
		g, checker, scope := autoOrderGate(t, "manual", true)
		// The owner gave a session answer for each rule before the run read outside content.
		for _, pat := range Classify(cmd, ClassifyOpts{Workdir: wd}).Patterns {
			g.approveSession("s", grantKey(pat.ID, ""))
		}
		req := ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "terminal", Scope: scope, Command: cmd, Workdir: wd}
		if err := g.Check(ctx, req, nil); err != nil || checker.calls() != 0 {
			t.Fatal(cmd, "with no mark, the command runs with no check:", err, checker.calls())
		}
		req.Outside = true
		if err := g.Check(ctx, req, nil); err != nil || checker.calls() != 1 {
			t.Fatal(cmd, "with the mark, a grant does not skip the check:", err, checker.calls())
		}
		if rows, _ := g.ListLog(ctx, scope, false, 1); len(rows) != 1 || rows[0].Source != "auto-check" {
			t.Fatal(cmd, rows)
		}
		if in := checker.input(0); !slices.Contains(in.Rules, "script execution via -e/-c flag") {
			t.Fatalf("%s: rules %q", cmd, in.Rules)
		}
	}
}

func TestOutsideMarkChangesNoGuardedMemberCronOrOffRequest(t *testing.T) {
	const cmd = "python3 -c 'print(1)'"
	// A guarded chat asks, with and without the mark.
	g := newGate(t, "manual", "deny")
	g.ChatMode = "guarded"
	p := &countingPrompter{answer: ScopeDeny}
	for i, outside := range []bool{false, true} {
		req := ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "terminal", Scope: "cli", Command: cmd, Outside: outside}
		if err := g.Check(ctx, req, p); err == nil || p.n != i+1 {
			t.Fatal(outside, err, p.n)
		}
	}
	// approvals.mode: off runs the command.
	off, checker, scope := autoOrderGate(t, "off", true)
	req := ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "terminal", Scope: scope, Command: cmd, Outside: true}
	if err := off.Check(ctx, req, nil); err != nil || checker.calls() != 0 {
		t.Fatal(err, checker.calls())
	}
	// A member request of an auto chat gets the card.
	m, mchecker, mscope := autoOrderGate(t, "manual", true)
	member := ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "terminal", Scope: mscope, Member: true, UserID: "42", Command: cmd, Outside: true}
	mp := &countingPrompter{answer: ScopeDeny}
	if err := m.Check(ctx, member, mp); err == nil || mp.n != 1 || mchecker.calls() != 0 {
		t.Fatal(err, mp.n, mchecker.calls())
	}
}

// After outside content, each form of inline code goes to the check model in an auto chat. A
// guarded chat and a run with no outside content do not change.
func TestInlineFormsAreCheckedOutside(t *testing.T) {
	inline := []string{"python3 -u -c 'print(1)'", "python3 -Bc 'print(1)'", "python3.12 -c 'print(1)'", "node --eval '1'", "php -r '1;'",
		"python3 - <<EOF\nprint(1)\nEOF", "bash <<EOF\nid\nEOF", "bash <<< 'id'", "printf 'id' | sh", "cat f | python3", "bash /dev/stdin", "source /dev/stdin"}
	for _, cmd := range inline {
		g, checker, scope := autoOrderGate(t, "manual", true)
		p := &countingPrompter{answer: ScopeDeny}
		req := ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "terminal", Scope: scope, Command: cmd, Workdir: t.TempDir()}
		if err := g.Check(ctx, req, p); err != nil || checker.calls() != 0 || p.n != 0 {
			t.Fatal(cmd, "with no mark:", err, checker.calls(), p.n)
		}
		req.Outside = true
		if _ = g.Check(ctx, req, p); checker.calls() != 1 || p.n != 0 {
			t.Fatal(cmd, "want one check call:", checker.calls(), p.n)
		}
	}
	g, checker, scope := autoOrderGate(t, "manual", true)
	for _, cmd := range []string{"python3 run.py", "bash build.sh", "bash --version", "node -v", "cat <<EOF\nx\nEOF", "ls | grep a", "python3 -m json.tool x"} {
		req := ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "terminal", Scope: scope, Command: cmd, Workdir: t.TempDir(), Outside: true}
		if err := g.Check(ctx, req, nil); err != nil || checker.calls() != 0 {
			t.Fatal(cmd, err, checker.calls())
		}
	}
}
