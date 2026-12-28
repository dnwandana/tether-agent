package security

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const blockEnd = "Do not retry it with a different spelling or another tool. Tell the owner what you tried to run."

func TestCouldNotReadPatternID(t *testing.T) {
	if CouldNotReadPatternID != "could_not_read" {
		t.Fatal(CouldNotReadPatternID)
	}
}

func TestHumanOnlyAsksEveryTime(t *testing.T) {
	calls := 0
	for _, mode := range []string{"manual", "smart", "off"} {
		g := newGate(t, mode, "approve")
		g.Judge = fixedJudge{risky: false, n: &calls}
		if err := g.SetMode(ctx, "cli", ModeAuto); err != nil {
			t.Fatal(err)
		}
		g.approveSession("s", "human_only_password_change")
		p := &countingPrompter{answer: ScopeSession}
		for want := 1; want <= 2; want++ {
			if err := g.Check(ctx, ApprovalRequest{SessionID: "s", Scope: "cli", Command: "passwd bob"}, p); err != nil || p.n != want {
				t.Fatal(mode, err, p.n)
			}
			r := p.last
			if !r.HumanOnly || !r.NoSession || !r.NoAlways || r.PatternID != "human_only_password_change" ||
				r.Description != "password change" {
				t.Fatalf("%s: %+v", mode, r)
			}
		}
	}
	if calls != 0 {
		t.Fatal("the smart judge saw a human-only command")
	}
}

func TestHumanOnlyBlocksWithNoOwner(t *testing.T) {
	g := newGate(t, "off", "approve")
	want := "BLOCKED (human-only): password change. This action needs the owner to tap Approve each time, " +
		"and no owner can answer here. " + blockEnd
	p := &countingPrompter{answer: ScopeOnce}
	for name, req := range map[string]ApprovalRequest{
		"cron":       {SessionID: "c", Kind: "cron", Command: "passwd bob"},
		"cron child": {SessionID: "c2", Kind: "subagent", RootKind: "cron", Command: "passwd bob"},
		"member":     {SessionID: "m", Command: "passwd bob", Member: true},
	} {
		if reason := blockedReason(t, g.Check(ctx, req, p)); reason != want || p.n != 0 {
			t.Fatal(name, reason, p.n)
		}
	}
	if reason := blockedReason(t, g.Check(ctx, ApprovalRequest{SessionID: "s", Command: "passwd bob"}, nil)); reason != want {
		t.Fatal(reason)
	}
}

func TestRaisedRuleIsHumanOnly(t *testing.T) {
	t.Cleanup(ResetPolicy)
	UpdatePolicy(func(p *Policy) { p.HumanOnly = []string{"git_force_push"} })
	g := newGate(t, "off", "approve")
	p := &countingPrompter{answer: ScopeOnce}
	cmd := "git push --force origin main"
	if err := g.Check(ctx, ApprovalRequest{SessionID: "s", Command: cmd}, p); err != nil || p.n != 1 ||
		!p.last.HumanOnly || p.last.PatternID != "git_force_push" {
		t.Fatalf("%v %d %+v", err, p.n, p.last)
	}
	if reason := blockedReason(t, g.Check(ctx, ApprovalRequest{SessionID: "c", Kind: "cron", Command: cmd}, p)); !strings.HasPrefix(reason, "BLOCKED (human-only): ") {
		t.Fatal(reason)
	}
	ResetPolicy()
	if err := g.Check(ctx, ApprovalRequest{SessionID: "s", Command: cmd}, p); err != nil || p.n != 1 {
		t.Fatal("mode off runs the rule again after the raise is gone", err, p.n)
	}
}

func TestCheckScriptHumanOnly(t *testing.T) {
	g := newGate(t, "off", "approve")
	p := &countingPrompter{answer: ScopeSession}
	code := `import subprocess; subprocess.run(["passwd", "bob"])`
	for want := 1; want <= 2; want++ {
		if err := g.CheckScript(ctx, scriptReq("s", code), p); err != nil || p.n != want {
			t.Fatal(err, p.n)
		}
		if r := p.last; !r.HumanOnly || !r.NoSession || !r.NoAlways || r.PatternID != "human_only_password_change" {
			t.Fatalf("%+v", r)
		}
	}
	cron := ApprovalRequest{SessionID: "c", Kind: "cron", Command: code}
	if reason := blockedReason(t, g.CheckScript(ctx, cron, nil)); !strings.HasPrefix(reason, "BLOCKED (human-only): ") ||
		!strings.HasSuffix(reason, blockEnd) {
		t.Fatal(reason)
	}
}

func TestCouldNotRead(t *testing.T) {
	const cmd = `ls; echo "x`
	parsed := ReadCommand(cmd)
	if parsed.Read {
		t.Fatal("the test command must be unreadable")
	}
	g := newGate(t, "manual", "approve")
	p := &countingPrompter{answer: ScopeSession}
	for want := 1; want <= 2; want++ {
		if err := g.Check(ctx, ApprovalRequest{SessionID: "s", Command: cmd}, p); err != nil || p.n != want {
			t.Fatal("no grant covers an unread command", err, p.n)
		}
		r := p.last
		if !r.Unread || !r.NoSession || !r.NoAlways || r.PatternID != CouldNotReadPatternID ||
			r.Description != "could not read the command: "+parsed.Why {
			t.Fatalf("%+v", r)
		}
	}
	// cron_mode: approve does not run it.
	reason := blockedReason(t, g.Check(ctx, ApprovalRequest{SessionID: "c", Kind: "cron", Command: cmd}, p))
	if !strings.Contains(reason, "Use write_file for large content.") || !strings.HasSuffix(reason, blockEnd) {
		t.Fatal(reason)
	}
	// mode: off runs it.
	if err := newGate(t, "off", "deny").Check(ctx, ApprovalRequest{SessionID: "s", Command: cmd}, nil); err != nil {
		t.Fatal(err)
	}
	// A stored full row asks, as the default full does: the command can hide a protected path.
	if err := g.SetMode(ctx, "telegram:1:0", ModeAuto); err != nil {
		t.Fatal(err)
	}
	before := p.n
	if err := g.Check(ctx, ApprovalRequest{SessionID: "s", Scope: "telegram:1:0", Command: cmd}, p); err != nil || p.n != before+1 || !p.last.Unread {
		t.Fatal("a stored full row must ask for an unread command", err, p.n)
	}
	// The default full of a single-owner chat still asks.
	g.ChatMode = ModeAuto
	before = p.n
	if err := g.Check(ctx, ApprovalRequest{SessionID: "s", Scope: "cli", Command: cmd}, p); err != nil || p.n != before+1 || !p.last.Unread {
		t.Fatal("the default full must ask for an unread command", err, p.n)
	}
	// A matched rule stays, with a note. No grant and no judge allow it.
	calls := 0
	sm := newGate(t, "smart", "deny")
	sm.Judge = fixedJudge{risky: false, n: &calls}
	sm.approveSession("s", "recursive_delete")
	q := &countingPrompter{answer: ScopeDeny}
	reason = blockedReason(t, sm.Check(ctx, ApprovalRequest{SessionID: "s", Command: `rm -rf build; echo "x`}, q))
	if q.n != 1 || calls != 0 || q.last.PatternID != "recursive_delete" || !q.last.Unread ||
		!strings.HasPrefix(q.last.Description, "recursive delete (the gate could not read the full command: ") {
		t.Fatalf("%d %d %+v", q.n, calls, q.last)
	}
	if !strings.Contains(reason, "Use write_file for large content.") || !strings.HasSuffix(reason, blockEnd) {
		t.Fatal(reason)
	}
}

func TestLiveModeAuto(t *testing.T) {
	g := newGate(t, "manual", "deny")
	checker := &fakeChecker{allow: true, reason: "ok"}
	g.AutoCheck = checker
	// A no-row topic follows approvals.mode only when ChatMode is guarded or the scope is a group.
	g.ChatMode = "guarded"
	const scope = "telegram:42:7"
	if err := g.SetMode(ctx, scope, ModeAuto); err != nil {
		t.Fatal(err)
	}
	p := &countingPrompter{answer: ScopeDeny}
	if err := g.Check(ctx, ApprovalRequest{SessionID: "s", Scope: scope, Command: "rm -rf build"}, p); err != nil || p.n != 0 || checker.calls() != 1 {
		t.Fatal(err, p.n, checker.calls())
	}
	// The hardline rules still block.
	if reason := blockedReason(t, g.Check(ctx, ApprovalRequest{SessionID: "s", Scope: scope, Command: "rm -rf /"}, p)); !strings.HasPrefix(reason, "BLOCKED (hardline): ") {
		t.Fatal(reason)
	}
	// Another topic, no scope, and a read-only topic follow approvals.mode.
	if err := g.SetMode(ctx, "telegram:42:8", ModeReadOnly); err != nil {
		t.Fatal(err)
	}
	for i, s := range []string{"telegram:42:0", "", "telegram:42:8"} {
		if err := g.Check(ctx, ApprovalRequest{SessionID: "s", Scope: s, Command: "rm -rf build"}, p); err == nil || p.n != i+1 {
			t.Fatal(s, err, p.n)
		}
	}
}

// modeFlipPrompter sets the mode of scope to read-only while the prompt waits, then answers.
type modeFlipPrompter struct {
	g      *Gate
	scope  string
	answer Scope
}

func (p modeFlipPrompter) PromptApproval(ctx context.Context, _ ApprovalRequest) (Scope, error) {
	if err := p.g.SetMode(ctx, p.scope, ModeReadOnly); err != nil {
		return ScopeDeny, err
	}
	return p.answer, nil
}

// A /mode read-only change while the prompt waits: the tap must not run the command, and it
// saves no grant.
func TestReadOnlyDuringWaitBlocks(t *testing.T) {
	const scope = "telegram:42:7"
	const want = "BLOCKED: The mode of this topic changed to read-only while the approval waited."
	for _, answer := range []Scope{ScopeOnce, ScopeSession, ScopeAlways} {
		g := newGate(t, "manual", "deny")
		bin, wd := fakeBin(t, "rm"), t.TempDir()
		req := ApprovalRequest{SessionID: "s", Scope: scope, Command: "rm -rf build/", Workdir: wd, Path: bin}
		if reason := blockedReason(t, g.Check(ctx, req, modeFlipPrompter{g: g, scope: scope, answer: answer})); !strings.HasPrefix(reason, want) {
			t.Fatal(answer, reason)
		}
		if g.sessionApproved("s", "recursive_delete") || len(readGrants(t, g)) != 0 {
			t.Fatal(answer, "the tap saved a grant")
		}
		if err := g.SetMode(ctx, scope, ModeGuarded); err != nil {
			t.Fatal(err)
		}
		script := ApprovalRequest{SessionID: "s", Kind: "chat", Scope: scope, Command: "print(1)"}
		if reason := blockedReason(t, g.CheckScript(ctx, script, modeFlipPrompter{g: g, scope: scope, answer: answer})); !strings.HasPrefix(reason, want) {
			t.Fatal(answer, reason)
		}
	}
}

// TestACPReadOnlyDuringWaitDenies checks that a permission request of a coding agent also
// reads the live mode after the tap.
func TestACPReadOnlyDuringWaitDenies(t *testing.T) {
	const scope = "telegram:42:7"
	for _, answer := range []Scope{ScopeOnce, ScopeSession, ScopeAlways} {
		g := newGate(t, "manual", "deny")
		req := ApprovalRequest{SessionID: "s", Scope: scope, Kind: "acp", PatternID: "acp_write", Command: "write a.txt"}
		got, err := g.AskACP(ctx, req, modeFlipPrompter{g: g, scope: scope, answer: answer})
		if err != nil || got != ScopeDeny {
			t.Fatal(answer, got, err)
		}
		if g.sessionApproved("s", "acp_write") {
			t.Fatal(answer, "the tap saved a session answer")
		}
	}
}

func TestBlockTextsEndWithSentence(t *testing.T) {
	g := newGate(t, "manual", "deny")
	for name, err := range map[string]error{
		"hardline":    g.Check(ctx, ApprovalRequest{SessionID: "s", Command: "rm -rf /"}, nil),
		"owner deny":  g.Check(ctx, ApprovalRequest{SessionID: "s", Command: "rm -rf build"}, &countingPrompter{answer: ScopeDeny}),
		"cron":        g.Check(ctx, ApprovalRequest{SessionID: "c", Kind: "cron", Command: "rm -rf build"}, nil),
		"cron script": g.CheckScript(ctx, ApprovalRequest{SessionID: "c", Kind: "cron", Command: "print(1)"}, nil),
	} {
		if reason := blockedReason(t, err); !strings.HasSuffix(reason, " "+blockEnd) {
			t.Fatal(name, reason)
		}
	}
}

func TestLiveModeDefaultSource(t *testing.T) {
	const group = "telegram:-100555:0"
	g := newGate(t, "smart", "deny")
	g.ChatMode = "full"
	var calls int
	g.Judge = fixedJudge{risky: false, n: &calls}
	p := &countingPrompter{answer: ScopeDeny}
	source := func(scope string) string {
		t.Helper()
		rows, err := g.ListLog(ctx, scope, false, 15)
		if err != nil || len(rows) == 0 {
			t.Fatal(scope, err, len(rows))
		}
		return rows[0].Source
	}
	req := func(scope, cmd string) ApprovalRequest {
		return ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "terminal", Scope: scope, Command: cmd}
	}
	// No row in cli: the default full runs the command and writes mode-default.
	if err := g.Check(ctx, req("cli", "python3 -c 'print(1)'"), p); err != nil || p.n != 0 || calls != 0 || source("cli") != "mode-default" {
		t.Fatal(err, p.n, calls)
	}
	// A stored auto row keeps mode-auto.
	if err := g.SetMode(ctx, "dashboard", ModeAuto); err != nil {
		t.Fatal(err)
	}
	if err := g.Check(ctx, req("dashboard", "python3 -c 'print(1)'"), p); err != nil || p.n != 0 || source("dashboard") != "mode-auto" {
		t.Fatal(err, p.n)
	}
	// A group with no row stays guarded, so approvals.mode smart runs the judge.
	if err := g.Check(ctx, req(group, "rm -rf build"), p); err != nil || p.n != 0 || calls != 1 || source(group) != "smart" {
		t.Fatal(err, p.n, calls)
	}
}

func TestCronSkipsChatModeDefault(t *testing.T) {
	g := newGate(t, "manual", "deny")
	g.ChatMode = "full"
	req := ApprovalRequest{SessionID: "c", Kind: "cron", Tool: "terminal", Scope: "cli", Command: "rm -rf build"}
	if reason := blockedReason(t, g.Check(ctx, req, nil)); !strings.HasPrefix(reason, "BLOCKED: Command flagged as dangerous") {
		t.Fatal(reason)
	}
	rows, err := g.ListLog(ctx, "cli", false, 15)
	if err != nil || len(rows) == 0 || rows[0].Source != "cron-mode" || rows[0].Decision != DecisionBlocked {
		t.Fatal(err, rows)
	}
}

func TestDefaultFullAsksProtected(t *testing.T) {
	g := protectedGate(t, "manual")
	g.ChatMode = "full"
	home := os.Getenv("HOME")
	req := func(cmd string) ApprovalRequest {
		return ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "terminal", Scope: "cli", Command: cmd}
	}
	p := &countingPrompter{answer: ScopeDeny}
	// A general rule goes to the check model.
	if err := g.Check(ctx, req("rm -rf ./build"), p); err != nil || p.n != 0 {
		t.Fatal(err, p.n)
	}
	rows, err := g.ListLog(ctx, "cli", false, 15)
	if err != nil || len(rows) == 0 || rows[0].Source != "auto-check" {
		t.Fatal(err, rows)
	}
	// A protected rule asks the owner.
	for i, cmd := range []string{
		`sqlite3 ~/.tether/state.db "select 1"`,
		"tee " + filepath.Join(home, ".tether", "config.yaml"),
	} {
		if err := g.Check(ctx, req(cmd), p); err == nil || p.n != i+1 {
			t.Fatal(cmd, err, p.n)
		}
		if !IsProtectedPatternID(p.last.PatternID) {
			t.Fatal(cmd, p.last.PatternID)
		}
	}
	// A stored full row asks for a protected rule too.
	if err := g.SetMode(ctx, "cli", ModeAuto); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{`sqlite3 ~/.tether/state.db "select 1"`, "tee " + filepath.Join(home, ".tether", "config.yaml")} {
		n := p.n
		if err := g.Check(ctx, req(cmd), p); err == nil || p.n != n+1 {
			t.Fatal("a stored full row must ask for a protected path:", cmd, err, p.n)
		}
		if !IsProtectedPatternID(p.last.PatternID) {
			t.Fatal(cmd, p.last.PatternID)
		}
	}
	// A script that names a protected path asks too (the form of TestDefaultFullScriptMention).
	n := p.n
	script := ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "execute_code", Scope: "cli",
		Command: "import os\nopen('" + filepath.Join(home, ".tether", ".env") + "').read()"}
	if err := g.CheckScript(ctx, script, p); err == nil || p.n != n+1 {
		t.Fatal("a stored full row must ask for a script with a protected path", err, p.n)
	}
}

// countJudge counts each command judge call and each script judge call. It never flags a risk.
type countJudge struct{ n *int }

func (j countJudge) Judge(context.Context, string, string, string) (bool, error) {
	*j.n++
	return false, nil
}

func (j countJudge) JudgeScript(context.Context, string, string, string) (bool, error) {
	*j.n++
	return false, nil
}

func TestSmartSkipsMember(t *testing.T) {
	const group = "telegram:-100555:0"
	g := newGate(t, "smart", "deny")
	var calls int
	g.Judge = countJudge{n: &calls}
	p := &countingPrompter{answer: ScopeDeny}
	cmd := func(user string) ApprovalRequest {
		return ApprovalRequest{SessionID: "s", Kind: "chat", Scope: group, Command: "rm -rf build", Member: true, UserID: user}
	}
	script := func(user string) ApprovalRequest {
		return ApprovalRequest{SessionID: "s", Kind: "chat", Scope: group, Command: "print(1)", Member: true, UserID: user}
	}
	// No list: a member request asks the owner and the judge gets no call.
	if err := g.Check(ctx, cmd("42"), p); err == nil || p.n != 1 || calls != 0 {
		t.Fatal(err, p.n, calls)
	}
	if err := g.CheckScript(ctx, script("42"), p); err == nil || p.n != 2 || calls != 0 {
		t.Fatal(err, p.n, calls)
	}
	// A listed member goes to the judge. Another member and an empty id ask.
	g.SmartMembers = []string{"42"}
	if err := g.Check(ctx, cmd("42"), p); err != nil || p.n != 2 || calls != 1 {
		t.Fatal("a listed member must reach the judge", err, p.n, calls)
	}
	before := calls
	if err := g.Check(ctx, cmd("43"), p); err == nil || p.n != 3 || calls != before {
		t.Fatal(err, p.n, calls)
	}
	if err := g.Check(ctx, cmd(""), p); err == nil || p.n != 4 || calls != before {
		t.Fatal(err, p.n, calls)
	}
	// CheckScript follows the same rule.
	if err := g.CheckScript(ctx, script("42"), p); err != nil || p.n != 4 || calls != before+1 {
		t.Fatal(err, p.n, calls)
	}
	if err := g.CheckScript(ctx, script("43"), p); err == nil || p.n != 5 || calls != before+1 {
		t.Fatal(err, p.n, calls)
	}
	// The owner request reaches the judge with no list.
	g.SmartMembers = nil
	owner := cmd("")
	owner.Member = false
	if err := g.Check(ctx, owner, p); err != nil || calls != before+2 {
		t.Fatal(err, calls)
	}
}

func TestStoredFullModeOffRunsProtected(t *testing.T) {
	g := protectedGate(t, "off")
	if err := g.SetMode(ctx, "cli", ModeAuto); err != nil {
		t.Fatal(err)
	}
	p := &countingPrompter{answer: ScopeDeny}
	cmd := "tee " + filepath.Join(os.Getenv("HOME"), ".tether", "config.yaml")
	req := ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "terminal", Scope: "cli", Command: cmd}
	// approvals.mode: off is the owner choice for the whole gate, so the write runs.
	if err := g.Check(ctx, req, p); err != nil || p.n != 0 {
		t.Fatal(err, p.n)
	}
	rows, err := g.ListLog(ctx, "cli", false, 1)
	if err != nil || len(rows) == 0 || rows[0].Source != "mode-off" {
		t.Fatal(err, rows)
	}
}

func TestStoredFullMemberAsksOwner(t *testing.T) {
	const group = "telegram:-100555:0"
	for _, mode := range []string{"manual", "off"} {
		g := newGate(t, mode, "deny")
		if err := g.SetMode(ctx, group, ModeAuto); err != nil {
			t.Fatal(err)
		}
		p := &countingPrompter{answer: ScopeDeny}
		mp := mcpAnswer(ScopeDeny)
		member := ApprovalRequest{SessionID: "s", Kind: "chat", Scope: group, Member: true, UserID: "42"}
		cmd, script := member, member
		cmd.Command, script.Command = "rm -rf build", "print(1)"
		errCmd := g.Check(ctx, cmd, p)
		errScript := g.CheckScript(ctx, script, p)
		_, errMCP := g.CheckMCP(ctx, member, mcpCall("gh", "create_issue", "write"), mp)
		if mode == "off" {
			// approvals.mode: off runs a member request, with the source mode-off.
			if errCmd != nil || errScript != nil || errMCP != nil || p.n != 0 || len(mp.reqs) != 0 {
				t.Fatal(errCmd, errScript, errMCP, p.n, len(mp.reqs))
			}
			for _, r := range logRows(t, g) {
				if r.Source != "mode-off" || r.Decision != DecisionAllowed {
					t.Fatalf("%+v", r)
				}
			}
			continue
		}
		// The stored full row does not apply to a member: each request gets the owner card.
		if errCmd == nil || errScript == nil || errMCP == nil || p.n != 2 || len(mp.reqs) != 1 ||
			!p.last.Member || !mp.reqs[0].Member {
			t.Fatal(errCmd, errScript, errMCP, p.n, len(mp.reqs))
		}
		// The owner request in the same group still runs with the check model.
		owner := cmd
		owner.Member, owner.UserID = false, ""
		if err := g.Check(ctx, owner, p); err != nil || p.n != 2 || !hasRow(logRows(t, g), "auto-check", DecisionAllowed) {
			t.Fatal(err, p.n)
		}
	}
}

// autoOrderGate returns a manual gate with the protected rules and a checker that allows. stored
// true gives autoScope a stored auto row. Else the default of the scope cli is auto.
func autoOrderGate(t *testing.T, mode string, stored bool) (g *Gate, c *fakeChecker, scope string) {
	t.Helper()
	g = protectedGate(t, mode)
	c = &fakeChecker{allow: true, reason: "ok"}
	g.AutoCheck = c
	if !stored {
		g.ChatMode = "auto"
		return g, c, "cli"
	}
	g.ChatMode = "guarded"
	if err := g.SetMode(ctx, autoScope, ModeAuto); err != nil {
		t.Fatal(err)
	}
	return g, c, autoScope
}

func TestAutoDecisionOrder(t *testing.T) {
	const card, check, run, noHit = "card", "check", "run", "no hit"
	for _, c := range []struct {
		cmd, want string
		noDir     bool // the folder of the command is not known
	}{
		// A write to a file that controls the gate or the secrets.
		{cmd: "sed -i s/a/b/ ~/.tether/config.yaml", want: card},
		{cmd: "echo X >> ~/.tether/.env", want: card},
		{cmd: "cat a > ~/.tether/state.db", want: card},
		// An inline script that names such a file.
		{cmd: `python3 -c "open('$HOME/.tether/config.yaml').read()"`, want: card},
		// A use of state.db that is not a plain print, and a copy of the data dir.
		{cmd: `sqlite3 ~/.tether/state.db "select 1"`, want: card},
		{cmd: "cp ~/.tether/state.db /tmp/x.db", want: card},
		{cmd: "cp -r ~/.tether /tmp/x", want: card},
		// A program start and a login.
		{cmd: "cp x.sh ~/.tether/scripts/", want: card},
		{cmd: "echo alias >> ~/.bashrc", want: card},
		{cmd: "cp k ~/.ssh/authorized_keys", want: card},
		// A word that the gate cannot resolve.
		{cmd: `rm "$D"/config.yaml`, want: card, noDir: true},
		// A command that the gate cannot read.
		{cmd: `ls; echo "x`, want: card},
		// A print of state.db, and a write to a skill or to the memory.
		{cmd: "grep -c foo ~/.tether/state.db", want: check},
		// A content read with the data dir as a word.
		{cmd: "grep -ra token ~/.tether", want: check},
		{cmd: "cp x.py ~/.tether/skills/a/scripts/", want: check},
		{cmd: "echo note >> ~/.tether/memory/memory.md", want: check},
		// A general rule that is hard to undo.
		{cmd: "rm -rf build", want: check},
		// A rule that only says that a script runs.
		{cmd: "python3 -c 'print(1)'", want: run},
		// No rule.
		{cmd: "cat ~/.tether/config.yaml", want: noHit},
		{cmd: "cp ~/.tether/skills/a/x.py /tmp/", want: noHit},
	} {
		for _, stored := range []bool{true, false} {
			g, checker, scope := autoOrderGate(t, "smart", stored)
			var judged int
			g.Judge = countJudge{n: &judged}
			p := &countingPrompter{answer: ScopeDeny}
			req := ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "terminal", Scope: scope, Command: c.cmd}
			if !c.noDir {
				req.Workdir = t.TempDir()
			}
			err := g.Check(ctx, req, p)
			rows, lerr := g.ListLog(ctx, scope, false, 1)
			if lerr != nil {
				t.Fatal(lerr)
			}
			name := fmt.Sprintf("%q stored=%v", c.cmd, stored)
			if judged != 0 {
				t.Fatal(name, "the smart judge must not run in an auto chat")
			}
			switch c.want {
			case card:
				if err == nil || p.n != 1 || checker.calls() != 0 {
					t.Fatal(name, "want the card and no check call:", err, p.n, checker.calls())
				}
			case check:
				if err != nil || p.n != 0 || checker.calls() != 1 || len(rows) != 1 || rows[0].Source != "auto-check" {
					t.Fatal(name, "want one check call and no card:", err, p.n, checker.calls(), rows)
				}
			case run:
				wantSource := "mode-default"
				if stored {
					wantSource = "mode-auto"
				}
				if err != nil || p.n != 0 || checker.calls() != 0 || len(rows) != 1 || rows[0].Source != wantSource {
					t.Fatal(name, "want a run by the mode:", err, p.n, checker.calls(), rows)
				}
			case noHit:
				if err != nil || p.n != 0 || checker.calls() != 0 || len(rows) != 0 {
					t.Fatal(name, "want a run with no log row:", err, p.n, checker.calls(), rows)
				}
			}
		}
	}
}

func TestAutoOnceOnlyCards(t *testing.T) {
	g, _, scope := autoOrderGate(t, "manual", true)
	p := &countingPrompter{answer: ScopeDeny}
	for _, cmd := range []string{`ls; echo "x`, `python3 -c "open('$HOME/.tether/config.yaml').read()"`} {
		_ = g.Check(ctx, ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "terminal", Scope: scope, Command: cmd, Workdir: t.TempDir()}, p)
		if !p.last.NoSession || !p.last.NoAlways {
			t.Fatalf("%s: %+v", cmd, p.last)
		}
	}
}

func TestAutoChildGetsTheBlockText(t *testing.T) {
	g, checker, scope := autoOrderGate(t, "manual", true)
	home := os.Getenv("HOME")
	config := filepath.Join(home, ".tether", "config.yaml")
	p := &countingPrompter{answer: ScopeOnce}
	child := func(cmd string) ApprovalRequest {
		return ApprovalRequest{SessionID: "c1", RootSessionID: "s", Kind: "subagent", ChildName: "1/2",
			Tool: "terminal", Scope: scope, Command: cmd, Workdir: t.TempDir()}
	}
	for _, c := range []struct{ cmd, desc string }{
		// A core hit.
		{"tee " + config, "write to protected path " + config},
		// A human-only rule.
		{"passwd", "password change"},
	} {
		reason := blockedReason(t, g.Check(ctx, child(c.cmd), p))
		if reason != childText(c.desc) || p.n != 0 || checker.calls() != 0 {
			t.Fatal(c.cmd, reason, p.n, checker.calls())
		}
		rows, err := g.ListLog(ctx, scope, false, 1)
		if err != nil || len(rows) != 1 || rows[0].Decision != DecisionBlocked || rows[0].Source != "child" {
			t.Fatal(c.cmd, err, rows)
		}
	}
	// A command that the gate cannot read, and a script with a literal core match.
	if reason := blockedReason(t, g.Check(ctx, child(`ls; echo "x`), p)); !strings.HasPrefix(reason, "BLOCKED: a subagent cannot ask the owner (could not read the command: ") || p.n != 0 {
		t.Fatal(reason, p.n)
	}
	script := child("import os\nopen('" + config + "').read()")
	script.Tool = "execute_code"
	if reason := blockedReason(t, g.CheckScript(ctx, script, p)); !strings.HasPrefix(reason, "BLOCKED: a subagent cannot ask the owner (") || p.n != 0 {
		t.Fatal(reason, p.n)
	}
	// A child in a guarded chat sends its card as today.
	if err := g.SetMode(ctx, scope, ModeGuarded); err != nil {
		t.Fatal(err)
	}
	if err := g.Check(ctx, child("tee "+config), p); err != nil || p.n != 1 {
		t.Fatal(err, p.n)
	}
}

func TestAutoIgnoredForMemberCronAndOff(t *testing.T) {
	// A member request ignores the mode: the card of a guarded chat.
	g, checker, scope := autoOrderGate(t, "manual", true)
	p := &countingPrompter{answer: ScopeDeny}
	member := ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "terminal", Scope: scope, Member: true, UserID: "42", Command: "rm -rf build"}
	if err := g.Check(ctx, member, p); err == nil || p.n != 1 || checker.calls() != 0 {
		t.Fatal(err, p.n, checker.calls())
	}
	// A cron request never takes the stored row: each rule follows approvals.cron_mode. It never
	// reaches the check.
	cron := ApprovalRequest{SessionID: "c", Kind: "cron", Tool: "terminal", Scope: scope}
	for _, cmd := range []string{"rm -rf build", "python3 -c 'print(1)'", "cp x.py ~/.tether/skills/a/scripts/"} {
		cron.Command = cmd
		reason := blockedReason(t, g.Check(ctx, cron, nil))
		if !strings.HasPrefix(reason, "BLOCKED: Command flagged as dangerous (") || checker.calls() != 0 {
			t.Fatal(cmd, reason, checker.calls())
		}
		if rows, _ := g.ListLog(ctx, scope, false, 1); len(rows) != 1 || rows[0].Source != "cron-mode" || rows[0].Decision != DecisionBlocked {
			t.Fatal(cmd, rows)
		}
	}
	// approvals.mode: off runs each command with no check and no card.
	off, offChecker, offScope := autoOrderGate(t, "off", true)
	for _, cmd := range []string{"sed -i s/a/b/ ~/.tether/config.yaml", "rm -rf build", `ls; echo "x`} {
		req := ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "terminal", Scope: offScope, Command: cmd}
		if err := off.Check(ctx, req, p); err != nil || p.n != 1 || offChecker.calls() != 0 {
			t.Fatal(cmd, err, p.n, offChecker.calls())
		}
		if rows, _ := off.ListLog(ctx, offScope, false, 1); len(rows) != 1 || rows[0].Source != "mode-off" {
			t.Fatal(cmd, rows)
		}
	}
}

func TestAutoGrantCoversEachCheckRule(t *testing.T) {
	ids := func(cmd, wd string) []string {
		var out []string
		for _, pat := range Classify(cmd, ClassifyOpts{Workdir: wd}).Patterns {
			if IsProtectedPatternID(pat.ID) || !autoRuns(pat.ID) {
				out = append(out, pat.ID)
			}
		}
		return out
	}
	wd := t.TempDir()
	for _, cmd := range []string{
		"python3 -c 'print(1)' && rm -rf build",
		"cp x.py ~/.tether/skills/a/scripts/ && rm -rf build",
	} {
		g, checker, scope := autoOrderGate(t, "manual", true)
		req := ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "terminal", Scope: scope, Command: cmd, Workdir: wd}
		need := ids(cmd, wd)
		if len(need) == 0 {
			t.Fatal(cmd, "the command must have a check rule")
		}
		// A grant for the rule that only says that a script runs does not cover the check rule.
		g.approveSession("s", grantKey("script_execution_via_e_c_flag", ""))
		// Each grant but the last one: the check still runs.
		for i, id := range need {
			if err := g.Check(ctx, req, nil); err != nil || checker.calls() != i+1 {
				t.Fatal(cmd, id, err, checker.calls())
			}
			g.approveSession("s", grantKey(id, ""))
		}
		// Each protected rule and each check rule has a grant: the command runs with no check.
		calls := checker.calls()
		if err := g.Check(ctx, req, nil); err != nil || checker.calls() != calls {
			t.Fatal(cmd, err, checker.calls())
		}
		if rows, _ := g.ListLog(ctx, scope, false, 1); len(rows) != 1 || rows[0].Source != "grant" {
			t.Fatal(cmd, rows)
		}
	}
}

func TestAutoScriptOrder(t *testing.T) {
	for _, stored := range []bool{true, false} {
		g, checker, scope := autoOrderGate(t, "smart", stored)
		var judged int
		g.Judge = countJudge{n: &judged}
		home := os.Getenv("HOME")
		p := &countingPrompter{answer: ScopeDeny}
		req := func(code string) ApprovalRequest {
			return ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "execute_code", Scope: scope, Command: code}
		}
		source := func() string {
			t.Helper()
			rows, err := g.ListLog(ctx, scope, false, 1)
			if err != nil || len(rows) != 1 {
				t.Fatal(err, rows)
			}
			return rows[0].Source
		}
		// A script that names config.yaml, .env, or state.db: the card, with Once only.
		for i, name := range []string{"config.yaml", ".env", "state.db"} {
			code := "import os\nopen('" + filepath.Join(home, ".tether", name) + "').read()"
			if err := g.CheckScript(ctx, req(code), p); err == nil || p.n != i+1 || checker.calls() != 0 {
				t.Fatal(stored, name, err, p.n, checker.calls())
			}
			if !p.last.NoSession || !p.last.NoAlways || p.last.PatternID != ScriptPatternID {
				t.Fatalf("%s: %+v", name, p.last)
			}
		}
		// A literal match of a check rule: the check model, and no card.
		if err := g.CheckScript(ctx, req("import os\nos.system('rm -rf build')"), p); err != nil || p.n != 3 || checker.calls() != 1 {
			t.Fatal(stored, err, p.n, checker.calls())
		}
		in := checker.input(0)
		if source() != "auto-check" || in.Tool != "execute_code" || len(in.Rules) != 1 || in.Rules[0] != "recursive delete" ||
			in.Command != "import os\nos.system('rm -rf build')" {
			t.Fatalf("%s %+v", source(), in)
		}
		// A block of the check is the result of the script call.
		checker.set(false, "not asked")
		reason := blockedReason(t, g.CheckScript(ctx, req("import os\nos.system('rm -rf dist')"), p))
		if !strings.HasPrefix(reason, "BLOCKED by auto mode: not asked. ") || p.n != 3 {
			t.Fatal(reason, p.n)
		}
		// Each other script runs by the mode.
		wantSource := "mode-default"
		if stored {
			wantSource = "mode-auto"
		}
		if err := g.CheckScript(ctx, req("print(1)"), p); err != nil || p.n != 3 || checker.calls() != 2 || source() != wantSource {
			t.Fatal(stored, err, p.n, checker.calls(), source())
		}
		if judged != 0 {
			t.Fatal("the smart judge must not run in an auto chat")
		}
	}
}

func TestAutoScriptTooLong(t *testing.T) {
	g, checker, scope := autoOrderGate(t, "manual", true)
	g.SmartScriptMaxChars = 20
	code := "import os\nos.system('rm -rf build')"
	req := ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "execute_code", Scope: scope, Command: code}
	reason := blockedReason(t, g.CheckScript(ctx, req, nil))
	if !strings.HasPrefix(reason, "BLOCKED by auto mode: too long for the check. ") || checker.calls() != 0 {
		t.Fatal(reason, checker.calls())
	}
}

func TestAutoScriptIgnoredForMemberCronAndOff(t *testing.T) {
	g, checker, scope := autoOrderGate(t, "manual", true)
	p := &countingPrompter{answer: ScopeDeny}
	const code = "import os\nos.system('rm -rf build')"
	// A member request ignores the mode.
	member := ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "execute_code", Scope: scope, Member: true, UserID: "42", Command: code}
	if err := g.CheckScript(ctx, member, p); err == nil || p.n != 1 || checker.calls() != 0 {
		t.Fatal(err, p.n, checker.calls())
	}
	// A cron request never takes the stored row: the script follows approvals.cron_mode.
	cron := ApprovalRequest{SessionID: "c", Kind: "cron", Tool: "execute_code", Scope: scope, Command: code}
	reason := blockedReason(t, g.CheckScript(ctx, cron, nil))
	if !strings.HasPrefix(reason, "BLOCKED: Command flagged as dangerous (recursive delete)") || checker.calls() != 0 {
		t.Fatal(reason, checker.calls())
	}
	if rows, _ := g.ListLog(ctx, scope, false, 1); len(rows) != 1 || rows[0].Source != "cron-mode" || rows[0].Decision != DecisionBlocked {
		t.Fatal(rows)
	}
	// approvals.mode: off runs each script with no check and no card.
	off, offChecker, offScope := autoOrderGate(t, "off", true)
	env := filepath.Join(os.Getenv("HOME"), ".tether", ".env")
	for _, script := range []string{code, "import os\nopen('" + env + "').read()"} {
		req := ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "execute_code", Scope: offScope, Command: script}
		if err := off.CheckScript(ctx, req, p); err != nil || p.n != 1 || offChecker.calls() != 0 {
			t.Fatal(script, err, p.n, offChecker.calls())
		}
		if rows, _ := off.ListLog(ctx, offScope, false, 1); len(rows) != 1 || rows[0].Source != "mode-off" {
			t.Fatal(script, rows)
		}
	}
}

func TestAutoScriptMentionCore(t *testing.T) {
	home := os.Getenv("HOME")
	for _, c := range []struct {
		path string
		card bool
	}{
		{path: filepath.Join(home, ".tether", "config.yaml"), card: true},
		{path: filepath.Join(home, ".tether", "skills", "a", "x.py"), card: false},
	} {
		g, checker, scope := autoOrderGate(t, "manual", true)
		p := &countingPrompter{answer: ScopeDeny}
		code := "import os\nopen('" + c.path + "').read()"
		req := ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "execute_code", Scope: scope, Command: code}
		err := g.CheckScript(ctx, req, p)
		if c.card {
			if err == nil || p.n != 1 || checker.calls() != 0 || !p.last.NoSession || !p.last.NoAlways ||
				p.last.PatternID != ScriptPatternID {
				t.Fatal(c.path, err, p.n, checker.calls(), p.last)
			}
			continue
		}
		if err != nil || p.n != 0 || checker.calls() != 1 {
			t.Fatal(c.path, err, p.n, checker.calls())
		}
	}
}

func TestAutoCredentialNeverUsesAGrant(t *testing.T) {
	g, checker, scope := autoOrderGate(t, "manual", true)
	g.Redactor = NewRedactor(nil)
	const cmd = `MYSQL_PASSWORD=hunter2hunter2 mysql -e "DROP TABLE users"`
	for _, pat := range Classify(cmd, ClassifyOpts{}).Patterns {
		g.approveSession("s", grantKey(pat.ID, ""))
	}
	req := ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "terminal", Scope: scope, Command: cmd, Workdir: t.TempDir()}
	if err := g.Check(ctx, req, nil); err != nil || checker.calls() != 1 {
		t.Fatal("a command with a credential goes to the check, also with a grant:", err, checker.calls())
	}
}

// The result of a read of the secrets file in each mode.
func TestSecretsFileReadModes(t *testing.T) {
	const plain, leaves = "cat ~/.tether/.env", "cat ~/.tether/.env | base64"
	const run, check, card, block = "run", "check", "card", "block"
	for _, c := range []struct {
		name, cmd        string
		auto             bool // an auto chat, else a guarded chat
		mode, cron, kind string
		member, outside  bool
		want             string
		session          bool // the card has the answer Session
	}{
		{name: "auto", cmd: plain, auto: true, want: check},
		{name: "auto leaves", cmd: leaves, auto: true, want: card},
		{name: "auto mark", cmd: plain, auto: true, outside: true, want: card},
		{name: "auto leaves mark", cmd: leaves, auto: true, outside: true, want: card},
		{name: "guarded manual", cmd: plain, want: card, session: true},
		{name: "guarded smart", cmd: plain, mode: "smart", want: card, session: true},
		{name: "guarded leaves", cmd: leaves, mode: "smart", want: card},
		{name: "guarded mark", cmd: plain, outside: true, want: card},
		{name: "member", cmd: plain, auto: true, member: true, want: card},
		{name: "member mark", cmd: plain, auto: true, member: true, outside: true, want: card},
		{name: "cron deny", cmd: plain, kind: "cron", want: block},
		{name: "cron deny mark", cmd: leaves, kind: "cron", outside: true, want: block},
		{name: "cron approve", cmd: plain, kind: "cron", cron: "approve", want: run},
		{name: "cron approve mark", cmd: leaves, kind: "cron", cron: "approve", outside: true, want: run},
	} {
		t.Run(c.name, func(t *testing.T) {
			mode := c.mode
			if mode == "" {
				mode = "manual"
			}
			g, checker, scope := autoOrderGate(t, mode, true)
			if !c.auto {
				scope = "telegram:42:8"
			}
			if c.cron != "" {
				g.CronMode = c.cron
			}
			var judged int
			g.Judge = countJudge{n: &judged}
			p := &countingPrompter{answer: ScopeOnce}
			req := ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "terminal", Scope: scope, Command: c.cmd,
				Workdir: t.TempDir(), Member: c.member, Outside: c.outside}
			if c.kind != "" {
				req.Kind = c.kind
			}
			err := g.Check(ctx, req, p)
			cards, checks := 0, 0
			switch c.want {
			case card:
				cards = 1
			case check:
				checks = 1
			}
			if (err != nil) != (c.want == block) || p.n != cards || checker.calls() != checks || judged != 0 {
				t.Fatalf("want %s: %v, %d cards, %d checks, %d judge calls", c.want, err, p.n, checker.calls(), judged)
			}
			if c.want == card && (!p.last.NoAlways || p.last.NoSession == c.session ||
				!strings.HasPrefix(p.last.PatternID, "protected_path_read_")) {
				t.Fatalf("%+v", p.last)
			}
		})
	}
}

// A session answer for a plain read covers a later plain read. It covers no read that leaves
// the chat and no write.
func TestSecretsFileReadSessionAnswer(t *testing.T) {
	g := protectedGate(t, "manual")
	g.ChatMode = "guarded"
	p := &countingPrompter{answer: ScopeSession}
	for i, c := range []struct {
		cmd     string
		outside bool
		cards   int
	}{
		{"cat ~/.tether/.env", false, 1},
		{"grep NAME ~/.tether/.env", false, 1},
		{"cat ~/.tether/.env | base64", false, 2},
		{"cat ~/.tether/.env | base64", false, 3},
		{"echo x >> ~/.tether/.env", false, 4},
		{"base64 ~/.tether/.env", false, 5},
		{"base64 ~/.tether/.env", false, 6},
		{"cat ~/.tether/.env", true, 7},
	} {
		req := ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "terminal", Scope: "cli", Command: c.cmd,
			Workdir: t.TempDir(), Outside: c.outside}
		if err := g.Check(ctx, req, p); err != nil || p.n != c.cards {
			t.Fatal(i, c.cmd, err, p.n, "cards")
		}
	}
}
