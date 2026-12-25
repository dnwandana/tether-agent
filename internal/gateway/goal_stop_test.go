package gateway

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

func TestStopKeepReplyNamesThePausedGoal(t *testing.T) {
	for _, c := range []struct {
		stopped bool
		waiting int
		paused  bool
		want    string
	}{
		{true, 2, true, stopKeepManyReply + "\n" + GoalPausedLine},
		{true, 1, false, stopKeepOneReply},
		{false, 0, true, GoalPausedLine},
		{false, 0, false, NoTaskReply},
	} {
		cc, out := cmdCtx(t, "k")
		cc.Hooks.StopKeep = func() (bool, int, bool) { return c.stopped, c.waiting, c.paused }
		stopKeep(context.Background(), cc)
		if got := strings.TrimSpace(out.String()); got != c.want {
			t.Errorf("%+v: got %q", c, got)
		}
	}
}

// goalBusyGateway returns a gateway with an active goal on key "k" and a turn that runs
// until the test calls release on the fake provider. The debounce window is short.
func goalBusyGateway(t *testing.T) (*Gateway, *fakeProv, *sessions.Session) {
	t.Helper()
	ctx := context.Background()
	fp := &fakeProv{}
	g := &Gateway{Deps: goalDeps(t, fp, fixedJudge{reply: doneVerdict})}
	fp.withGate(t, g)
	g.debounce = NewDebouncer(time.Millisecond, 10*time.Millisecond)
	sess, err := g.Deps.Store.ActiveOrCreate(ctx, "k", sessions.Session{Source: "telegram", ChatID: "1", Kind: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	setGoal(t, g.Deps, sess.ID, "ship it")
	done := make(chan struct{})
	go func() { _ = g.Handle(ctx, inb("k", "first"), (&recFactory{}).new); close(done) }()
	waitFor(t, func() bool { return len(fp.lastUserTexts()) == 1 })
	t.Cleanup(func() {
		if rs, ok := g.Running("k"); ok {
			rs.Cancel()
		}
		fp.openGate()
		<-done
		g.Wait(5 * time.Second)
	})
	return g, fp, sess
}

// command runs text on key "k" of g and returns the renderer of the reply.
func command(g *Gateway, text string) *replyRenderer {
	r := &replyRenderer{}
	_ = g.Handle(context.Background(), inb("k", text), func() Renderer { return r })
	return r
}

func TestGoalStopTexts(t *testing.T) {
	if GoalPausedLine != "⏸ Goal paused. Use /goal resume to continue." ||
		GoalBusyLine != "A goal runs. Send /goal pause first." {
		t.Fatal(GoalPausedLine, GoalBusyLine)
	}
	if ReasonStopped != "stopped by /stop" || ReasonSessionChanged != "the session changed" ||
		ReasonChatEnded != "the chat ended" || ReasonLoop != "the turn crashed the gateway 3 times" {
		t.Fatal(ReasonStopped, ReasonSessionChanged, ReasonChatEnded, ReasonLoop)
	}
}

func TestPauseGoal(t *testing.T) {
	ctx := context.Background()
	d := goalDeps(t, &fakeProv{}, fixedJudge{reply: doneVerdict})
	if ok, err := pauseGoal(ctx, d, "s1", ReasonStopped); ok || err != nil {
		t.Fatal(ok, err)
	}
	before := setGoal(t, d, "s1", "ship it")
	if _, err := d.Goals.Update(ctx, "s1", func(st *goals.State, _ bool) error {
		st.WaitOnPID(os.Getpid(), "build", time.Now())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if ok, err := pauseGoal(ctx, d, "s1", ReasonStopped); !ok || err != nil {
		t.Fatal(ok, err)
	}
	st := loadGoal(t, d, "s1")
	if st.Status != goals.StatusPaused || st.PausedReason == nil || *st.PausedReason != ReasonStopped ||
		st.WaitingOnPID != nil || st.Epoch != before.Epoch+1 {
		t.Fatalf("%+v", st)
	}
	if ok, err := pauseGoal(ctx, d, "s1", ReasonStopped); ok || err != nil {
		t.Fatal("a paused goal does not pause again:", ok, err)
	}
	if ok, err := pauseGoal(ctx, &Deps{}, "s1", ReasonStopped); ok || err != nil {
		t.Fatal("a nil manager pauses nothing:", ok, err)
	}
}

func TestStopPausesTheGoal(t *testing.T) {
	g, _, sess := goalBusyGateway(t)
	r := command(g, "/stop")
	if want := []string{StopReply + "\n" + GoalPausedLine}; !reflect.DeepEqual(r.acks, want) {
		t.Fatalf("got %q, want %q", r.acks, want)
	}
	st := loadGoal(t, g.Deps, sess.ID)
	if st.Status != goals.StatusPaused || *st.PausedReason != ReasonStopped {
		t.Fatalf("%+v", st)
	}
}

func TestStopKeepPausesTheGoalAndKeepsTheQueue(t *testing.T) {
	g, fp, sess := goalBusyGateway(t)
	go func() { _ = g.Handle(context.Background(), media("k"), (&recFactory{}).new) }()
	waitFor(t, func() bool { return g.queueLen("k") == 1 })
	r := command(g, "/stop keep")
	if want := []string{stopKeepOneReply + "\n" + GoalPausedLine}; !reflect.DeepEqual(r.acks, want) {
		t.Fatalf("got %q, want %q", r.acks, want)
	}
	waitFor(t, func() bool { return len(fp.lastUserTexts()) == 2 })
	if st := loadGoal(t, g.Deps, sess.ID); st.Status != goals.StatusPaused || *st.PausedReason != ReasonStopped {
		t.Fatalf("%+v", st)
	}
}

func TestStopOnAnIdleKeyPausesAParkedGoal(t *testing.T) {
	ctx := context.Background()
	g := &Gateway{Deps: goalDeps(t, &fakeProv{}, fixedJudge{reply: doneVerdict})}
	r := command(g, "/stop")
	if want := []string{NoTaskReply}; !reflect.DeepEqual(r.acks, want) {
		t.Fatalf("no goal: got %q", r.acks)
	}
	sess, err := g.Deps.Store.Active(ctx, "k")
	if err != nil || sess == nil {
		t.Fatal(sess, err)
	}
	setGoal(t, g.Deps, sess.ID, "ship it")
	if _, err := g.Deps.Goals.Update(ctx, sess.ID, func(st *goals.State, _ bool) error {
		st.WaitOnPID(os.Getpid(), "build", time.Now())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r = command(g, "/stop")
	if want := []string{GoalPausedLine}; !reflect.DeepEqual(r.acks, want) {
		t.Fatalf("got %q, want %q", r.acks, want)
	}
	if st := loadGoal(t, g.Deps, sess.ID); st.Status != goals.StatusPaused || st.WaitingOnPID != nil {
		t.Fatalf("%+v", st)
	}
	r = command(g, "/stop keep")
	if want := []string{NoTaskReply}; !reflect.DeepEqual(r.acks, want) {
		t.Fatalf("a paused goal does not pause again: %q", r.acks)
	}
}

func TestBusyReplyNamesTheGoal(t *testing.T) {
	g, fp, _ := goalBusyGateway(t)
	r := command(g, "/model")
	want := Reply{
		Text:    fmt.Sprintf(BusyCommandReply, "model") + "\n" + GoalBusyLine,
		Buttons: [][]Button{{{Text: "⏹ Stop the task", Data: "/stop"}}},
	}
	if len(r.replies) != 1 || !reflect.DeepEqual(r.replies[0], want) {
		t.Fatalf("%+v", r.replies)
	}
	command(g, "/goal pause")
	// A pause does not stop the turn, so the turn ends with a release.
	fp.release()
	// The turn ends, and a paused goal starts no continuation, so the key goes free.
	waitFor(t, func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return !g.key("k").busy
	})
	r = command(g, "/model")
	if len(r.replies) != 1 || r.replies[0].Text == want.Text || r.replies[0].Text == fmt.Sprintf(BusyCommandReply, "model") {
		t.Fatalf("/model must work after the pause: %+v", r.replies)
	}
}

func TestGoalStepStopCancelsTheJudge(t *testing.T) {
	ctx := context.Background()
	j := &judgeProv{hold: make(chan struct{}), replies: []string{`{"verdict": "continue", "reason": "not yet"}`}}
	g, fp, f, _ := stepGateway(t, j)
	go func() { _ = g.Handle(ctx, inb("k", "first"), f.new) }()
	waitFor(t, func() bool { return j.count() == 1 })
	_ = g.Handle(ctx, inb("k", "/stop"), f.new)
	waitFor(t, j.wasCanceled)
	if !g.Wait(5 * time.Second) {
		t.Fatal("wait")
	}
	if got := fp.lastUserTexts(); len(got) != 1 {
		t.Fatalf("no continuation must run after /stop: %q", got)
	}
}

// A judge call blocks, and /now arrives. The step ends before the judge returns, and the
// moved message runs. The cancelled step writes nothing and sends no notice.
func TestNowCancelsTheGoalStep(t *testing.T) {
	ctx := context.Background()
	j := &judgeProv{hold: make(chan struct{}), replies: []string{`{"verdict": "continue", "reason": "not yet"}`}}
	g, fp, f, sess := stepGateway(t, j)
	before := loadGoal(t, g.Deps, sess.ID)
	go func() { _ = g.Handle(ctx, inb("k", "first"), f.new) }()
	waitFor(t, func() bool { return j.count() == 1 })
	_ = g.Handle(ctx, inb("k", "owner note"), f.new)
	waitFor(t, func() bool { rs, ok := g.Running("k"); return ok && rs.Steer.Pending() == "owner note" })
	_ = g.Handle(ctx, inb("k", "/now"), f.new)
	waitFor(t, j.wasCanceled)
	// j.hold never closes, so the moved message starts only when /now ends the judge.
	waitFor(t, func() bool { return len(fp.lastUserTexts()) == 2 })
	if !g.Wait(5 * time.Second) {
		t.Fatal("wait")
	}
	// Only the step of "owner note" counts a turn. Its judge gives "done".
	after := loadGoal(t, g.Deps, sess.ID)
	if j.count() != 2 || after.TurnsUsed != before.TurnsUsed+1 {
		t.Fatalf("calls %d, turns %d -> %d", j.count(), before.TurnsUsed, after.TurnsUsed)
	}
	// Also check that no reply and no notice of the renderers of f holds "not yet".
}

// /now arrives after the skip check of goalStep and before rs.StepCancel is set. The judge
// of that step does not run, so the moved message starts at once.
func TestNowBeforeStepCancelSkipsTheJudge(t *testing.T) {
	ctx := context.Background()
	j := &judgeProv{hold: make(chan struct{})}
	g, fp, f, _ := stepGateway(t, j)
	var once sync.Once
	beforeStepCancel = func() {
		once.Do(func() {
			_ = g.Handle(ctx, inb("k", "owner note"), f.new)
			_ = g.Handle(ctx, inb("k", "/now"), f.new)
		})
	}
	t.Cleanup(func() { beforeStepCancel = nil })
	go func() { _ = g.Handle(ctx, inb("k", "first"), f.new) }()
	// A judge call of the step of "first" would block on j.hold, and "owner note" would wait.
	waitFor(t, func() bool { return len(fp.lastUserTexts()) == 2 })
	close(j.hold)
	if !g.Wait(5 * time.Second) {
		t.Fatal("wait")
	}
	if j.count() != 1 {
		t.Fatalf("judge calls %d, want 1 (only the step of owner note)", j.count())
	}
}
