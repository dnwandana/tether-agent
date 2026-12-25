package gateway

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/tools"
)

func TestWakeAfterALimit(t *testing.T) {
	m, st, _ := newWakeRig(t)
	facts := tools.OutsideFacts{Sources: []string{"web_fetch"}}
	sid, s := parkGoal(t, m, st, func(s *goals.State) {
		s.LimitOutside, s.LimitUser = &facts, "7"
		s.WaitForLimit(provider.Limit{Entry: "opencode-go"}, time.Now().Add(50*time.Millisecond), time.Now())
	})
	rec := &fireRec{}
	w := &GoalWaker{Goals: m, Fire: rec.fire}
	t.Cleanup(w.Stop)
	w.Arm("k1", sid, s)
	waitFor(t, func() bool { return len(rec.list()) == 1 })
	if c := rec.list()[0]; c.LineKind != goals.LineLimit || !c.Limit || c.User != "7" || !reflect.DeepEqual(c.Outside, facts) || c.Epoch != s.Epoch {
		t.Fatalf("%+v", c)
	}
	waitFor(t, func() bool { return wakeState(t, m, sid).WaitingUntil == 0 })
	if got := wakeState(t, m, sid); got.LimitEntry != "opencode-go" || got.LimitOutside == nil {
		t.Fatalf("the goal turn needs the limit fields: %+v", got)
	}
}

func TestGoalLimitTurnInTheQueue(t *testing.T) {
	ctx := context.Background()
	g, _, _ := goalGateway(t, 0)
	sess, st := activeGoal(t, g, "k1")
	g.mu.Lock()
	g.key("k1").busy = true
	g.mu.Unlock()
	c := goalCont(sess, st)
	c.LineKind, c.Limit, c.Outside = goals.LineLimit, true, tools.OutsideFacts{Sources: []string{"web_fetch"}}
	check := func(byOwner bool) {
		t.Helper()
		q := queuedGoalTurns(g, "k1")
		if len(q) != 1 || q[0].goalLine != "" || q[0].limit == nil || q[0].limit.line != limitwait.LineAvailable ||
			q[0].limit.byOwner != byOwner || q[0].limit.waitID != 0 || !reflect.DeepEqual(q[0].limit.outside, c.Outside) {
			t.Fatalf("%+v", q)
		}
		if v := g.Queue("k1"); len(v) != 1 || v[0] != (QueueItem{Kind: "goal", Preview: limitwait.LineAvailable}) {
			t.Fatalf("%+v", v)
		}
	}
	if err := g.enqueueGoal(ctx, "k1", c); err != nil {
		t.Fatal(err)
	}
	check(false)
	g.startGoalTurn(ctx, inb("k1", ""), (&recFactory{}).new, c)
	check(true)
	// Another continuation keeps its goal line.
	g.startGoalTurn(ctx, inb("k1", ""), (&recFactory{}).new, goalCont(sess, st))
	if q := queuedGoalTurns(g, "k1"); len(q) != 1 || q[0].limit != nil || q[0].goalLine == "" {
		t.Fatalf("%+v", q)
	}
}

func TestGoalUnwaitAfterALimit(t *testing.T) {
	c, rec := goalCtx(t, false)
	setGoal(t, c.Deps, c.Session.ID, "ship it")
	if _, err := c.Deps.Goals.Update(context.Background(), c.Session.ID, func(st *goals.State, _ bool) error {
		st.WaitForLimit(provider.Limit{Entry: "opencode-go"}, time.Now().Add(72*time.Hour), time.Now())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	run(t, c, "/goal unwait")
	st := loadGoal(t, c.Deps, c.Session.ID)
	if len(rec.starts) != 1 || rec.starts[0].LineKind != goals.LineLimit || !rec.starts[0].Limit || st.WaitingUntil != 0 || st.LimitEntry != "opencode-go" {
		t.Fatalf("%+v %+v", rec.starts, st)
	}
}

func TestGoalTriesAndContinues(t *testing.T) {
	ctx := context.Background()
	prov := &quotaProv{err: goLimit(time.Time{})}
	g, sess := goalLimitGateway(t, prov, &judgeProv{}) // the judge answers done
	f := &replyFactory{}
	_ = g.Handle(ctx, inb("k", "first"), f.new)

	// A wake that gets the limit again is silent.
	wake := func() goals.Continuation {
		st, err := g.Deps.Goals.Update(ctx, sess.ID, func(st *goals.State, _ bool) error { st.ClearWait(); return nil })
		if err != nil {
			t.Fatal(err)
		}
		return goals.Continuation{SessionID: sess.ID, Text: goals.ContinuationPrompt(st, nil), Epoch: st.Epoch, LineKind: goals.LineLimit, Limit: true}
	}
	if err := g.enqueueGoal(ctx, "k", wake()); err != nil {
		t.Fatal(err)
	}
	if !g.Wait(5 * time.Second) {
		t.Fatal("wait")
	}
	st := wakeState(t, g.Deps.Goals, sess.ID)
	if r := f.list[1]; len(r.replies) != 0 || len(r.acks) != 0 || !SilentEnd(r.err) || st.LimitTries != 1 || !st.LimitWaiting() {
		t.Fatalf("%+v %+v", r, st)
	}

	// "Try now" gets an answer also when the limit is still active.
	_ = g.Handle(ctx, inb("k", "/goal unwait"), f.new)
	if !g.Wait(5 * time.Second) {
		t.Fatal("wait")
	}
	var still []Reply
	for i := 2; i < len(f.list); i++ {
		for _, rep := range f.repliesOf(i) {
			if strings.HasPrefix(rep.Text, "⏸ **Paused: the quota of `primary` is still used up**\n") {
				still = append(still, rep)
			}
		}
	}
	if st = wakeState(t, g.Deps.Goals, sess.ID); len(still) != 1 || !reflect.DeepEqual(still[0].Buttons, goalLimitButtons) || st.LimitTries != 2 {
		t.Fatalf("%+v %+v", still, st)
	}

	// The provider works again: the line, the answer, and the verdict.
	prov.set(nil)
	n := len(f.list)
	if err := g.enqueueGoal(ctx, "k", wake()); err != nil {
		t.Fatal(err)
	}
	if !g.Wait(5 * time.Second) {
		t.Fatal("wait")
	}
	st = wakeState(t, g.Deps.Goals, sess.ID)
	if r := f.list[n]; r.final != "ok" || r.err != nil || st.Status != goals.StatusDone || st.LimitEntry != "" {
		t.Fatalf("%+v %+v", r, st)
	}
}
