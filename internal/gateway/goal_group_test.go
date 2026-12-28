package gateway

import (
	"context"
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

const (
	fullCause    = "POST http://10.0.0.4/v1: BODY-MARK: HTTP 400"
	groupChatKey = "telegram:group:-100"
)

// The goal line of a queued turn shows the short text in a group, and the full text in a
// private chat.
func TestGoalLineInAGroup(t *testing.T) {
	for key, want := range map[string]string{
		groupChatKey:    "↻ Goal 1/20: judge error: HTTP 400",
		"telegram:dm:1": "↻ Goal 1/20: judge error: " + fullCause,
	} {
		g, _, _ := goalGateway(t, 0)
		sess, st := activeGoal(t, g, key)
		c := goalCont(sess, st)
		c.Reason, c.ShortReason = "judge error: "+fullCause, "judge error: HTTP 400"
		g.mu.Lock()
		ks := g.key(key)
		ks.busy = true
		p := g.goalTurnLocked(ks, &pendingTurn{in: inb(key, "x")}, c)
		g.mu.Unlock()
		if p.goalLine != want {
			t.Errorf("%s: the step gives %q, want %q", key, p.goalLine, want)
		}
		if err := g.enqueueGoal(context.Background(), key, c); err != nil {
			t.Fatal(err)
		}
		if q := queuedGoalTurns(g, key); len(q) != 1 || q[0].goalLine != want {
			t.Errorf("%s: the queue has %+v, want the line %q", key, q, want)
		}
	}
}

// The notice of a failed goal turn shows the short cause in a group, and the full error in a
// private chat.
func TestGoalNoticeInAGroup(t *testing.T) {
	n := goals.Notice{Kind: goals.NoticeTurnFailed, Err: fullCause, ShortErr: "HTTP 400", StopButtons: true}
	for key, want := range map[string]string{
		groupChatKey:    "HTTP 400",
		"telegram:dm:1": fullCause,
	} {
		g := &Gateway{Deps: testDeps(t, &fakeProv{})}
		rr := &replyRenderer{}
		g.sendGoalNotice(context.Background(), key, &sessions.Session{ID: "s1", Source: "telegram"}, rr, n)
		if len(rr.replies) != 1 || rr.replies[0].Text != "⏸ Goal paused — the last turn failed: "+EscapeMarkdown(want)+"."+goOn {
			t.Errorf("%s: %+v", key, rr.replies)
		}
	}
}

// The replies of /goal and /subgoal show the short text in a group, and the full text in a
// private chat. The stored goal keeps the full text.
func TestGoalStatusInAGroup(t *testing.T) {
	full, short := "the last turn failed: "+fullCause, "the last turn failed: HTTP 400"
	for key, want := range map[string]string{groupChatKey: short, "telegram:dm:1": full} {
		c, rec := goalCtx(t, true)
		c.Key, c.Session = key, nil
		sess, err := c.current(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		setGoal(t, c.Deps, sess.ID, "ship it")
		if _, err := c.Deps.Goals.Update(context.Background(), sess.ID, func(st *goals.State, _ bool) error {
			st.SetStatus(goals.StatusPaused, full)
			st.ShortReason = short
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		line := "⏸ Goal (paused, 0/20 turns — " + EscapeMarkdown(want) + "): ship it"
		for _, cmd := range []string{"/goal", "/goal status", "/goal show", "/subgoal"} {
			run(t, c, cmd)
			if got := rec.lastText(t); !strings.HasPrefix(got, line) {
				t.Errorf("%s %s: got %q, want the line %q", key, cmd, got, line)
			}
		}
		if st := loadGoal(t, c.Deps, sess.ID); *st.PausedReason != full {
			t.Errorf("the stored reason changed: %q", *st.PausedReason)
		}
	}
}
