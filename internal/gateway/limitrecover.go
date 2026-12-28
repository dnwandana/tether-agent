package gateway

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// RecoverLimits prepares the stored waits for a new gateway. Call it before ResumeInterrupted.
// A running wait lost its continuation, so it waits again and is due now. When its planned time
// is more than limitwait.MaxLate ago, the tick asks the owner first. It keeps its count of
// continuations, so a continuation that stops the process each time does not run with no end. It
// also gets the outside facts of the cut continuation.
// When the automatic continuation is off, each wait ends. Only an error of the row read is
// returned. The other errors are logged, and the next row continues.
func (g *Gateway) RecoverLimits(ctx context.Context) error {
	if g.Deps == nil || g.Deps.Store == nil {
		return nil
	}
	rows, err := g.Deps.Store.LimitWaits(ctx)
	if err != nil {
		return fmt.Errorf("gateway: recover the limit waits: %w", err)
	}
	if g.Deps.limitWaitMax() == 0 {
		g.dropLimits(ctx, rows)
		return nil
	}
	log := g.logger()
	now := nowFunc()
	restarted := map[string]bool{}
	for _, w := range rows {
		if w.State != sessions.LimitRunning {
			continue
		}
		next := w
		next.State = sessions.LimitWaiting
		// A start that is too late keeps its planned time, so the tick asks the owner first.
		if now.Sub(w.NextAt) <= limitwait.MaxLate {
			next.NextAt = now
		}
		// The next continuation continues the cut one, so it keeps the outside content of it.
		if cut := cutTurnOutside(ctx, g.Deps.Store, &sessions.Session{ID: w.SessionID}, log); len(cut.Sources) > 0 {
			next.Outside = mergeOutside("{}", joinOutside(readOutside(w.Outside), cut))
		}
		ok, err := g.Deps.Store.ChangeLimitWait(ctx, w, next)
		if err != nil {
			log.Warn("gateway: cannot change the limit wait", "key", w.Key, "session", w.SessionID, "err", err.Error())
			continue
		}
		if ok {
			restarted[w.Key] = true
			log.Info("gateway: the limit wait continues after a restart", "key", w.Key, "session", w.SessionID, "entry", w.Entry)
		}
	}
	g.limitRestarted = restarted
	return nil
}

// dropLimits deletes each row of rows, pauses each goal that waits for a limit, and tells each chat.
func (g *Gateway) dropLimits(ctx context.Context, rows []sessions.LimitWait) {
	log := g.logger()
	// told holds the keys that got the line.
	told := map[string]bool{}
	tell := func(sess *sessions.Session, userID string) {
		if told[sess.Key] {
			return
		}
		told[sess.Key] = true
		g.sendLimit(ctx, sess.Key, sess, nil, userID, Reply{Text: limitwait.TextOff})
	}
	// session returns nil for a session that does not exist, so its chat gets no line.
	session := func(id string) *sessions.Session {
		sess, err := g.Deps.Store.Get(ctx, id)
		if err != nil {
			if !errors.Is(err, sessions.ErrNotFound) {
				log.Warn("gateway: cannot read the session of a limit wait", "session", id, "err", err.Error())
			}
			return nil
		}
		return sess
	}
	for _, w := range rows {
		ok, err := g.Deps.Store.DeleteLimitWait(ctx, w)
		if err != nil {
			log.Warn("gateway: cannot delete the limit wait", "key", w.Key, "session", w.SessionID, "err", err.Error())
			continue
		}
		if !ok {
			continue
		}
		log.Info("gateway: the limit wait ended", "key", w.Key, "session", w.SessionID, "entry", w.Entry, "cause", "off")
		if sess := session(w.SessionID); sess != nil {
			tell(sess, w.UserID)
		}
	}
	if g.Deps.Goals == nil {
		return
	}
	// Active closes its rows before it returns, so each step below can query the database.
	active, err := g.Deps.Goals.Active(ctx)
	if err != nil {
		log.Warn("gateway: cannot read the goals that wait for a limit", "err", err.Error())
		return
	}
	for _, a := range active {
		st := a.State
		if !st.LimitWaiting() {
			continue
		}
		sess := session(a.SessionID)
		// The CLI process owns its goals.
		if sess == nil || strings.HasPrefix(sess.Key, "cli:") {
			continue
		}
		paused, err := pauseGoal(ctx, g.Deps, a.SessionID, limitwait.PauseReason(st.LimitEntry))
		if err != nil {
			log.Warn("gateway: cannot pause the goal", "key", sess.Key, "session", a.SessionID, "err", err.Error())
			continue
		}
		if paused {
			log.Info("gateway: the limit wait of the goal ended", "key", sess.Key, "session", a.SessionID, "entry", st.LimitEntry, "cause", "off")
			tell(sess, cmp.Or(st.LimitUser, sess.UserID))
		}
	}
}
