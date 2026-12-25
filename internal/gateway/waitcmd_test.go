package gateway

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// wait sends text as the owner and returns the one reply.
func (r *limitRig) wait(t *testing.T, text string) Reply {
	t.Helper()
	r.cards()
	in := r.owner("k", text)
	in.IsText = true
	r.handle(in)
	got := r.cards()
	if len(got) == 0 {
		t.Fatal("no reply to", text)
	}
	return got[0]
}

func refOf(w sessions.LimitWait) string { return fmt.Sprintf("%d.%s", w.ID, w.Stamp) }

func TestWaitCommandRegistered(t *testing.T) {
	cmd, ok := Commands()["wait"]
	if !ok || !cmd.WhileBusy || cmd.MemberOK || cmd.MemberOwnSession || cmd.Help != "Show or stop the wait for a limit: /wait [cancel | now]" {
		t.Fatalf("%+v", cmd)
	}
}

func TestWaitShow(t *testing.T) {
	r := newLimitRig(t)
	if got := r.wait(t, "/wait"); got.Text != "Nothing waits for a limit." {
		t.Fatal(got.Text)
	}
	w := r.put(t, sessions.LimitWait{ResetAt: r.now.Add(time.Hour), NextAt: r.now.Add(61 * time.Minute)})
	if got := r.wait(t, "/wait"); !strings.HasPrefix(got.Text, "⏸ **Paused: the quota of `primary` is used up**\nI continue this task at ") ||
		!reflect.DeepEqual(got.Buttons, limitButtons(&w)) {
		t.Fatalf("%+v", got)
	}
	w = r.put(t, sessions.LimitWait{State: sessions.LimitStopped, Continues: 3, NextAt: r.now.Add(time.Hour)})
	want := [][]Button{{{Text: "▶ Continue at " + limitwait.ResetText(w.NextAt, r.now), Data: "/wait ok " + refOf(w)}}}
	if got := r.wait(t, "/wait"); !reflect.DeepEqual(got.Buttons, want) {
		t.Fatalf("%+v", got)
	}
	if got := r.wait(t, "/wait maybe"); got.Text != "Use /wait, /wait cancel, or /wait now." {
		t.Fatal(got.Text)
	}
}

func TestWaitCancel(t *testing.T) {
	r := newLimitRig(t)
	for _, arg := range []string{"", " ref"} {
		w := r.put(t, sessions.LimitWait{})
		cmd := "/wait cancel" + strings.Replace(arg, "ref", refOf(w), 1)
		if got := r.wait(t, cmd); got.Text != limitwait.TextCancelled || got.Edit != (arg != "") || r.row(t, "k") != nil {
			t.Fatalf("%q: %+v", cmd, got)
		}
	}
	if got := r.wait(t, "/wait cancel"); got.Text != "Nothing waits for a limit." {
		t.Fatal(got.Text)
	}
}

// A tap on Cancel after the continuation gave its answer changes only the message. A turn that
// runs now goes on.
func TestWaitCancelAfterTheAnswer(t *testing.T) {
	r := newLimitRig(t)
	w := r.put(t, sessions.LimitWait{NextAt: r.now})
	r.tick(t, r.now)
	if r.row(t, "k") != nil {
		t.Fatal("the answer deletes the row")
	}
	r.fp.withGate(t, r.g)
	go r.handle(r.owner("k", "next task"))
	waitFor(t, func() bool { _, ok := r.g.Running("k"); return ok })
	x := &replyRenderer{}
	_ = r.g.Handle(context.Background(), inb("k", "/wait cancel "+refOf(w)), func() Renderer { return x })
	if len(x.replies) != 1 || x.replies[0].Text != "This wait ended." || !x.replies[0].Edit || x.replies[0].Buttons != nil {
		t.Fatalf("%+v", x.replies)
	}
	if rs, ok := r.g.Running("k"); !ok || r.g.stoppedRun(rs) {
		t.Fatal("the running turn must go on")
	}
}

func TestWaitCancelStopsTheContinuation(t *testing.T) {
	r := newLimitRig(t)
	r.fp.withGate(t, r.g)
	w := r.put(t, sessions.LimitWait{NextAt: r.now})
	r.g.ContinueLimits(context.Background(), r.now)
	waitFor(t, func() bool { return r.fp.activeCount() == 1 })
	if !r.g.cancelLimit(context.Background(), "k", refOf(w)) {
		t.Fatal("the row must match")
	}
	if !r.g.Wait(5*time.Second) || r.row(t, "k") != nil {
		t.Fatal("the continuation must stop with no new row")
	}
}

func TestWaitNow(t *testing.T) {
	r := newLimitRig(t)
	reset := r.now.Add(5 * time.Hour)
	r.fp.script = []step{{err: limitErr(reset)}, {err: limitErr(reset)}}
	r.handle(r.owner("k", "build it"))
	r.cards()
	w := r.row(t, "k")
	x := &replyRenderer{}
	_ = r.g.Handle(context.Background(), inb("k", "/wait now "+refOf(*w)), func() Renderer { return x })
	if len(x.replies) != 1 || x.replies[0].Text != "▶ I try now." || !x.replies[0].Edit {
		t.Fatalf("%+v", x.replies)
	}
	if !r.g.Wait(5*time.Second) || requests(r.fp) != 2 {
		t.Fatal("Try now makes a real call:", requests(r.fp))
	}
	next := r.row(t, "k")
	if got := r.cards(); next.Stamp == w.Stamp || len(got) != 1 || !strings.Contains(got[0].Text, "is still used up") {
		t.Fatalf("%+v %+v", next, got)
	}
	if got := r.wait(t, "/wait now "+refOf(*w)); got.Text != "This wait ended." || !got.Edit {
		t.Fatalf("an old stamp: %+v", got)
	}
}

func TestWaitOK(t *testing.T) {
	r := newLimitRig(t)
	old := r.put(t, sessions.LimitWait{State: sessions.LimitStopped, Continues: 3, Tries: 2, Since: r.now.Add(-48 * time.Hour), NextAt: r.now.Add(time.Hour)})
	got := r.wait(t, "/wait ok "+refOf(old))
	w := r.row(t, "k")
	if w.State != sessions.LimitWaiting || w.Continues != 0 || w.Tries != 0 || !w.Since.Equal(r.now) || !w.NextAt.Equal(old.NextAt) ||
		!got.Edit || !reflect.DeepEqual(got.Buttons, limitButtons(w)) || requests(r.fp) != 0 {
		t.Fatalf("%+v %+v", w, got)
	}
	old = r.put(t, sessions.LimitWait{State: sessions.LimitStopped, NextAt: r.now.Add(-48 * time.Hour)})
	r.wait(t, "/wait ok "+refOf(old))
	if !r.g.Wait(5*time.Second) || requests(r.fp) != 1 || r.row(t, "k") != nil {
		t.Fatal("a time that passed starts at once")
	}
}

func TestWaitGoal(t *testing.T) {
	r := newLimitRig(t)
	r.g.Deps.Goals = newGoalManager(t, r.g.Deps.Store, fixedJudge{reply: doneVerdict})
	park := func() {
		setGoal(t, r.g.Deps, r.sess.ID, "ship it")
		if _, err := r.g.Deps.Goals.Update(context.Background(), r.sess.ID, func(st *goals.State, _ bool) error {
			st.WaitForLimit(provider.Limit{Entry: "primary", ResetAt: r.now.Add(time.Hour)}, r.now.Add(61*time.Minute), r.now)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	park()
	if got := r.wait(t, "/wait"); !strings.HasPrefix(got.Text, "⏸ **Goal paused: the quota of `primary` is used up**") || len(got.Buttons) != 2 {
		t.Fatalf("%+v", got)
	}
	r.wait(t, "/wait cancel")
	if st := loadGoal(t, r.g.Deps, r.sess.ID); st.Status != goals.StatusPaused {
		t.Fatalf("%+v", st)
	}
	park()
	r.wait(t, "/wait now")
	if !r.g.Wait(5*time.Second) || requests(r.fp) == 0 {
		t.Fatal("/wait now starts the goal turn")
	}
}

func TestWaitMember(t *testing.T) {
	r := newLimitRig(t)
	r.put(t, sessions.LimitWait{})
	x := &recRenderer{}
	_ = r.g.Handle(context.Background(), member("k", "/wait cancel"), func() Renderer { return x })
	if r.row(t, "k") == nil || len(x.acks) != 1 || x.acks[0] != "⛔ Only the owner can use /wait." {
		t.Fatalf("%q", x.acks)
	}
}

func TestHelpHasWait(t *testing.T) {
	for _, h := range []string{helpTelegram, helpCLI, helpDashboard} {
		if !strings.Contains(h, "/now · run your waiting message now\n/wait · see or stop the wait for a limit\n/goal · ") {
			t.Fatal(h)
		}
	}
	if strings.Contains(helpMember, "/wait") {
		t.Fatal("the member help must not list /wait")
	}
}
