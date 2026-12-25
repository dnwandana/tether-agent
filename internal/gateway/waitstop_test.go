package gateway

import (
	"context"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

func TestStopCancelsTheWait(t *testing.T) {
	for _, cmd := range []string{"/stop", "/stop keep"} {
		for _, state := range []string{sessions.LimitWaiting, sessions.LimitStopped} {
			r := newLimitRig(t)
			r.put(t, sessions.LimitWait{State: state})
			x := r.handle(r.command(cmd))
			if r.row(t, "k") != nil || len(x.acks) != 1 || x.acks[0] != "⏹ **The wait is cancelled**\nThe finished steps stay in the chat. Send a message to continue." {
				t.Fatalf("%s %s: %q", cmd, state, x.acks)
			}
			if x := r.handle(r.command(cmd)); len(x.acks) != 1 || x.acks[0] != NoTaskReply {
				t.Fatalf("%s with no wait: %q", cmd, x.acks)
			}
		}
	}
}

// command is a typed command of the owner on key "k".
func (r *limitRig) command(text string) Inbound {
	in := r.owner("k", text)
	in.IsText = true
	return in
}

// /stop during the continuation stops it, and its limitStep writes no row.
func TestStopDuringTheContinuation(t *testing.T) {
	for _, cmd := range []string{"/stop", "/stop keep"} {
		r := newLimitRig(t)
		r.fp.withGate(t, r.g)
		r.put(t, sessions.LimitWait{NextAt: r.now})
		r.g.ContinueLimits(context.Background(), r.now)
		waitFor(t, func() bool { return r.fp.activeCount() == 1 })
		x := r.handle(r.command(cmd))
		if !r.g.Wait(5 * time.Second) {
			t.Fatal("wait")
		}
		if r.row(t, "k") != nil || len(x.acks) != 1 || x.acks[0] != StopReply {
			t.Fatalf("%s: %+v %q", cmd, r.row(t, "k"), x.acks)
		}
	}
}

// A queued continuation behind another turn does not start after /stop keep.
func TestStopKeepDropsAQueuedContinuation(t *testing.T) {
	r := newLimitRig(t)
	r.fp.withGate(t, r.g)
	go r.handle(r.owner("k", "first"))
	waitFor(t, func() bool { return r.fp.activeCount() == 1 })
	w := r.put(t, sessions.LimitWait{NextAt: r.now})
	if ok, err := r.g.startLimit(context.Background(), w, true); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if n := r.g.queueLen("k"); n != 1 {
		t.Fatal(n)
	}
	x := &recRenderer{}
	_ = r.g.Handle(context.Background(), r.command("/stop keep"), func() Renderer { return x })
	if len(x.acks) != 1 || x.acks[0] != StopReply {
		t.Fatalf("the continuation does not count as a waiting message: %q", x.acks)
	}
	if !r.g.Wait(5*time.Second) || r.row(t, "k") != nil || requests(r.fp) != 1 {
		t.Fatal(r.row(t, "k"), requests(r.fp))
	}
}

func TestNewEndsTheWait(t *testing.T) {
	for _, cmd := range []string{"/new", "/reset"} {
		r := newLimitRig(t)
		w := r.put(t, sessions.LimitWait{NextAt: r.now})
		r.handle(r.command(cmd))
		if r.row(t, "k") != nil {
			t.Fatal(cmd)
		}
		if got := r.wait(t, "/wait now "+refOf(w)); got.Text != "This wait ended." {
			t.Fatal(got.Text)
		}
		r.tick(t, r.now)
		if requests(r.fp) != 0 {
			t.Fatal("no continuation after", cmd)
		}
	}
}

func TestStopPausesTheGoalAndCancelsTheWait(t *testing.T) {
	r := newLimitRig(t)
	r.g.Deps.Goals = newGoalManager(t, r.g.Deps.Store, fixedJudge{reply: doneVerdict})
	setGoal(t, r.g.Deps, r.sess.ID, "ship it")
	r.put(t, sessions.LimitWait{})
	if x := r.handle(r.command("/stop")); len(x.acks) != 1 || x.acks[0] != limitwait.TextCancelled+"\n"+GoalPausedLine {
		t.Fatalf("%q", x.acks)
	}
}

// The end of a wait halts a stopped continuation again, and the mark of /stop stays.
func TestSecondHaltKeepsTheStopMark(t *testing.T) {
	r := newLimitRig(t)
	p := &pendingTurn{kind: turnLimit}
	r.g.mu.Lock()
	defer r.g.mu.Unlock()
	ks := r.g.key("k")
	ks.claim(p)
	// The returned effects do not run, because the test reads only the mark.
	r.g.haltLocked(ks, "k", queueDrop, nil)
	r.g.haltLocked(ks, "k", queueKeep, nil)
	if p.stop != stopDropped {
		t.Fatal(p.stop)
	}
}
