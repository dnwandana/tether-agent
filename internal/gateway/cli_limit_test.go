package gateway

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

type cliTimer struct {
	d    time.Duration
	fire func()
}

// cliLimit is a CLI with typed lines, a fake timer, and a scripted turn.
type cliLimit struct {
	c      *CLI
	in     *chanReader
	out    *syncBuffer
	timers chan cliTimer
	turns  chan string
	done   chan error
	ints   chan os.Signal
	now    time.Time
}

// newCLILimit starts the CLI. Turn n returns results[n], and then an answer.
func newCLILimit(t *testing.T, max int, results ...cliResult) *cliLimit {
	t.Helper()
	cfg := config.Default()
	cfg.Agent.LimitWaitMaxS = max
	x := &cliLimit{in: &chanReader{res: make(chan lineResult)}, out: &syncBuffer{}, timers: make(chan cliTimer, 64),
		turns: make(chan string, 64), done: make(chan error, 1), ints: make(chan os.Signal), now: time.Now().Truncate(time.Millisecond)}
	setNow(t, x.now)
	x.c = &CLI{In: x.in, Out: x.out, Key: "cli:test", Interrupts: x.ints,
		Deps: &Deps{Cfg: &cfg, Store: sessions.New(openTestDB(t)), Log: slog.New(slog.DiscardHandler)},
		LimitTimer: func(d time.Duration, fire func()) func() {
			x.timers <- cliTimer{d, fire}
			return func() {}
		},
		Turn: func(ctx context.Context, _ *sessions.Session, text string, _ io.Writer) (agent.TurnResult, error) {
			res := cliResult{res: agent.TurnResult{Final: "ok", Streamed: true}}
			if len(results) > 0 {
				res, results = results[0], results[1:]
			}
			x.turns <- text
			if res.block {
				<-ctx.Done()
			}
			return res.res, res.err
		}}
	go func() { x.done <- x.c.Run(context.Background()) }()
	return x
}

type cliResult struct {
	res agent.TurnResult
	err error
	// block makes the turn wait for the end of its context.
	block bool
}

func (x *cliLimit) send(line string) { x.in.res <- lineResult{line: line} }

// end closes the input and returns the output.
func (x *cliLimit) end(t *testing.T) string {
	t.Helper()
	close(x.in.res)
	if err := <-x.done; err != nil {
		t.Fatal(err)
	}
	return x.out.String()
}

func TestCLILimitWakesAtThePrompt(t *testing.T) {
	x := newCLILimit(t, 691200, cliResult{err: limitClassed(time.Now().Truncate(time.Millisecond).Add(2 * time.Hour))})
	x.send("build it")
	<-x.turns
	tm := <-x.timers
	if tm.d < 2*time.Hour || tm.d > 2*time.Hour+2*time.Minute {
		t.Fatal(tm.d)
	}
	tm.fire()
	if got := <-x.turns; got != agent.LimitNote {
		t.Fatal(got)
	}
	x.send("later")
	if got := <-x.turns; got != "later" {
		t.Fatal(got)
	}
	out := x.end(t)
	if !strings.Contains(out, "⏸ Paused: the quota of primary is used up\nI continue this task at ") ||
		strings.Count(out, "Keep this chat open. /wait cancel stops the wait. /wait now tries again.\n") != 1 ||
		strings.Contains(out, "error:") || strings.Contains(out, "The wait ended because the chat closed.") {
		t.Fatalf("%q", out)
	}
}

// A try prints nothing and arms the next timer.
func TestCLILimitTryIsSilent(t *testing.T) {
	limit := cliResult{err: limitClassed(time.Time{})}
	x := newCLILimit(t, 691200, limit, limit)
	x.send("build it")
	<-x.turns
	(<-x.timers).fire()
	<-x.turns
	if tm := <-x.timers; tm.d != 30*time.Minute {
		t.Fatal(tm.d)
	}
	out := x.end(t)
	if strings.Count(out, "used up") != 1 || !strings.HasSuffix(out, "The wait ended because the chat closed. The finished steps stay in the session.\n") {
		t.Fatalf("%q", out)
	}
}

func TestCLILimitTypedMessage(t *testing.T) {
	limit := cliResult{err: limitClassed(time.Time{})}
	x := newCLILimit(t, 691200, limit, limit)
	x.send("build it")
	<-x.turns
	old := <-x.timers
	x.send("also this")
	<-x.turns
	<-x.timers
	x.send("again") // an answer ends the wait
	<-x.turns
	old.fire() // an old timer does nothing
	out := x.end(t)
	if !strings.Contains(out, "⏸ Still paused. I read your message at ") || strings.Contains(out, "The wait ended because") || len(x.turns) != 0 {
		t.Fatalf("%q", out)
	}
}

func TestCLILimitThreeTimes(t *testing.T) {
	again := cliResult{res: agent.TurnResult{Streamed: true}, err: limitClassed(time.Now().Add(time.Hour))}
	x := newCLILimit(t, 691200, again, again, again, again)
	x.send("build it")
	<-x.turns
	for range 3 {
		(<-x.timers).fire()
		<-x.turns
	}
	out := x.end(t)
	if !strings.Contains(out, "I continued this task 3 times, so I stop here.") || len(x.timers) != 0 {
		t.Fatalf("%q", out)
	}
}

func TestCLILimitLateWake(t *testing.T) {
	x := newCLILimit(t, 691200, cliResult{err: limitClassed(time.Now().Add(time.Hour))})
	x.send("build it")
	<-x.turns
	tm := <-x.timers
	x.send("") // the loop is at the prompt
	setNow(t, x.now.Add(26*time.Hour))
	tm.fire()
	waitFor(t, func() bool { return strings.Contains(x.out.String(), "⏸ A paused task waits for you") })
	x.end(t)
	if len(x.turns) != 0 {
		t.Fatal("a late wake asks first")
	}
}

func TestCLILimitNewAndOff(t *testing.T) {
	limit := cliResult{err: limitClassed(time.Now().Add(time.Hour))}
	x := newCLILimit(t, 691200, limit)
	x.send("build it")
	<-x.turns
	tm := <-x.timers
	x.send("/new")
	x.send("")
	tm.fire()
	if out := x.end(t); len(x.turns) != 0 || strings.Contains(out, "The wait ended because") {
		t.Fatalf("%q", out)
	}
	x = newCLILimit(t, 0, limit)
	x.send("build it")
	<-x.turns
	if out := x.end(t); !strings.Contains(out, "⚠️ The quota of `primary` is used up. It resets at ") || len(x.timers) != 0 {
		t.Fatalf("%q", out)
	}
}

// AgentTurn makes a real call in a skip, prints the line before the text, and adds one note.
func TestCLILimitAgentTurn(t *testing.T) {
	fp := &fakeProv{script: []step{{err: limitErr(time.Now().Add(time.Hour))}}}
	timers := make(chan cliTimer, 4)
	in, out := &chanReader{res: make(chan lineResult)}, &syncBuffer{}
	c := &CLI{In: in, Out: out, Key: "cli:test", Deps: testDeps(t, fp), Interrupts: make(chan os.Signal),
		LimitTimer: func(d time.Duration, fire func()) func() { timers <- cliTimer{d, fire}; return func() {} }}
	done := make(chan error, 1)
	go func() { done <- c.Run(context.Background()) }()
	in.res <- lineResult{line: "build it"}
	(<-timers).fire()
	waitFor(t, func() bool { return strings.Contains(out.String(), "ok") })
	close(in.res)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if i := strings.Index(got, limitwait.LineAvailable); i < 0 || i > strings.LastIndex(got, "ok") || requests(fp) != 2 {
		t.Fatalf("%d %q", requests(fp), got)
	}
	if texts := fp.lastUserTexts(); texts[1] != agent.LimitNote {
		t.Fatalf("%q", texts)
	}
}

func TestCLIWaitCommand(t *testing.T) {
	limit := cliResult{err: limitClassed(time.Now().Add(time.Hour))}
	x := newCLILimit(t, 691200, limit, limit)
	x.send("/wait")
	x.send("build it")
	<-x.turns
	<-x.timers
	x.send("/wait")
	x.send("/wait now")
	if got := <-x.turns; got != agent.LimitNote {
		t.Fatal(got)
	}
	tm := <-x.timers
	x.send("/wait cancel 1.abcd")
	x.send("/wait cancel")
	x.send("")
	tm.fire()
	out := x.end(t)
	pos := 0
	for _, want := range []string{
		"Nothing waits for a limit.\n",
		"⏸ Paused: the quota of primary is used up\n", // the card
		"⏸ Paused: the quota of primary is used up\n", // /wait
		"Keep this chat open. /wait cancel stops the wait. /wait now tries again.\n",
		"▶ I try now.\n",
		"⏸ Paused: the quota of primary is still used up\n",
		"This wait ended.\n",
		"⏹ The wait is cancelled\n",
	} {
		i := strings.Index(out[pos:], want)
		if i < 0 {
			t.Fatalf("no %q after %d in %q", want, pos, out)
		}
		pos += i + len(want)
	}
	if len(x.turns) != 0 || strings.Contains(out, "The wait ended because") {
		t.Fatalf("%q", out)
	}
}

func TestCLIStopEndsTheWait(t *testing.T) {
	for _, cmd := range []string{"/stop", "/stop keep"} {
		x := newCLILimit(t, 691200, cliResult{err: limitClassed(time.Now().Add(time.Hour))})
		x.send("build it")
		<-x.turns
		tm := <-x.timers
		x.send(cmd)
		x.send("")
		tm.fire()
		out := x.end(t)
		if strings.Count(out, "⏹ The wait is cancelled\n") != 1 || strings.Contains(out, "No task") || len(x.turns) != 0 {
			t.Fatalf("%s: %q", cmd, out)
		}
	}
}

// A Ctrl-C that stops a continuation ends the wait, after a timer and after /wait now.
func TestCLIWaitEndsAtCtrlC(t *testing.T) {
	for _, byOwner := range []bool{false, true} {
		x := newCLILimit(t, 691200, cliResult{err: limitClassed(time.Now().Add(time.Hour))},
			cliResult{err: context.Canceled, block: true})
		x.send("build it")
		<-x.turns
		tm := <-x.timers
		if byOwner {
			x.send("/wait now")
		} else {
			tm.fire()
		}
		<-x.turns
		x.ints <- os.Interrupt
		x.send("/wait")
		out := x.end(t)
		if !strings.Contains(out, StoppedReply) || !strings.Contains(out, "Nothing waits for a limit.\n") ||
			strings.Contains(out, "The wait ended because") {
			t.Fatalf("%v: %q", byOwner, out)
		}
	}
}

// /wait now continues a wait that stopped after 3 times.
func TestCLIWaitNowAfterThreeTimes(t *testing.T) {
	again := cliResult{res: agent.TurnResult{Streamed: true}, err: limitClassed(time.Now().Add(time.Hour))}
	x := newCLILimit(t, 691200, again, again, again, again)
	x.send("build it")
	<-x.turns
	for range 3 {
		(<-x.timers).fire()
		<-x.turns
	}
	x.send("/wait now")
	if got := <-x.turns; got != agent.LimitNote {
		t.Fatal(got)
	}
	if out := x.end(t); strings.Contains(out, "The wait ended because") {
		t.Fatalf("an answer ends the wait: %q", out)
	}
}

// "/wait ok" after three times waits for the planned time.
func TestCLIWaitOKKeepsThePlannedTime(t *testing.T) {
	again := cliResult{res: agent.TurnResult{Streamed: true}, err: limitClassed(time.Now().Add(time.Hour))}
	x := newCLILimit(t, 691200, again, again, again, again)
	x.send("build it")
	<-x.turns
	for range 3 {
		(<-x.timers).fire()
		<-x.turns
	}
	x.send("/wait ok")
	tm := <-x.timers
	if tm.d < 50*time.Minute || len(x.turns) != 0 {
		t.Fatal(tm.d, len(x.turns))
	}
	tm.fire()
	if got := <-x.turns; got != agent.LimitNote {
		t.Fatal(got)
	}
	x.end(t)
}

// The goal turn after a limit wait starts silently and makes a real call. Its line comes at the
// first good stream event.
func TestCLIGoalLimitWake(t *testing.T) {
	ctx := context.Background()
	fp := &fakeProv{}
	d := testDeps(t, fp)
	d.Goals = newGoalManager(t, d.Store, fixedJudge{reply: doneVerdict})
	in, out := &chanReader{res: make(chan lineResult)}, &syncBuffer{}
	c := &CLI{In: in, Out: out, Key: "cli:test", Deps: d, Interrupts: make(chan os.Signal)}
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	in.res <- lineResult{line: ""} // the start check of the goals is over
	setCLIGoal(t, d, "cli:test", "ship it", nil)
	sess, err := d.Store.Active(ctx, "cli:test")
	if err != nil {
		t.Fatal(err)
	}
	st := loadGoal(t, d, sess.ID)
	gc := goals.Continuation{SessionID: sess.ID, Text: "CONTINUE", Epoch: st.Epoch, LineKind: goals.LineLimit, Limit: true}
	if cliGoalLine(gc) != "" {
		t.Fatal("no line before the first good stream event")
	}
	if err := c.GoalWaker().Fire(ctx, "cli:test", sess.ID, gc); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return strings.Contains(out.String(), "Goal achieved") })
	close(in.res)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := out.String(); strings.Count(got, limitwait.LineAvailable) != 1 || strings.Index(got, limitwait.LineAvailable) > strings.Index(got, "ok") {
		t.Fatalf("%q", got)
	}
}

// A message that gets the limit while a goal waits makes a real call and prints the next time.
func TestCLIMessageDuringAGoalWait(t *testing.T) {
	ctx := context.Background()
	prov := &quotaProv{err: goLimit(time.Now().Add(time.Hour))}
	g, sess := goalLimitGateway(t, prov, &judgeProv{})
	d := g.Deps
	in, out := &chanReader{res: make(chan lineResult)}, &syncBuffer{}
	c := &CLI{In: in, Out: out, Key: "k", Deps: d, Interrupts: make(chan os.Signal)}
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	in.res <- lineResult{line: ""} // the start check of the goals is over
	if _, err := d.Goals.Update(ctx, sess.ID, func(st *goals.State, _ bool) error {
		st.Status = goals.StatusActive
		st.WaitForLimit(provider.Limit{Entry: "primary"}, time.Now().Add(time.Hour), time.Now())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	in.res <- lineResult{line: "hello"}
	in.res <- lineResult{line: ""}
	close(in.res)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	reqs := prov.requests()
	if len(reqs) != 1 || !reqs[0].Force || !strings.Contains(out.String(), "⏸ Still paused. I read your message at ") {
		t.Fatalf("%d %q", len(reqs), out.String())
	}
}

// The answer of a goal turn makes a waiting task due, and it keeps a stopped one.
func TestCLIGoalAnswerKeepsTheChatWait(t *testing.T) {
	ctx := context.Background()
	d := testDeps(t, &fakeProv{})
	now := time.Now().Truncate(time.Millisecond)
	setNow(t, now)
	sess := &sessions.Session{ID: "s"}
	for _, state := range []string{sessions.LimitWaiting, sessions.LimitStopped} {
		next := now.Add(time.Hour)
		c := &CLI{Deps: d, Out: io.Discard, LimitTimer: func(time.Duration, func()) func() { return func() {} }}
		c.armLimit(sessions.LimitWait{SessionID: "s", State: state, NextAt: next})
		c.limitAfter(ctx, sess, nil, true, agent.TurnResult{Streamed: true}, nil, goals.StepResult{Ran: true})
		if state == sessions.LimitWaiting {
			next = now
		}
		if c.wait == nil || c.wait.row.State != state || !c.wait.row.NextAt.Equal(next) {
			t.Fatalf("%s: %+v", state, c.wait)
		}
		// The answer to a typed message ends the wait.
		c.limitAfter(ctx, sess, nil, false, agent.TurnResult{Streamed: true}, nil, goals.StepResult{})
		if c.wait != nil {
			t.Fatal("the message of the owner ends the wait")
		}
	}
}

func TestCLINoCreditHasNoMarkdown(t *testing.T) {
	x := newCLILimit(t, 691200, cliResult{err: &provider.ClassedError{Entry: "primary", Class: provider.ClassNoCredit,
		Err: &provider.HTTPStatusError{Code: 402}}})
	x.send("build it")
	<-x.turns
	if out := x.end(t); !strings.Contains(out, "⚠️ The account of primary has no credit\n") || strings.Contains(out, "**") {
		t.Fatalf("%q", out)
	}
}
