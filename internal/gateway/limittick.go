package gateway

import (
	"context"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// ContinueLimits starts the waits whose next start is not later than now. A wait that must
// not start by itself ends, or asks the owner first. An error of one wait does not stop the
// others.
func (g *Gateway) ContinueLimits(ctx context.Context, now time.Time) {
	if g.stopping.Load() || g.Deps == nil || g.Deps.Store == nil || g.Deps.limitWaitMax() == 0 {
		return
	}
	due, err := g.Deps.Store.DueLimitWaits(ctx, now)
	if err != nil {
		g.logger().Warn("gateway: cannot read the due limit waits", "err", err.Error())
		return
	}
	for _, w := range due {
		if err := g.continueLimit(ctx, w, now); err != nil {
			g.logger().Warn("gateway: cannot continue the limit wait", "key", w.Key, "session", w.SessionID, "err", err.Error())
		}
	}
}

// continueLimit applies the checks of a due wait to w, and starts it when all of them pass.
// An error leaves the row for the next tick.
func (g *Gateway) continueLimit(ctx context.Context, w sessions.LimitWait, now time.Time) error {
	log := g.logger()
	sess, err := g.Deps.Store.Active(ctx, w.Key)
	if err != nil {
		return err
	}
	if sess == nil || sess.ID != w.SessionID {
		ok, err := g.Deps.Store.DeleteLimitWait(ctx, w)
		if ok {
			log.Info("gateway: the limit wait ended", "key", w.Key, "session", w.SessionID, "entry", w.Entry, "cause", "other session")
		}
		return err
	}
	if g.Deps.LimitOwner != nil {
		owner, err := g.Deps.LimitOwner(ctx, sess, w.UserID)
		if err != nil {
			return err
		}
		if !owner {
			ok, err := g.Deps.Store.DeleteLimitWait(ctx, w)
			if ok {
				log.Info("gateway: the limit wait ended", "key", w.Key, "session", w.SessionID, "entry", w.Entry, "cause", "owner changed")
				g.sendLimit(context.WithoutCancel(ctx), w.Key, sess, nil, w.UserID, Reply{Text: limitwait.TextOwnerChanged})
			}
			return err
		}
	}
	// ask logs the cause and asks the owner to start the wait.
	ask := func(cause, text string) {
		log.Info("gateway: the limit wait needs the owner", "key", w.Key, "session", w.SessionID, "entry", w.Entry, "cause", cause)
		g.askLimit(ctx, sess, w, text, "▶ Continue")
	}
	switch {
	case now.Sub(w.NextAt) > limitwait.MaxLate:
		ask("late", limitwait.LateText(w.NextAt, now))
		return nil
	case w.Continues >= limitwait.MaxContinues:
		ask("restarts", limitwait.TextCrash)
		return nil
	}
	g.mu.Lock()
	ks := g.keys[w.Key]
	busy := ks != nil && ks.busy
	g.mu.Unlock()
	if busy {
		return nil
	}
	// Another person must not steer a turn of the owner.
	wrote, err := g.Deps.Store.MemberWroteSince(ctx, w.SessionID, w.Since)
	if err != nil {
		return err
	}
	if wrote {
		ask("another person wrote", limitwait.MemberWroteText(w.Entry))
		return nil
	}
	_, err = g.startLimit(ctx, w, false)
	return err
}

// startLimit sets the wait w to running and queues its continuation. byOwner is true when a
// command of the owner asks for the start. It returns false with no error when another event
// changed the row first. The caller checks the owner and the messages of other persons.
func (g *Gateway) startLimit(ctx context.Context, w sessions.LimitWait, byOwner bool) (bool, error) {
	// The count goes up before the start, so a turn that stops the process cannot run with
	// no end.
	running := w
	running.State = sessions.LimitRunning
	running.Continues++
	ok, err := g.Deps.Store.ChangeLimitWait(ctx, w, running)
	if err != nil || !ok {
		return false, err
	}
	p := &pendingTurn{kind: turnLimit, force: true, in: Inbound{Text: agent.LimitNote, Owner: true},
		limit: &limitRun{waitID: w.ID, stamp: w.Stamp, byOwner: byOwner, line: limitwait.LineAvailable,
			outside: readOutside(w.Outside)}}
	if err := g.enqueueTurn(ctx, w.Key, p); err != nil {
		if _, cerr := g.Deps.Store.ChangeLimitWait(context.WithoutCancel(ctx), running, w); cerr != nil {
			g.logger().Warn("gateway: cannot change the limit wait", "key", w.Key, "session", w.SessionID, "err", cerr.Error())
		}
		return false, err
	}
	g.logger().Info("gateway: the limit wait starts", "key", w.Key, "session", w.SessionID, "entry", w.Entry)
	return true, nil
}

// askLimit sets the row w to stopped, with Since now and the planned NextAt, and sends the ask card text with the button label.
func (g *Gateway) askLimit(ctx context.Context, sess *sessions.Session, w sessions.LimitWait, text, label string) {
	next := w
	next.State, next.Since = sessions.LimitStopped, nowFunc()
	ok, err := g.Deps.Store.ChangeLimitWait(ctx, w, next)
	if err != nil {
		g.logger().Warn("gateway: cannot change the limit wait", "key", w.Key, "session", w.SessionID, "err", err.Error())
		return
	}
	if ok {
		g.sendLimit(context.WithoutCancel(ctx), w.Key, sess, nil, w.UserID, limitAskCard(text, label, next))
	}
}

// limitTurnCurrent reports whether the wait row still names the continuation p of the session
// sess. A cancel or an answer that came first wins. After a failed read, the row stays running,
// and the next start of the gateway reads it again.
func (g *Gateway) limitTurnCurrent(ctx context.Context, p *pendingTurn, sess *sessions.Session) bool {
	w, err := g.limitRow(ctx, p.in.Key, sess.ID)
	if err != nil {
		g.logger().Info("gateway: a continuation is dropped", "key", p.in.Key, "session", sess.ID, "cause", err.Error())
		return false
	}
	if w == nil || w.State != sessions.LimitRunning || w.ID != p.limit.waitID || w.Stamp != p.limit.stamp {
		g.logger().Info("gateway: a stale continuation is dropped", "key", p.in.Key, "session", sess.ID)
		return false
	}
	return true
}

// requeueLimit sets the row of the continuation p back to waiting, so the next tick starts it
// again. The continuation did not come to its end, so it does not count. res is the result of
// the turn, and its outside facts go into the row.
func (g *Gateway) requeueLimit(ctx context.Context, p *pendingTurn, res agent.TurnResult) {
	w, err := g.Deps.Store.LimitWaitByKey(ctx, p.in.Key)
	if err == nil && w != nil && w.State == sessions.LimitRunning && w.ID == p.limit.waitID && w.Stamp == p.limit.stamp {
		next := *w
		next.State, next.Continues = sessions.LimitWaiting, max(w.Continues-1, 0)
		if len(res.Outside.Sources) > 0 || len(res.Outside.Hosts) > 0 || len(res.Outside.ToolCounts) > 0 {
			// The turn started with the facts of the row, so res holds them too.
			next.Outside = mergeOutside("{}", res.Outside)
		}
		_, err = g.Deps.Store.ChangeLimitWait(ctx, *w, next)
	}
	if err != nil {
		g.logger().Warn("gateway: cannot change the limit wait", "key", p.in.Key, "err", err.Error())
	}
}
