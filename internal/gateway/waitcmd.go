package gateway

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// waitUsage is the reply to /wait with an argument that it does not know.
const waitUsage = "Use /wait, /wait cancel, or /wait now."

func init() {
	Register(Command{Name: "wait", Help: "Show or stop the wait for a limit: /wait [cancel | now]", Run: cmdWait, WhileBusy: true})
}

// cmdWait shows, cancels, or starts the limit wait of the key, or of the goal of the session.
// A button adds a reference of the wait, and its reply replaces the message of the button.
func cmdWait(ctx context.Context, c *CommandCtx, args string) error {
	words := strings.Fields(args)
	var verb, ref string
	if len(words) > 0 {
		verb = words[0]
	}
	if len(words) > 1 {
		ref = words[1]
	}
	if len(words) > 2 || !slices.Contains([]string{"", "cancel", "now", "ok"}, verb) {
		c.send(Reply{Text: waitUsage})
		return nil
	}
	send := func(rep Reply) {
		rep.Edit = ref != ""
		c.send(rep)
	}
	call := func(hook func(context.Context, string) bool) bool { return hook != nil && hook(ctx, ref) }
	show := func() (Reply, bool) {
		if c.Hooks.WaitShow == nil {
			return Reply{}, false
		}
		return c.Hooks.WaitShow(ctx)
	}
	switch verb {
	case "":
		if rep, ok := show(); ok {
			send(rep)
			return nil
		}
		if rep, ok := goalLimitReply(ctx, c); ok {
			send(rep)
			return nil
		}
	case "cancel":
		if call(c.Hooks.WaitCancel) {
			send(Reply{Text: limitwait.TextCancelled})
			return nil
		}
		if ref == "" {
			if ran, err := goalLimitVerb(ctx, c, goalPause); ran {
				return err
			}
		}
	case "now":
		if call(c.Hooks.WaitNow) {
			send(Reply{Text: limitwait.TextTryNow})
			return nil
		}
		if ref == "" {
			if ran, err := goalLimitVerb(ctx, c, goalUnwait); ran {
				return err
			}
		}
	case "ok":
		if call(c.Hooks.WaitOK) {
			// A continuation that ended at once leaves no wait to show.
			if rep, ok := show(); ok {
				send(rep)
				return nil
			}
		}
	}
	if ref != "" {
		send(Reply{Text: limitwait.TextWaitEnded})
	} else {
		send(Reply{Text: limitwait.TextNothingWaits})
	}
	return nil
}

// goalLimitReply returns the card of a goal that waits for a limit. ok is false for each other goal.
func goalLimitReply(ctx context.Context, c *CommandCtx) (rep Reply, ok bool) {
	if c.Deps.Goals == nil || c.Session == nil {
		return Reply{}, false
	}
	st, found, err := c.Deps.Goals.Load(ctx, c.Session.ID)
	if err != nil {
		c.Deps.logger().Warn("gateway: cannot read the goal for a limit wait", "key", c.Key, "err", err.Error())
		return Reply{}, false
	}
	if !found || !st.LimitWaiting() {
		return Reply{}, false
	}
	// The goal stores each time in Unix seconds, and 0 is a time that is not known.
	at := func(secs float64) time.Time {
		if secs == 0 {
			return time.Time{}
		}
		return time.UnixMilli(int64(secs * 1000))
	}
	rep = FormatNotice(goals.Notice{Kind: goals.NoticeParkedLimit, Limit: limitwait.Info{
		Entry: st.LimitEntry, Busy: st.LimitBusy, ResetAt: at(st.LimitReset), Next: at(st.WaitingUntil),
		End: limitwait.End(at(st.LimitSince), c.Deps.limitWaitMax()), Now: nowFunc(),
	}})
	if !c.interactive() {
		rep.Text += "\n" + limitwait.HintCLIGoal
	}
	return rep, true
}

// goalLimitVerb runs the /goal verb f when the goal of the session waits for a limit. ran is
// false for each other goal.
func goalLimitVerb(ctx context.Context, c *CommandCtx, f goalVerbFunc) (ran bool, err error) {
	if _, ok := goalLimitReply(ctx, c); !ok {
		return false, nil
	}
	// The goal turn that the verb starts waits until the reply is sent.
	held := &heldStarts{start: c.Hooks.StartGoalTurn}
	vc := *c
	vc.Hooks.StartGoalTurn = held.add
	defer held.release()
	rep, err := f(ctx, &vc, c.Session, goals.Command{})
	if err != nil {
		return true, err
	}
	c.send(rep)
	return true, nil
}

// matchLimit returns the row of key that ref names, or nil. An empty ref names the row of the active session.
func (g *Gateway) matchLimit(ctx context.Context, key, ref string) *sessions.LimitWait {
	sess, err := g.Deps.Store.Active(ctx, key)
	var w *sessions.LimitWait
	if err == nil && sess != nil {
		w, err = g.limitRow(ctx, key, sess.ID)
	}
	if err != nil {
		g.logger().Warn("gateway: cannot read the limit wait", "key", key, "err", err.Error())
		return nil
	}
	if w == nil || ref != "" && ref != limitRef(*w) {
		return nil
	}
	return w
}

// cancelLimit deletes the wait of key that ref names and stops its continuation. It touches no
// other turn, because a message of the owner can hold the key.
func (g *Gateway) cancelLimit(ctx context.Context, key, ref string) bool {
	w := g.matchLimit(ctx, key, ref)
	if w == nil {
		return false
	}
	// The row goes first, so the stopped continuation finds no row to change.
	ok, err := g.Deps.Store.DeleteLimitWait(context.WithoutCancel(ctx), *w)
	if err == nil && !ok {
		// The end of a stopped continuation can set the row back to waiting at the same moment.
		if w = g.matchLimit(ctx, key, ref); w == nil {
			return false
		}
		ok, err = g.Deps.Store.DeleteLimitWait(context.WithoutCancel(ctx), *w)
	}
	if err != nil {
		g.logger().Warn("gateway: cannot delete the limit wait", "key", key, "err", err.Error())
		return false
	}
	if !ok {
		return false
	}
	g.logger().Info("gateway: the limit wait ended", "key", key, "session", w.SessionID, "cause", "cancel")
	if w.State != sessions.LimitRunning {
		return true
	}
	continues := func(p *pendingTurn) bool { return p.kind == turnLimit && p.limit != nil && p.limit.waitID == w.ID }
	after := func() {}
	g.mu.Lock()
	ks := g.key(key)
	queued := len(ks.queue)
	ks.queue = slices.DeleteFunc(ks.queue, continues)
	if len(ks.queue) != queued {
		g.queueChangedLocked(key)
	}
	if cur := ks.current; cur != nil && continues(cur) {
		after = g.haltLocked(ks, key, queueKeep, nil)
	}
	g.mu.Unlock()
	after()
	return true
}

// waitNow starts the wait of key that ref names before its planned time.
func (g *Gateway) waitNow(ctx context.Context, key, ref string) bool {
	w := g.matchLimit(ctx, key, ref)
	if w == nil {
		return false
	}
	switch w.State {
	case sessions.LimitWaiting:
		return g.startByOwner(ctx, *w)
	case sessions.LimitStopped:
		return g.resumeLimit(ctx, *w, true)
	}
	return true
}

// waitOK starts the stopped wait of key that ref names again. A wait that did not stop stays
// as it is.
func (g *Gateway) waitOK(ctx context.Context, key, ref string) bool {
	w := g.matchLimit(ctx, key, ref)
	if w == nil {
		return false
	}
	if w.State != sessions.LimitStopped {
		return true
	}
	return g.resumeLimit(ctx, *w, false)
}

// resumeLimit sets the stopped wait w to waiting with new counters. It starts the wait when
// atOnce is true or the planned time passed.
func (g *Gateway) resumeLimit(ctx context.Context, w sessions.LimitWait, atOnce bool) bool {
	now := nowFunc()
	next := w
	next.State, next.Continues, next.Tries = sessions.LimitWaiting, 0, 0
	// Since starts the longest wait and the check for a message of a member.
	next.Since = now
	if _, err := g.Deps.Store.ChangeLimitWait(context.WithoutCancel(ctx), w, next); err != nil {
		g.logger().Warn("gateway: cannot change the limit wait", "key", w.Key, "session", w.SessionID, "err", err.Error())
		return false
	}
	if !atOnce && next.NextAt.After(now) {
		return true
	}
	return g.startByOwner(ctx, next)
}

// startByOwner starts the wait w for a command of the owner.
func (g *Gateway) startByOwner(ctx context.Context, w sessions.LimitWait) bool {
	// The turn runs after the command, so it must not end with the context of the command.
	if _, err := g.startLimit(context.WithoutCancel(ctx), w, true); err != nil {
		g.logger().Warn("gateway: cannot start the limit wait", "key", w.Key, "session", w.SessionID, "err", err.Error())
		return false
	}
	return true
}

// waitShow returns the card of the wait of key. ok is false when the key has no wait.
func (g *Gateway) waitShow(ctx context.Context, key string) (Reply, bool) {
	w := g.matchLimit(ctx, key, "")
	if w == nil {
		return Reply{}, false
	}
	info := g.limitInfo(*w)
	switch w.State {
	case sessions.LimitRunning:
		return Reply{Text: limitwait.TextTryNow}, true
	case sessions.LimitStopped:
		now := info.Now
		var text string
		switch {
		case w.Continues >= limitwait.MaxContinues:
			text = limitwait.StoppedText(info)
		case now.Sub(w.NextAt) > limitwait.MaxLate:
			text = limitwait.LateText(w.NextAt, now)
		default:
			text = limitwait.MemberWroteText(w.Entry)
		}
		label := "▶ Continue"
		if w.NextAt.After(now) {
			label += " at " + limitwait.ResetText(w.NextAt, now)
		}
		return limitAskCard(text, label, *w), true
	}
	return limitCard(limitwait.CardText(info), *w), true
}
