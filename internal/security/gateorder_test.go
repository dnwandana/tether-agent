package security

import (
	"context"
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
		if err := g.SetMode(ctx, "cli", ModeFull); err != nil {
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
	if err := g.SetMode(ctx, "telegram:1:0", ModeFull); err != nil {
		t.Fatal(err)
	}
	before := p.n
	if err := g.Check(ctx, ApprovalRequest{SessionID: "s", Scope: "telegram:1:0", Command: cmd}, p); err != nil || p.n != before+1 || !p.last.Unread {
		t.Fatal("a stored full row must ask for an unread command", err, p.n)
	}
	// The default full of a single-owner chat still asks.
	g.ChatMode = ModeFull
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

func TestLiveModeFull(t *testing.T) {
	g := newGate(t, "manual", "deny")
	// A no-row topic follows approvals.mode only when ChatMode is guarded or the scope is a group.
	g.ChatMode = "guarded"
	const scope = "telegram:42:7"
	if err := g.SetMode(ctx, scope, ModeFull); err != nil {
		t.Fatal(err)
	}
	p := &countingPrompter{answer: ScopeDeny}
	if err := g.Check(ctx, ApprovalRequest{SessionID: "s", Scope: scope, Command: "rm -rf build"}, p); err != nil || p.n != 0 {
		t.Fatal(err, p.n)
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
	req := func(scope string) ApprovalRequest {
		return ApprovalRequest{SessionID: "s", Kind: "chat", Tool: "terminal", Scope: scope, Command: "rm -rf build"}
	}
	// No row in cli: the default full runs the command and writes mode-default.
	if err := g.Check(ctx, req("cli"), p); err != nil || p.n != 0 || calls != 0 || source("cli") != "mode-default" {
		t.Fatal(err, p.n, calls)
	}
	// A stored full row keeps mode-full.
	if err := g.SetMode(ctx, "dashboard", ModeFull); err != nil {
		t.Fatal(err)
	}
	if err := g.Check(ctx, req("dashboard"), p); err != nil || p.n != 0 || source("dashboard") != "mode-full" {
		t.Fatal(err, p.n)
	}
	// A group with no row stays guarded, so approvals.mode smart runs the judge.
	if err := g.Check(ctx, req(group), p); err != nil || p.n != 0 || calls != 1 || source(group) != "smart" {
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
	// A general rule runs with the source mode-default.
	if err := g.Check(ctx, req("rm -rf ./build"), p); err != nil || p.n != 0 {
		t.Fatal(err, p.n)
	}
	rows, err := g.ListLog(ctx, "cli", false, 15)
	if err != nil || len(rows) == 0 || rows[0].Source != "mode-default" {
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
	if err := g.SetMode(ctx, "cli", ModeFull); err != nil {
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
	if err := g.SetMode(ctx, "cli", ModeFull); err != nil {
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
		if err := g.SetMode(ctx, group, ModeFull); err != nil {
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
		// The owner request in the same group still runs with mode-full.
		owner := cmd
		owner.Member, owner.UserID = false, ""
		if err := g.Check(ctx, owner, p); err != nil || p.n != 2 || !hasRow(logRows(t, g), "mode-full", DecisionAllowed) {
			t.Fatal(err, p.n)
		}
	}
}
