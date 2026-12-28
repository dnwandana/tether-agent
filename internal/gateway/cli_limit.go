package gateway

import (
	"context"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// cliWait is the wait of the open chat. The REPL goroutine owns it. The CLI stores no row,
// so the gateway never takes this wait.
type cliWait struct {
	row  sessions.LimitWait
	gen  int    // the number of the timer. An old timer does nothing.
	stop func() // stops the timer
}

// armLimit makes row the wait of the chat. It stops the old timer, and it starts a new timer
// for a row that waits. The timer only sends its number to the REPL loop.
func (c *CLI) armLimit(row sessions.LimitWait) {
	c.endLimit()
	c.waitGen++
	// A wake of the old timer must not fill the channel before the new timer sends.
	select {
	case <-c.limitWakes:
	default:
	}
	// A comparison must use the wall clock, because the monotonic clock stops during a sleep.
	row.NextAt = row.NextAt.Round(0)
	c.wait = &cliWait{row: row, gen: c.waitGen}
	if row.State != sessions.LimitWaiting {
		return
	}
	timer := c.LimitTimer
	if timer == nil {
		timer = func(d time.Duration, fire func()) func() {
			return wallTimer(time.Now().Add(d), fire)
		}
	}
	gen, wakes := c.waitGen, c.limitWakes
	c.wait.stop = timer(row.NextAt.Sub(nowFunc()), func() {
		select {
		case wakes <- gen:
		default:
		}
	})
}

// endLimit stops the timer and forgets the wait. It returns true when a wait was there.
func (c *CLI) endLimit() (had bool) {
	if c.wait == nil {
		return false
	}
	if c.wait.stop != nil {
		c.wait.stop()
	}
	c.wait = nil
	return true
}

// limitCurrent reports whether gen is the number of the timer of the wait.
func (c *CLI) limitCurrent(gen int) bool { return c.wait != nil && c.wait.gen == gen }

// handledLimit reports whether limitAfter or the goal step handles err, so runTurn prints no
// error for it: a limit with the automatic continuation on, or a silent try.
func (c *CLI) handledLimit(res agent.TurnResult, err error) bool {
	if limitTry(&pendingTurn{limit: c.turnRun}, res, err) {
		return true
	}
	_, limited := provider.LimitOf(err)
	return limited && c.Deps.limitWaitMax() > 0
}

// limitAfter applies the end of a turn to the wait of the chat. run is nil for a turn that is
// not the continuation of the wait. goal is true for a turn of a goal.
func (c *CLI) limitAfter(ctx context.Context, sess *sessions.Session, run *limitRun, goal bool, res agent.TurnResult,
	err error, step goals.StepResult) {
	l, limited := provider.LimitOf(err)
	if goalEndsLimit(step, limited) {
		c.endLimit()
		noticed := slices.ContainsFunc(step.Notices, func(n goals.Notice) bool { return n.Kind == goals.NoticeParkedLimit })
		if step.LimitPark && err != nil && !goal && run == nil && !noticed {
			// The goal waited before this message, so the step has no notice.
			if st, ok := c.goalWait(ctx, sess.ID); ok && st.WaitingUntil != 0 {
				c.printLimit(limitwait.JoinText(timeOfSecs(st.WaitingUntil), nowFunc()))
			}
		}
		return
	}
	if err == nil {
		if goal && c.wait != nil && c.wait.row.State != sessions.LimitRunning {
			// The provider works again, so a waiting task continues now. A stopped wait stays.
			if row := c.wait.row; row.State == sessions.LimitWaiting {
				row.NextAt = nowFunc()
				c.armLimit(row)
			}
			return
		}
		c.endLimit()
		return
	}
	maxWait := c.Deps.limitWaitMax()
	switch {
	case run != nil:
		// A goal turn after a limit wait also has a run, but no wait of the chat runs then. The
		// goal step handles its limit.
		if c.wait == nil || c.wait.row.State != sessions.LimitRunning {
			if goal && limited && res.Streamed && maxWait > 0 {
				c.printLimit(limitErrorText(err, c.Deps.Redact, false))
			}
			return
		}
		if !limited {
			if res.Streamed || !limitTransient(err) {
				c.endLimit()
				return
			}
			l = provider.Limit{Entry: c.wait.row.Entry}
		}
		next, show := rerunLimit(c.wait.row, l, res.Streamed, run.byOwner, res.Outside, nowFunc(), maxWait)
		info := c.limitInfo(next)
		info.Busy, info.FreeModel = l.Busy, l.FreeModel
		if show == limitShowEnd {
			c.endLimit()
			c.printLimit(limitwait.EndText(info))
			return
		}
		c.armLimit(next)
		switch show {
		case limitShowCard:
			c.printCard(limitwait.CardText(info))
		case limitShowStill:
			c.printCard(limitwait.StillText(info))
		case limitShowAsk:
			c.printCard(limitwait.StoppedText(info))
		}
	case !limited || maxWait == 0:
		// Another error of a typed message keeps the wait.
	case goal:
		// The goal step did not take the wait, so a chat wait must not continue its work.
		c.printLimit(limitErrorText(err, c.Deps.Redact, false))
	case c.wait != nil && c.wait.row.State != sessions.LimitStopped:
		now := nowFunc()
		next, ok := joinLimit(c.wait.row, l, true, res.Outside, now, maxWait)
		if !ok {
			c.endLimit()
			info := c.limitInfo(next)
			info.Busy, info.FreeModel = l.Busy, l.FreeModel
			c.printLimit(limitwait.EndText(info))
			return
		}
		c.armLimit(next)
		c.printLimit(limitwait.JoinText(next.NextAt, now))
	default:
		now := nowFunc()
		w, ok := planLimit(sessions.LimitWait{Key: c.Key, SessionID: sess.ID, State: sessions.LimitWaiting,
			Since: now, Outside: mergeOutside("{}", res.Outside)}, l, now, maxWait)
		info := c.limitInfo(w)
		info.Busy, info.FreeModel = l.Busy, l.FreeModel
		if !ok {
			c.endLimit()
			c.printLimit(limitwait.EndText(info))
			return
		}
		c.armLimit(w)
		c.printCard(limitwait.CardText(info))
	}
}

// goalWait returns the goal of the session when it waits for a limit.
func (c *CLI) goalWait(ctx context.Context, sessionID string) (goals.State, bool) {
	if c.Deps.Goals == nil {
		return goals.State{}, false
	}
	st, ok, err := c.Deps.Goals.Load(ctx, sessionID)
	if err != nil {
		c.logger().Warn("cannot read the goal for a limit wait", "session", sessionID, "err", err.Error())
		return goals.State{}, false
	}
	return st, ok && st.LimitWaiting()
}

// runLimitWake runs the continuation of the wait at the prompt. It drops a wake of an old
// timer or of another session. A wake that is much later than its plan asks the owner first.
func (c *CLI) runLimitWake(ctx context.Context, turn cliTurnFunc, sess *sessions.Session, gen int,
	ints <-chan os.Signal, lr lineReader, feed *lineFeed) {
	if !c.limitCurrent(gen) || c.wait.row.SessionID != sess.ID {
		c.logger().Debug("limit wake dropped", "session", sess.ID, "gen", gen)
		return
	}
	row := c.wait.row
	if now := nowFunc(); now.Sub(row.NextAt) > limitwait.MaxLate {
		row.State = sessions.LimitStopped
		c.armLimit(row)
		// The prompt shows, so the output starts on a new line.
		fmt.Fprintln(c.Out)
		c.printCard(limitwait.LateText(row.NextAt, now))
		if r, ok := lr.(refresher); ok {
			r.Refresh()
		}
		return
	}
	c.wakeTurn(lr, feed, func() { c.continueLimit(ctx, turn, sess, false, ints) })
}

// continueLimit runs the turn that continues the task of the wait. byOwner is true after
// "/wait now". A wait that still runs after the turn has no timer, because a stop ended the
// turn. So the wait ends. At the end of ctx, the exit of Run ends it.
func (c *CLI) continueLimit(ctx context.Context, turn cliTurnFunc, sess *sessions.Session, byOwner bool,
	ints <-chan os.Signal) {
	row := c.wait.row
	row.State = sessions.LimitRunning
	row.Continues++
	c.wait.row = row
	c.run = &limitRun{byOwner: byOwner, line: limitwait.LineAvailable, outside: readOutside(row.Outside)}
	c.turnLoop(ctx, turn, sess, agent.LimitNote, "", false, ints)
	if ctx.Err() == nil && c.wait != nil && c.wait.row.State == sessions.LimitRunning {
		c.endLimit()
	}
}

// goalRun returns the limit fields of the goal turn gc, or nil when gc is not a start after a
// limit wait.
func goalRun(gc goals.Continuation) *limitRun {
	if !gc.Limit {
		return nil
	}
	return &limitRun{line: gc.StatusLine(), outside: gc.Outside}
}

// waitShow returns the text of the wait of the chat. ok is false when the chat has no wait.
func (c *CLI) waitShow(context.Context) (Reply, bool) {
	if c.wait == nil {
		return Reply{}, false
	}
	row := c.wait.row
	info := c.limitInfo(row)
	var text string
	switch {
	case row.State == sessions.LimitRunning:
		// "/wait ok" shows the wait before its turn starts.
		return Reply{Text: limitwait.TextTryNow}, true
	case row.State != sessions.LimitStopped:
		text = limitwait.CardText(info)
	case row.Continues >= limitwait.MaxContinues:
		text = limitwait.StoppedText(info)
	default:
		text = limitwait.LateText(row.NextAt, info.Now)
	}
	return Reply{Text: text + "\n" + limitwait.HintCLI}, true
}

// waitCancel ends the wait of the chat. The CLI gives no reference, so a ref names no wait.
func (c *CLI) waitCancel(_ context.Context, ref string) bool { return ref == "" && c.endLimit() }

// waitNow marks the wait for a start at once. command runs the turn after the reply.
func (c *CLI) waitNow(ref string) bool {
	if ref != "" || c.wait == nil {
		return false
	}
	row := c.wait.row
	if row.State == sessions.LimitStopped {
		row.Continues, row.Tries, row.Since = 0, 0, nowFunc()
	}
	// A running row is the mark. armLimit stops the timer and starts no new one.
	row.State = sessions.LimitRunning
	c.armLimit(row)
	return true
}

// waitOK starts a stopped wait again. It continues at the planned time, or at once when that
// time passed. A wait that did not stop stays as it is.
func (c *CLI) waitOK(_ context.Context, ref string) bool {
	if ref != "" || c.wait == nil {
		return false
	}
	row := c.wait.row
	switch {
	case row.State != sessions.LimitStopped:
	case !row.NextAt.After(nowFunc()):
		return c.waitNow(ref)
	default:
		row.State, row.Continues, row.Tries, row.Since = sessions.LimitWaiting, 0, 0, nowFunc()
		c.armLimit(row)
	}
	return true
}

// limitInfo returns the facts of the texts for the row w. The row does not store a busy limit
// or a free model, so the caller sets these two from the limit.
func (c *CLI) limitInfo(w sessions.LimitWait) limitwait.Info {
	return limitwait.Info{Entry: w.Entry, ResetAt: w.ResetAt, Next: w.NextAt,
		End: limitwait.End(w.Since, c.Deps.limitWaitMax()), Now: nowFunc()}
}

func (c *CLI) printLimit(text string) { fmt.Fprintln(c.Out, StripMarkdown(text)) }

// printCard prints a text of a wait that stays, and the line with the commands.
func (c *CLI) printCard(text string) {
	c.printLimit(text)
	c.printLimit(limitwait.HintCLI)
}
