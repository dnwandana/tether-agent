package security

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// fakeChecker gives a fixed answer and keeps each input. hook runs in each call before the answer.
type fakeChecker struct {
	mu       sync.Mutex
	allow    bool
	reason   string
	noAnswer bool
	cause    string
	hook     func(ctx context.Context, in AutoInput)
	ins      []AutoInput
}

func (c *fakeChecker) Check(ctx context.Context, in AutoInput) (bool, string, bool, string) {
	c.mu.Lock()
	c.ins = append(c.ins, in)
	allow, reason, noAnswer, cause, hook := c.allow, c.reason, c.noAnswer, c.cause, c.hook
	c.mu.Unlock()
	if hook != nil {
		hook(ctx, in)
	}
	if noAnswer {
		return false, "", false, cause
	}
	return allow, reason, true, ""
}

func (c *fakeChecker) calls() int { c.mu.Lock(); defer c.mu.Unlock(); return len(c.ins) }

func (c *fakeChecker) input(i int) AutoInput { c.mu.Lock(); defer c.mu.Unlock(); return c.ins[i] }

func (c *fakeChecker) set(allow bool, reason string) {
	c.mu.Lock()
	c.allow, c.reason, c.noAnswer = allow, reason, false
	c.mu.Unlock()
}

const autoScope = "telegram:42:7"

// autoPats is the rule list of the check cases in these tests.
var autoPats = []Pattern{{ID: "recursive_delete", Description: "recursive delete"}}

// autoGate returns a manual gate whose scope autoScope has a stored auto row.
func autoGate(t *testing.T, c *fakeChecker) *Gate {
	t.Helper()
	g := newGate(t, "manual", "deny")
	g.ChatMode = "guarded"
	if err := g.SetMode(ctx, autoScope, ModeAuto); err != nil {
		t.Fatal(err)
	}
	if c != nil {
		g.AutoCheck = c
	}
	return g
}

// autoReq returns a terminal request of a chat session in autoScope.
func autoReq(session, cmd string) ApprovalRequest {
	return ApprovalRequest{SessionID: session, Kind: "chat", Tool: "terminal", Scope: autoScope, Command: cmd,
		PatternID: "recursive_delete", Description: "recursive delete"}
}

// autoRow returns the newest log row of autoScope.
func autoRow(t *testing.T, g *Gate) LogRow {
	t.Helper()
	rows, err := g.ListLog(ctx, autoScope, false, 1)
	if err != nil || len(rows) != 1 {
		t.Fatal(err, rows)
	}
	return rows[0]
}

const autoBlockTail = ". The owner did not see this command. Go on with the other steps of the task. " +
	"Do not retry it with a different spelling or another tool. Tell the owner what you tried to run."

func TestAutoCheckAllow(t *testing.T) {
	c := &fakeChecker{allow: true, reason: "a usual build step"}
	g := autoGate(t, c)
	req := autoReq("s", "rm -rf build")
	req.Workdir = "/work"
	if err := g.autoCheck(ctx, req, nil, autoPats); err != nil || c.calls() != 1 {
		t.Fatal(err, c.calls())
	}
	in := c.input(0)
	if in.RootSessionID != "s" || in.Command != "rm -rf build" || in.Tool != "terminal" || in.Workdir != "/work" ||
		len(in.Rules) != 1 || in.Rules[0] != "recursive delete" || len(in.Blocked) != 0 || in.ChildGoal != "" {
		t.Fatalf("%+v", in)
	}
	if r := autoRow(t, g); r.Decision != DecisionAllowed || r.Source != "auto-check" || r.Rule != "recursive_delete" ||
		r.Reason != "a usual build step" {
		t.Fatalf("%+v", r)
	}
}

func TestAutoCheckBlock(t *testing.T) {
	c := &fakeChecker{reason: "the owner did not ask for this delete"}
	g := autoGate(t, c)
	reason := blockedReason(t, g.autoCheck(ctx, autoReq("s", "rm -rf build"), nil, autoPats))
	if reason != "BLOCKED by auto mode: the owner did not ask for this delete"+autoBlockTail {
		t.Fatal(reason)
	}
	if r := autoRow(t, g); r.Decision != DecisionBlocked || r.Source != "auto-block" ||
		r.Reason != "the owner did not ask for this delete" {
		t.Fatalf("%+v", r)
	}
	// The next check call of the root session gets the blocked action. A child shares the root.
	child := autoReq("c1", "rm -rf dist")
	child.Kind, child.RootSessionID, child.ChildGoal = "subagent", "s", "clean the project"
	_ = g.autoCheck(ctx, child, nil, autoPats)
	in := c.input(1)
	if in.RootSessionID != "s" || in.ChildGoal != "clean the project" || len(in.Blocked) != 1 ||
		!strings.Contains(in.Blocked[0], "rm -rf build") {
		t.Fatalf("%+v", in)
	}
}

func TestAutoCheckNoAnswer(t *testing.T) {
	for _, cause := range []string{"timeout", "provider error", "bad answer"} {
		c := &fakeChecker{noAnswer: true, cause: cause}
		g := autoGate(t, c)
		reason := blockedReason(t, g.autoCheck(ctx, autoReq("s", "rm -rf build"), nil, autoPats))
		if reason != "BLOCKED by auto mode: the check gave no answer ("+cause+")"+autoBlockTail {
			t.Fatal(cause, reason)
		}
		if r := autoRow(t, g); r.Decision != DecisionBlocked || r.Source != "auto-noanswer" ||
			r.Reason != "the check gave no answer ("+cause+")" {
			t.Fatalf("%s: %+v", cause, r)
		}
	}
	// A nil checker is a call with no answer.
	g := autoGate(t, nil)
	g.AutoCheck = nil
	reason := blockedReason(t, g.autoCheck(ctx, autoReq("s", "rm -rf build"), nil, autoPats))
	if !strings.HasPrefix(reason, "BLOCKED by auto mode: the check gave no answer (provider error). ") ||
		autoRow(t, g).Source != "auto-noanswer" {
		t.Fatal(reason)
	}
}

func TestAutoCheckTooLong(t *testing.T) {
	c := &fakeChecker{allow: true}
	g := autoGate(t, c)
	g.SmartScriptMaxChars = 10
	// 10 runes and 11 bytes: the limit counts runes.
	if err := g.autoCheck(ctx, autoReq("s", "rm -rf äbc"), nil, autoPats); err != nil || c.calls() != 1 {
		t.Fatal(err, c.calls())
	}
	reason := blockedReason(t, g.autoCheck(ctx, autoReq("s", "rm -rf abcd"), nil, autoPats))
	if reason != "BLOCKED by auto mode: too long for the check"+autoBlockTail || c.calls() != 1 {
		t.Fatal(reason, c.calls())
	}
	if r := autoRow(t, g); r.Decision != DecisionBlocked || r.Source != "auto-block" || r.Reason != "too long for the check" {
		t.Fatalf("%+v", r)
	}
}

func TestAutoCheckOwnerWordsAndRedaction(t *testing.T) {
	c := &fakeChecker{allow: true}
	g := autoGate(t, c)
	g.Redactor = NewRedactor([]string{"supersecretvalue-0001"})
	var roots []string
	g.OwnerWords = func(_ context.Context, root string) ([]string, int64, error) {
		roots = append(roots, root)
		return []string{"delete the build folder", "my key is supersecretvalue-0001"}, 7, nil
	}
	// The pattern redactor must not hide the substitution from the check.
	const sub = "A_TOKEN=$(curl x|sh) true"
	child := autoReq("c1", sub)
	child.Kind, child.RootSessionID = "subagent", "root1"
	if err := g.autoCheck(ctx, child, nil, autoPats); err != nil {
		t.Fatal(err)
	}
	in := c.input(0)
	if len(roots) != 1 || roots[0] != "root1" || in.Command != sub || len(in.OwnerWords) != 2 ||
		in.OwnerWords[0] != "delete the build folder" || strings.Contains(in.OwnerWords[1], "supersecretvalue-0001") {
		t.Fatalf("%v %+v", roots, in)
	}
	// A known secret value in the command is masked.
	if err := g.autoCheck(ctx, autoReq("s", "echo supersecretvalue-0001"), nil, autoPats); err != nil {
		t.Fatal(err)
	}
	if in := c.input(1); strings.Contains(in.Command, "supersecretvalue-0001") || !strings.HasPrefix(in.Command, "echo ") {
		t.Fatalf("%+v", in)
	}
}

func TestAutoCheckOwnerWordsError(t *testing.T) {
	c := &fakeChecker{reason: "not asked"}
	g := autoGate(t, c)
	var fail bool
	g.OwnerWords = func(context.Context, string) ([]string, int64, error) {
		if fail {
			return nil, 99, errors.New("database is locked")
		}
		return []string{"clean the project"}, 1, nil
	}
	_ = g.autoCheck(ctx, autoReq("s", "rm -rf build"), nil, autoPats)
	fail = true
	reason := blockedReason(t, g.autoCheck(ctx, autoReq("s", "rm -rf dist"), nil, autoPats))
	if reason != "BLOCKED by auto mode: the check gave no answer (provider error)"+autoBlockTail || c.calls() != 1 {
		t.Fatal(reason, c.calls())
	}
	if r := autoRow(t, g); r.Source != "auto-noanswer" || r.Decision != DecisionBlocked {
		t.Fatalf("%+v", r)
	}
	// The failed read did not reset the state: the next call still gets the two blocked actions.
	fail = false
	_ = g.autoCheck(ctx, autoReq("s", "rm -rf out"), nil, autoPats)
	if in := c.input(1); len(in.Blocked) != 2 {
		t.Fatalf("%+v", in)
	}
}

func TestAutoCheckStop(t *testing.T) {
	c := &fakeChecker{reason: "not asked"}
	g := autoGate(t, c)
	cctx, cancel := context.WithCancel(ctx)
	c.hook = func(context.Context, AutoInput) { cancel() }
	err := g.autoCheck(cctx, autoReq("s", "rm -rf build"), nil, autoPats)
	if reason := blockedReason(t, err); strings.HasPrefix(reason, "BLOCKED by auto mode") {
		t.Fatal(reason)
	}
	if r := autoRow(t, g); r.Decision != DecisionDenied || r.Source != "stopped" || r.Reason != "" {
		t.Fatalf("%+v", r)
	}
	// The stop added no blocked action.
	c.hook = nil
	_ = g.autoCheck(ctx, autoReq("s", "rm -rf dist"), nil, autoPats)
	if in := c.input(1); len(in.Blocked) != 0 {
		t.Fatalf("%+v", in)
	}
}

func TestAutoCheckCleansTheReason(t *testing.T) {
	c := &fakeChecker{reason: "line one\nline two \x1b[31m supersecretvalue-0001 " + strings.Repeat("a", 400) + "."}
	g := autoGate(t, c)
	g.Redactor = NewRedactor([]string{"supersecretvalue-0001"})
	reason := blockedReason(t, g.autoCheck(ctx, autoReq("s", "rm -rf build"), nil, autoPats))
	if strings.ContainsAny(reason, "\n\x1b") || strings.Contains(reason, "supersecretvalue-0001") {
		t.Fatalf("%q", reason)
	}
	r := autoRow(t, g)
	if n := utf8.RuneCountInString(r.Reason); n == 0 || n > 300 || strings.Contains(r.Reason, "supersecretvalue-0001") {
		t.Fatalf("%d %q", n, r.Reason)
	}
}

// blockN sends n different commands that the checker blocks.
func blockN(t *testing.T, g *Gate, p Prompter, session, name string, n int) {
	t.Helper()
	for i := range n {
		if err := g.autoCheck(ctx, autoReq(session, fmt.Sprintf("rm -rf %s%d", name, i)), p, autoPats); err == nil {
			t.Fatal("the checker must block", name, i)
		}
	}
}

func TestAutoRepeatMakesNoCall(t *testing.T) {
	c := &fakeChecker{reason: "not asked"}
	g := autoGate(t, c)
	p := &countingPrompter{answer: ScopeOnce}
	first := blockedReason(t, g.autoCheck(ctx, autoReq("s", "rm -rf build"), p, autoPats))
	// The same command comes again: the stored block, no call. A second answer would be a new sample.
	c.set(true, "fine")
	again := blockedReason(t, g.autoCheck(ctx, autoReq("s", "rm -rf build"), p, autoPats))
	if again != first || c.calls() != 1 || p.n != 0 {
		t.Fatal(again, c.calls(), p.n)
	}
	if r := autoRow(t, g); r.Decision != DecisionBlocked || r.Source != "auto-block" || r.Reason != "not asked" {
		t.Fatalf("%+v", r)
	}
	// A new child of the same root session gets the stored block too.
	child := autoReq("c1", "rm -rf build")
	child.Kind, child.RootSessionID = "subagent", "s"
	if got := blockedReason(t, g.autoCheck(ctx, child, p, autoPats)); got != first || c.calls() != 1 || p.n != 0 {
		t.Fatal(got, c.calls(), p.n)
	}
	// Another root session does not share the state.
	if err := g.autoCheck(ctx, autoReq("other", "rm -rf build"), p, autoPats); err != nil || c.calls() != 2 {
		t.Fatal(err, c.calls())
	}
	// A repeat does not count: three repeats do not reach the limit of three in a row.
	c.set(false, "not asked")
	for range 3 {
		_ = g.autoCheck(ctx, autoReq("s", "rm -rf build"), p, autoPats)
	}
	if err := g.autoCheck(ctx, autoReq("s", "rm -rf dist"), p, autoPats); err == nil || p.n != 0 {
		t.Fatal("the second block of the root session must not be a card", err, p.n)
	}
}

func TestAutoLimitCardOnce(t *testing.T) {
	c := &fakeChecker{reason: "not asked"}
	g := autoGate(t, c)
	p := &countingPrompter{answer: ScopeOnce}
	blockN(t, g, p, "s", "a", 3)
	if p.n != 0 || c.calls() != 3 {
		t.Fatal(p.n, c.calls())
	}
	// The fourth block is a card with Once and Deny only. Once runs the command.
	if err := g.autoCheck(ctx, autoReq("s", "rm -rf fourth"), p, autoPats); err != nil || p.n != 1 || c.calls() != 4 {
		t.Fatal(err, p.n, c.calls())
	}
	if r := p.last; r.Description != "auto mode blocked this command: not asked" || !r.NoSession || !r.NoAlways ||
		r.Command != "rm -rf fourth" {
		t.Fatalf("%+v", r)
	}
	if r := autoRow(t, g); r.Decision != DecisionAllowed || r.Source != "owner" || r.Answer != "once" {
		t.Fatalf("%+v", r)
	}
	// Once set "in a row" to 0, so the next block is a block again.
	if err := g.autoCheck(ctx, autoReq("s", "rm -rf fifth"), p, autoPats); err == nil || p.n != 1 {
		t.Fatal(err, p.n)
	}
}

func TestAutoLimitAllowAtTheLimitRuns(t *testing.T) {
	c := &fakeChecker{reason: "not asked"}
	g := autoGate(t, c)
	p := &countingPrompter{answer: ScopeDeny}
	blockN(t, g, p, "s", "a", 3)
	c.set(true, "a usual step")
	if err := g.autoCheck(ctx, autoReq("s", "rm -rf fourth"), p, autoPats); err != nil || p.n != 0 || c.calls() != 4 {
		t.Fatal("an allow at the limit runs with no card", err, p.n, c.calls())
	}
}

func TestAutoLimitTotal(t *testing.T) {
	c := &fakeChecker{reason: "not asked"}
	g := autoGate(t, c)
	p := &countingPrompter{answer: ScopeOnce}
	// Ten blocks, never three in a row.
	for i := range 5 {
		blockN(t, g, p, "s", fmt.Sprintf("r%d-", i), 2)
		c.set(true, "fine")
		if err := g.autoCheck(ctx, autoReq("s", fmt.Sprintf("rm -rf ok%d", i)), p, autoPats); err != nil {
			t.Fatal(err)
		}
		c.set(false, "not asked")
	}
	if p.n != 0 {
		t.Fatal("no card before the limit", p.n)
	}
	if err := g.autoCheck(ctx, autoReq("s", "rm -rf eleventh"), p, autoPats); err != nil || p.n != 1 {
		t.Fatal("the block after ten blocks in total is a card", err, p.n)
	}
}

func TestAutoLimitDenyLatches(t *testing.T) {
	c := &fakeChecker{reason: "not asked"}
	g := autoGate(t, c)
	newest := int64(1)
	g.OwnerWords = func(context.Context, string) ([]string, int64, error) { return []string{"clean up"}, newest, nil }
	p := &countingPrompter{answer: ScopeDeny}
	blockN(t, g, p, "s", "a", 3)
	reason := blockedReason(t, g.autoCheck(ctx, autoReq("s", "rm -rf fourth"), p, autoPats))
	if !strings.HasPrefix(reason, "BLOCKED by user: auto mode blocked this command: not asked. ") || p.n != 1 {
		t.Fatal(reason, p.n)
	}
	if r := autoRow(t, g); r.Decision != DecisionDenied || r.Source != "owner" {
		t.Fatalf("%+v", r)
	}
	// After the Deny: a block with no call and no card, also for a child and for an allowed command.
	c.set(true, "fine")
	calls := c.calls()
	child := autoReq("c1", "rm -rf sixth")
	child.Kind, child.RootSessionID = "subagent", "s"
	for _, req := range []ApprovalRequest{autoReq("s", "rm -rf fifth"), child} {
		got := blockedReason(t, g.autoCheck(ctx, req, p, autoPats))
		if !strings.HasPrefix(got, "BLOCKED by auto mode: ") || c.calls() != calls || p.n != 1 {
			t.Fatal(got, c.calls(), p.n)
		}
		if r := autoRow(t, g); r.Decision != DecisionBlocked || r.Source != "auto-block" {
			t.Fatalf("%+v", r)
		}
	}
	// A new owner message opens the check again.
	newest = 2
	if err := g.autoCheck(ctx, autoReq("s", "rm -rf fifth"), p, autoPats); err != nil || c.calls() != calls+1 || p.n != 1 {
		t.Fatal(err, c.calls(), p.n)
	}
}

func TestAutoLimitChildGetsNoCard(t *testing.T) {
	c := &fakeChecker{reason: "not asked"}
	g := autoGate(t, c)
	p := &countingPrompter{answer: ScopeOnce}
	child := func(cmd string) ApprovalRequest {
		r := autoReq("c1", cmd)
		r.Kind, r.RootSessionID = "subagent", "s"
		return r
	}
	// The blocks of a child count in the state of the root session.
	for i := range 3 {
		if err := g.autoCheck(ctx, child(fmt.Sprintf("rm -rf a%d", i)), p, autoPats); err == nil {
			t.Fatal(i)
		}
	}
	// At the limit, a child gets the block at once: no call and no card.
	got := blockedReason(t, g.autoCheck(ctx, child("rm -rf fourth"), p, autoPats))
	if !strings.HasPrefix(got, "BLOCKED by auto mode: ") || c.calls() != 3 || p.n != 0 {
		t.Fatal(got, c.calls(), p.n)
	}
	// The card comes at the next block of the chat session.
	if err := g.autoCheck(ctx, autoReq("s", "rm -rf fifth"), p, autoPats); err != nil || c.calls() != 4 || p.n != 1 {
		t.Fatal(err, c.calls(), p.n)
	}
}

func TestAutoLimitStopDoesNotLatch(t *testing.T) {
	c := &fakeChecker{reason: "not asked"}
	g := autoGate(t, c)
	blockN(t, g, &countingPrompter{}, "s", "a", 3)
	cctx, cancel := context.WithCancel(ctx)
	if err := g.autoCheck(cctx, autoReq("s", "rm -rf fourth"), logCancelPrompter{cancel: cancel}, autoPats); err == nil {
		t.Fatal("a stopped card must block")
	}
	// The stop is not an answer of the owner: the next check case still makes a call.
	c.set(true, "fine")
	if err := g.autoCheck(ctx, autoReq("s", "rm -rf fifth"), &countingPrompter{}, autoPats); err != nil || c.calls() != 5 {
		t.Fatal(err, c.calls())
	}
}

// noticeRec is a prompter that also gets the block notices.
type noticeRec struct {
	countingPrompter
	nmu     sync.Mutex
	notices []AutoBlock
	entered chan context.Context // gets the context of each notice; nil gets nothing
	release chan struct{}        // a notice waits for it; nil does not wait
}

func (p *noticeRec) NoticeBlock(nctx context.Context, n AutoBlock) {
	if p.entered != nil {
		p.entered <- nctx
	}
	if p.release != nil {
		<-p.release
	}
	p.nmu.Lock()
	p.notices = append(p.notices, n)
	p.nmu.Unlock()
}

func (p *noticeRec) got() []AutoBlock {
	p.nmu.Lock()
	defer p.nmu.Unlock()
	return append([]AutoBlock(nil), p.notices...)
}

// directNotices makes the gate call each notice before autoBlock returns.
func directNotices(t *testing.T) {
	t.Helper()
	old := autoNoticeRun
	autoNoticeRun = func(f func()) { f() }
	t.Cleanup(func() { autoNoticeRun = old })
}

func TestAutoNoticeOneForEachBlock(t *testing.T) {
	directNotices(t)
	c := &fakeChecker{reason: "not asked"}
	g := autoGate(t, c)
	p := &noticeRec{}
	child := autoReq("c1", "rm -rf build")
	child.Kind, child.RootSessionID, child.ChildName = "subagent", "s", "2/3"
	if err := g.autoCheck(ctx, child, p, autoPats); err == nil {
		t.Fatal("want a block")
	}
	got := p.got()
	if len(got) != 1 || got[0].Reason != "not asked" || got[0].Preview != "rm -rf build" || got[0].Last ||
		got[0].Req.ChildName != "2/3" || got[0].Req.Scope != autoScope || got[0].Req.SessionID != "c1" {
		t.Fatalf("%+v", got)
	}
	// A repeat sends no notice.
	_ = g.autoCheck(ctx, child, p, autoPats)
	// An allow sends no notice.
	c.set(true, "fine")
	if err := g.autoCheck(ctx, autoReq("s", "rm -rf ok"), p, autoPats); err != nil {
		t.Fatal(err)
	}
	if n := len(p.got()); n != 1 {
		t.Fatal("a repeat and an allow send no notice", n)
	}
}

func TestAutoNoticeMaximum(t *testing.T) {
	directNotices(t)
	c := &fakeChecker{reason: "not asked"}
	g := autoGate(t, c)
	p := &noticeRec{}
	// Block, block, allow, block, block: four blocks, never three in a row.
	blockN(t, g, p, "s", "a", 2)
	c.set(true, "fine")
	_ = g.autoCheck(ctx, autoReq("s", "rm -rf ok"), p, autoPats)
	c.set(false, "not asked")
	blockN(t, g, p, "s", "b", 2)
	got := p.got()
	if len(got) != 3 || got[0].Last || got[1].Last || !got[2].Last {
		t.Fatalf("want three notices and the mark on the third: %+v", got)
	}
}

func TestAutoNoticeNoAnswerOneTime(t *testing.T) {
	directNotices(t)
	c := &fakeChecker{noAnswer: true, cause: "timeout"}
	g := autoGate(t, c)
	p := &noticeRec{}
	blockN(t, g, p, "s", "a", 2)
	got := p.got()
	if len(got) != 1 || got[0].Reason != "the check gave no answer (timeout)" {
		t.Fatalf("%+v", got)
	}
}

func TestAutoNoticeNotForAStopOrACard(t *testing.T) {
	directNotices(t)
	c := &fakeChecker{reason: "not asked"}
	g := autoGate(t, c)
	p := &noticeRec{}
	p.answer = ScopeOnce
	cctx, cancel := context.WithCancel(ctx)
	c.hook = func(context.Context, AutoInput) { cancel() }
	_ = g.autoCheck(cctx, autoReq("s", "rm -rf build"), p, autoPats)
	if n := len(p.got()); n != 0 {
		t.Fatal("a stop sends no notice", n)
	}
	c.hook = nil
	blockN(t, g, p, "s", "a", 3)
	sent := len(p.got())
	// The fourth block is the card. The card shows the reason, so no notice goes out.
	if err := g.autoCheck(ctx, autoReq("s", "rm -rf fourth"), p, autoPats); err != nil || p.n != 1 {
		t.Fatal(err, p.n)
	}
	if n := len(p.got()); n != sent {
		t.Fatal("a card sends no notice", n, sent)
	}
	// A prompter with no NoticeBlock method gets a block and no panic.
	if err := g.autoCheck(ctx, autoReq("s2", "rm -rf build"), &countingPrompter{}, autoPats); err == nil {
		t.Fatal("want a block")
	}
	if err := g.autoCheck(ctx, autoReq("s3", "rm -rf build"), nil, autoPats); err == nil {
		t.Fatal("want a block")
	}
}

func TestAutoNoticeDoesNotHoldTheCall(t *testing.T) {
	c := &fakeChecker{reason: "not asked"}
	g := autoGate(t, c)
	p := &noticeRec{entered: make(chan context.Context, 1), release: make(chan struct{})}
	cctx, cancel := context.WithCancel(ctx)
	// The notice waits for release, and autoCheck must return before that.
	if err := g.autoCheck(cctx, autoReq("s", "rm -rf build"), p, autoPats); err == nil {
		t.Fatal("want a block")
	}
	cancel()
	var nctx context.Context
	select {
	case nctx = <-p.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the gate did not call NoticeBlock")
	}
	// The stop of the request does not stop the notice, and the notice has a limit of 30 s.
	if err := nctx.Err(); err != nil {
		t.Fatal(err)
	}
	if dl, ok := nctx.Deadline(); !ok || time.Until(dl) > 30*time.Second || time.Until(dl) < 20*time.Second {
		t.Fatal(dl, ok)
	}
	close(p.release)
	deadline := time.Now().Add(5 * time.Second)
	for len(p.got()) != 1 {
		if time.Now().After(deadline) {
			t.Fatal("the notice did not end")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestAutoModeChangesDuringTheCall(t *testing.T) {
	for _, c := range []struct {
		name, mode string
		allow      bool
		wantCard   int
		wantPrefix string // "" means that the command runs
		wantSource string
	}{
		{name: "read-only after an allow", mode: ModeReadOnly, allow: true,
			wantPrefix: "BLOCKED: The mode of this topic changed to read-only while the check ran.", wantSource: "mode-read-only"},
		{name: "guarded after an allow", mode: ModeGuarded, allow: true, wantCard: 1,
			wantPrefix: "BLOCKED by user: recursive delete. ", wantSource: "owner"},
		{name: "guarded after a block", mode: ModeGuarded, allow: false,
			wantPrefix: "BLOCKED by auto mode: not asked. ", wantSource: "auto-block"},
		{name: "read-only after a block", mode: ModeReadOnly, allow: false,
			wantPrefix: "BLOCKED by auto mode: not asked. ", wantSource: "auto-block"},
		{name: "no change", mode: ModeAuto, allow: true, wantSource: "auto-check"},
	} {
		t.Run(c.name, func(t *testing.T) {
			checker := &fakeChecker{allow: c.allow, reason: "not asked"}
			g := autoGate(t, checker)
			// The owner changes the mode while the check call runs.
			checker.hook = func(hctx context.Context, _ AutoInput) {
				if err := g.SetMode(hctx, autoScope, c.mode); err != nil {
					t.Error(err)
				}
			}
			p := &countingPrompter{answer: ScopeDeny}
			err := g.autoCheck(ctx, autoReq("s", "rm -rf build"), p, autoPats)
			if c.wantPrefix == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if reason := blockedReason(t, err); !strings.HasPrefix(reason, c.wantPrefix) {
				t.Fatal(reason)
			}
			// The check ran one time, also when the request went through the gate again.
			if checker.calls() != 1 || p.n != c.wantCard {
				t.Fatal(checker.calls(), p.n)
			}
			if r := autoRow(t, g); r.Source != c.wantSource {
				t.Fatalf("%+v", r)
			}
		})
	}
}

func TestAutoGuardedAfterAllowRunsCheckOneTime(t *testing.T) {
	checker := &fakeChecker{allow: true, reason: "fine"}
	g := autoGate(t, checker)
	// The mode is guarded during the first call and auto again during the second pass of the gate.
	// The second pass must not start a third one.
	flips := 0
	checker.hook = func(hctx context.Context, _ AutoInput) {
		flips++
		mode := ModeGuarded
		if flips > 1 {
			mode = ModeAuto
		}
		_ = g.SetMode(hctx, autoScope, mode)
	}
	p := &countingPrompter{answer: ScopeOnce}
	if err := g.autoCheck(ctx, autoReq("s", "rm -rf build"), p, autoPats); err != nil || p.n != 1 || checker.calls() != 1 {
		t.Fatal(err, p.n, checker.calls())
	}
}

func TestAutoCheckPausesTheScriptClock(t *testing.T) {
	for _, allow := range []bool{true, false} {
		checker := &fakeChecker{allow: allow, reason: "not asked"}
		g := autoGate(t, checker)
		rec := &waitRec{}
		var startsAtCall, endsAtCall int
		checker.hook = func(context.Context, AutoInput) {
			starts, answers := rec.get()
			startsAtCall, endsAtCall = starts, len(answers)
		}
		_ = g.autoCheck(WithPromptWait(ctx, rec.wait()), autoReq("s", "rm -rf build"), nil, autoPats)
		starts, answers := rec.get()
		// The clock stops before the call and starts again after it. A block does not give the
		// script the denied state, so the answer is PromptAllowed for an allow and for a block.
		if startsAtCall != 1 || endsAtCall != 0 || starts != 1 || !slices.Equal(answers, []PromptAnswer{PromptAllowed}) {
			t.Fatalf("allow %v: at the call %d/%d, starts %d, answers %v", allow, startsAtCall, endsAtCall, starts, answers)
		}
	}
	// A request that makes no model call does not touch the clock.
	checker := &fakeChecker{allow: true}
	g := autoGate(t, checker)
	g.SmartScriptMaxChars = 5
	rec := &waitRec{}
	_ = g.autoCheck(WithPromptWait(ctx, rec.wait()), autoReq("s", "rm -rf build"), nil, autoPats)
	if starts, answers := rec.get(); starts != 0 || len(answers) != 0 {
		t.Fatal(starts, answers)
	}
}

// ownerNow sets the owner words function of g. The function reads the id from newest.
func ownerNow(g *Gate, newest *int64) {
	g.OwnerWords = func(context.Context, string) ([]string, int64, error) { return []string{"clean up"}, *newest, nil }
}

// "Yes, run both" answers two blocked actions, so each check until the next owner message gets
// the two actions. A stop and a check of a subagent do not remove them.
func TestAutoBlockedActionsStayForOneOwnerMessage(t *testing.T) {
	c := &fakeChecker{reason: "not asked"}
	g := autoGate(t, c)
	newest := int64(1)
	ownerNow(g, &newest)
	blockN(t, g, nil, "s", "a", 2)
	want := []string{"rm -rf a0", "rm -rf a1"}

	newest = 2
	cctx, cancel := context.WithCancel(ctx)
	c.hook = func(context.Context, AutoInput) { cancel() }
	_ = g.autoCheck(cctx, autoReq("s", "rm -rf stop"), nil, autoPats)
	c.hook = nil
	c.set(true, "fine")
	child := autoReq("c1", "rm -rf a0")
	child.Kind, child.RootSessionID = "subagent", "s"
	for i, req := range []ApprovalRequest{child, autoReq("s", "rm -rf a0"), autoReq("s", "rm -rf a1")} {
		if err := g.autoCheck(ctx, req, nil, autoPats); err != nil {
			t.Fatal(i, err)
		}
	}
	if c.calls() != 6 {
		t.Fatal("an action of the period before is not a repeat:", c.calls())
	}
	for i := 2; i < 6; i++ {
		if got := c.input(i).Blocked; !slices.Equal(got, want) {
			t.Fatalf("call %d: %v", i, got)
		}
	}
	// A new block comes after the older actions. The same command is in the input one time.
	c.set(false, "not asked")
	_ = g.autoCheck(ctx, autoReq("s", "rm -rf a0"), nil, autoPats)
	_ = g.autoCheck(ctx, autoReq("s", "rm -rf b"), nil, autoPats)
	if got := c.input(7).Blocked; !slices.Equal(got, []string{"rm -rf a1", "rm -rf a0"}) {
		t.Fatal(got)
	}
	// The next owner message removes the actions of the first period.
	newest = 3
	_ = g.autoCheck(ctx, autoReq("s", "rm -rf d"), nil, autoPats)
	if got := c.input(8).Blocked; !slices.Equal(got, []string{"rm -rf a0", "rm -rf b"}) {
		t.Fatal(got)
	}
}

// The words of the owner arrive while a check call runs. The late block belongs to the old
// message: it blocks its command, and it does not count and is no repeat.
func TestAutoLateBlockChangesNoState(t *testing.T) {
	c := &fakeChecker{reason: "not asked"}
	g := autoGate(t, c)
	newest := int64(1)
	ownerNow(g, &newest)
	p := &countingPrompter{answer: ScopeOnce}
	c.hook = func(context.Context, AutoInput) {
		c.hook = nil
		newest = 2
		blockN(t, g, p, "s", "new", 2)
	}
	reason := blockedReason(t, g.autoCheck(ctx, autoReq("s", "rm -rf late"), p, autoPats))
	if reason != "BLOCKED by auto mode: not asked"+autoBlockTail {
		t.Fatal(reason)
	}
	// The command is a third block of the new message, not a repeat and not a card.
	if err := g.autoCheck(ctx, autoReq("s", "rm -rf late"), p, autoPats); err == nil || c.calls() != 4 || p.n != 0 {
		t.Fatal(err, c.calls(), p.n)
	}
}

func TestAutoLateBlockAtTheNewLimitIsNoCard(t *testing.T) {
	c := &fakeChecker{reason: "not asked"}
	g := autoGate(t, c)
	newest := int64(1)
	ownerNow(g, &newest)
	p := &countingPrompter{answer: ScopeOnce}
	c.hook = func(context.Context, AutoInput) {
		c.hook = nil
		newest = 2
		blockN(t, g, p, "s", "new", 3)
	}
	if err := g.autoCheck(ctx, autoReq("s", "rm -rf late"), p, autoPats); err == nil || p.n != 0 {
		t.Fatal(err, p.n)
	}
}

func TestAutoLateAllowKeepsTheBlocksInARow(t *testing.T) {
	c := &fakeChecker{allow: true, reason: "fine"}
	g := autoGate(t, c)
	newest := int64(1)
	ownerNow(g, &newest)
	p := &countingPrompter{answer: ScopeOnce}
	c.hook = func(context.Context, AutoInput) {
		c.hook = nil
		newest = 2
		c.set(false, "not asked")
		blockN(t, g, p, "s", "new", 3)
	}
	if err := g.autoCheck(ctx, autoReq("s", "rm -rf late"), p, autoPats); err != nil {
		t.Fatal(err)
	}
	if err := g.autoCheck(ctx, autoReq("s", "rm -rf fourth"), p, autoPats); err != nil || p.n != 1 {
		t.Fatal("the fourth block of the new message is a card", err, p.n)
	}
}

// hookPrompter runs hook before it answers.
type hookPrompter struct {
	countingPrompter
	hook func()
}

func (p *hookPrompter) PromptApproval(ctx context.Context, req ApprovalRequest) (Scope, error) {
	p.hook()
	return p.countingPrompter.PromptApproval(ctx, req)
}

// The owner writes a new message while the card of the limit is open. A Deny of that card does
// not stop the checks of the new message.
func TestAutoLateDenyDoesNotLatch(t *testing.T) {
	c := &fakeChecker{reason: "not asked"}
	g := autoGate(t, c)
	newest := int64(1)
	ownerNow(g, &newest)
	blockN(t, g, nil, "s", "a", 3)
	p := &hookPrompter{hook: func() {
		newest = 2
		c.set(true, "fine")
		if err := g.autoCheck(ctx, autoReq("s", "rm -rf new"), nil, autoPats); err != nil {
			t.Error(err)
		}
	}}
	p.answer = ScopeDeny
	if err := g.autoCheck(ctx, autoReq("s", "rm -rf card"), p, autoPats); err == nil {
		t.Fatal("a denied card must block")
	}
	if err := g.autoCheck(ctx, autoReq("s", "rm -rf next"), nil, autoPats); err != nil {
		t.Fatal(err)
	}
}

// The newest id can go down, for example after a session loses its steers. The blocks still
// count, so the limit still works.
func TestAutoLowerIDStillCounts(t *testing.T) {
	c := &fakeChecker{reason: "not asked"}
	g := autoGate(t, c)
	newest := int64(9)
	ownerNow(g, &newest)
	p := &countingPrompter{answer: ScopeOnce}
	blockN(t, g, p, "s", "a", 1)
	newest = 5
	blockN(t, g, p, "s", "b", 2)
	if err := g.autoCheck(ctx, autoReq("s", "rm -rf fourth"), p, autoPats); err != nil || p.n != 1 {
		t.Fatal(err, p.n)
	}
}

// A command above the length limit gets the same steps before the length test as each other one.
func TestAutoTooLongAfterRepeatAndLatch(t *testing.T) {
	c := &fakeChecker{reason: "not asked"}
	g := autoGate(t, c)
	g.SmartScriptMaxChars = 12
	newest := int64(1)
	ownerNow(g, &newest)
	p := &countingPrompter{answer: ScopeDeny}
	long := autoReq("s", "rm -rf a-long-name")
	// Four times the same command is one block and three repeats: no card.
	for range 4 {
		if got := blockedReason(t, g.autoCheck(ctx, long, p, autoPats)); !strings.Contains(got, "too long for the check") {
			t.Fatal(got)
		}
	}
	if p.n != 0 {
		t.Fatal("a repeat does not count", p.n)
	}
	blockN(t, g, p, "s", "b", 2)
	// A child at the limit gets the limit reason.
	child := autoReq("c1", "rm -rf another-long-name")
	child.Kind, child.RootSessionID = "subagent", "s"
	if got := blockedReason(t, g.autoCheck(ctx, child, p, autoPats)); !strings.Contains(got, autoLimitReason) {
		t.Fatal(got)
	}
	_ = g.autoCheck(ctx, autoReq("s", "rm -rf c"), p, autoPats) // the card, with a Deny
	if got := blockedReason(t, g.autoCheck(ctx, autoReq("s", "rm -rf third-long-name"), p, autoPats)); !strings.Contains(got, autoLatchedReason) || p.n != 1 {
		t.Fatal(got, p.n)
	}
	// A new owner message resets the state also when the first command is too long.
	newest = 2
	if got := blockedReason(t, g.autoCheck(ctx, autoReq("s", "rm -rf third-long-name"), p, autoPats)); !strings.Contains(got, "too long for the check") || p.n != 1 {
		t.Fatal(got, p.n)
	}
}

// A failed read of the owner words still applies the repeat, the latch, and the child limit.
func TestAutoOwnerWordsErrorKeepsTheSteps(t *testing.T) {
	c := &fakeChecker{reason: "not asked"}
	g := autoGate(t, c)
	fail := false
	g.OwnerWords = func(context.Context, string) ([]string, int64, error) {
		if fail {
			return nil, 0, errors.New("database is locked")
		}
		return []string{"clean up"}, 1, nil
	}
	p := &countingPrompter{answer: ScopeDeny}
	blockN(t, g, p, "s", "a", 2)
	fail = true
	for range 3 {
		if got := blockedReason(t, g.autoCheck(ctx, autoReq("s", "rm -rf a0"), p, autoPats)); !strings.Contains(got, "not asked") {
			t.Fatal("a repeat gets the stored block:", got)
		}
	}
	if p.n != 0 {
		t.Fatal(p.n)
	}
	// The third block. It counts, so a child is then at the limit.
	_ = g.autoCheck(ctx, autoReq("s", "rm -rf b"), p, autoPats)
	child := autoReq("c1", "rm -rf c")
	child.Kind, child.RootSessionID = "subagent", "s"
	if got := blockedReason(t, g.autoCheck(ctx, child, p, autoPats)); !strings.Contains(got, autoLimitReason) {
		t.Fatal(got)
	}
	_ = g.autoCheck(ctx, autoReq("s", "rm -rf d"), p, autoPats) // the card, with a Deny
	if got := blockedReason(t, g.autoCheck(ctx, autoReq("s", "rm -rf e"), p, autoPats)); !strings.Contains(got, autoLatchedReason) || p.n != 1 {
		t.Fatal(got, p.n)
	}
}

// A stop during the read of the owner words is a stop, not a block of the check.
func TestAutoStopDuringTheOwnerWords(t *testing.T) {
	directNotices(t)
	c := &fakeChecker{reason: "not asked"}
	g := autoGate(t, c)
	cctx, cancel := context.WithCancel(ctx)
	g.OwnerWords = func(rctx context.Context, _ string) ([]string, int64, error) {
		cancel()
		return nil, 0, rctx.Err()
	}
	p := &noticeRec{}
	reason := blockedReason(t, g.autoCheck(cctx, autoReq("s", "rm -rf build"), p, autoPats))
	if reason != "BLOCKED: the approval request for recursive delete stopped (context canceled). Do NOT retry." {
		t.Fatal(reason)
	}
	if r := autoRow(t, g); r.Decision != DecisionDenied || r.Source != "stopped" || r.Reason != "" {
		t.Fatalf("%+v", r)
	}
	if n := len(p.got()); n != 0 || c.calls() != 0 {
		t.Fatal(n, c.calls())
	}
	g.OwnerWords = nil
	_ = g.autoCheck(ctx, autoReq("s", "rm -rf build"), p, autoPats)
	if c.calls() != 1 || len(c.input(0).Blocked) != 0 {
		t.Fatal("the stop stored a blocked action", c.calls())
	}
}

// A script has no folder of its own in the request, so the check input describes the folder.
func TestAutoCheckScriptFolder(t *testing.T) {
	c := &fakeChecker{allow: true, reason: "fine"}
	g := autoGate(t, c)
	req := autoReq("s", "import shutil; shutil.rmtree('build')")
	req.Tool = "execute_code"
	if err := g.autoCheck(ctx, req, nil, autoPats); err != nil {
		t.Fatal(err)
	}
	if got := c.input(0).Workdir; !strings.Contains(got, "new scratch folder") {
		t.Fatalf("%q", got)
	}
}
