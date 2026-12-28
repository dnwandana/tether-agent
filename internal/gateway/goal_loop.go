package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"

	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// beforeStepCancel is a test seam. It is nil in production.
var beforeStepCancel func()

// goalStep runs the goal step after the turn of p and returns its result. The result is the
// zero value when no step ran. The caller queues the continuation. goalStep does not hold g.mu,
// so the key stays busy and an owner text steers the run. A panic in the step gives the zero
// value, so the queue of the key goes on, as after a panic in the turn. A turn with no step,
// for example after /stop, still gives its outside facts to the goal.
func (g *Gateway) goalStep(ctx context.Context, p *pendingTurn, end turnEnd) (res goals.StepResult) {
	if g.Deps.Goals == nil || !end.ran || end.sess == nil || end.sess.Kind != "chat" {
		return goals.StepResult{}
	}
	stepped := false
	defer func() {
		if !stepped {
			g.Deps.Goals.KeepOutside(ctx, end.sess.ID, end.res.Outside)
		}
	}()
	if g.stopping.Load() {
		return goals.StepResult{}
	}
	key := p.in.Key
	defer func() {
		if v := recover(); v != nil {
			g.logger().Error("gateway: the goal step panicked", "key", key, "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			res = goals.StepResult{}
		}
	}()
	if p.isSender() && !p.in.Owner {
		_, limited := provider.LimitOf(end.err)
		if _, noCredit := provider.NoCreditOf(end.err); limited || noCredit {
			// A member starts no wait and sees no state of the account. The next turn of the
			// goal finds the limit itself.
			return goals.StepResult{}
		}
	}
	g.mu.Lock()
	skip := p.dropped()
	rs := g.key(key).running
	if rs == nil || rs.stopped {
		skip = true
	}
	g.mu.Unlock()
	if skip {
		return goals.StepResult{}
	}
	// This read keeps a turn with no active goal free of marker writes.
	before, ok, err := g.Deps.Goals.Load(ctx, end.sess.ID)
	if err != nil || !ok || before.Status != goals.StatusActive {
		return goals.StepResult{}
	}
	if beforeStepCancel != nil {
		beforeStepCancel()
	}
	stepCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	g.mu.Lock()
	// A /now or a /stop after the first check found no cancel.
	if rs.stopped || p.dropped() {
		g.mu.Unlock()
		cancel()
		return goals.StepResult{}
	}
	rs.StepCancel = cancel
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		rs.StepCancel = nil
		g.mu.Unlock()
	}()
	log := g.logger()
	// The marker row of the turn must exist before the flag goes on it.
	if err := g.markerW().Flush(stepCtx); err != nil {
		log.Warn("gateway: cannot flush the turn marker before the goal step", "key", key, "err", err.Error())
	}
	if err := g.Deps.Store.SetMarkerInStep(stepCtx, key, true); err != nil {
		log.Warn("gateway: cannot mark the goal step in the turn marker", "key", key, "err", err.Error())
	}
	defer func() {
		// During a stop, the flag stays, so the next gateway sends no resume note for this
		// turn.
		if g.stopping.Load() {
			return
		}
		if err := g.Deps.Store.SetMarkerInStep(context.WithoutCancel(ctx), key, false); err != nil {
			log.Warn("gateway: cannot clear the goal step in the turn marker", "key", key, "err", err.Error())
		}
	}()
	stepped = true // AfterTurn keeps the outside facts itself
	res = g.Deps.Goals.AfterTurn(stepCtx, goals.TurnOutcome{Key: key, Session: end.sess, Final: end.res.Final, Err: end.err,
		Streamed: end.res.Streamed, Outside: end.res.Outside, User: g.limitUser(p, end.sess)})
	g.applyGoalDecision(key, end.sess.ID, before.Epoch, p, rs, res)
	// The waker must know the barrier before the notices go out. A process can exit while a
	// notice is sent, and Wake ignores a session that Arm did not see.
	armAfterStep(ctx, *g.Deps, g.GoalWaker(), key, end.sess.ID, res, log)
	// The owner tapped "Try now", and the limit is still active. The reply of the turn is
	// silent, so the owner gets one answer in place of the notice of the wait.
	still := p.limit != nil && p.limit.byOwner && res.LimitPark && end.err != nil && !end.res.Streamed
	// The reply of the turn is already out, so each notice comes after it.
	for _, n := range res.Notices {
		if still && n.Kind == goals.NoticeParkedLimit {
			continue
		}
		g.sendGoalNotice(ctx, key, end.sess, end.r, n)
	}
	if res.LimitPark {
		g.afterLimitPark(ctx, p, end, res, still)
	}
	return res
}

// afterLimitPark logs the limit wait of the goal. A message of the owner that got the limit
// during the wait parks with no notice, so the owner then gets one line with the next time.
// still is true after "Try now" got the limit again.
func (g *Gateway) afterLimitPark(ctx context.Context, p *pendingTurn, end turnEnd, res goals.StepResult, still bool) {
	key := p.in.Key
	st, ok, err := g.Deps.Goals.Load(ctx, end.sess.ID)
	if err != nil {
		g.logger().Warn("gateway: cannot read the goal that waits for a limit", "key", key, "session", end.sess.ID, "err", err.Error())
	}
	if !ok {
		return
	}
	g.logger().Info("gateway: the goal waits for a limit", "key", key, "session", end.sess.ID, "entry", st.LimitEntry)
	if still {
		info := limitwait.Info{Entry: st.LimitEntry, Busy: st.LimitBusy, Now: nowFunc()}
		if st.LimitReset != 0 {
			info.ResetAt = timeOfSecs(st.LimitReset)
		}
		if st.WaitingUntil != 0 {
			info.Next = timeOfSecs(st.WaitingUntil)
		}
		g.sendReplyNotice(ctx, key, end.sess, end.r, Reply{Text: limitwait.StillText(info), Buttons: goalLimitKeyboard()})
		return
	}
	noticed := slices.ContainsFunc(res.Notices, func(n goals.Notice) bool { return n.Kind == goals.NoticeParkedLimit })
	if noticed || end.err == nil || !p.isSender() || !p.in.Owner || st.WaitingUntil == 0 {
		return
	}
	next := timeOfSecs(st.WaitingUntil)
	g.sendReplyNotice(ctx, key, end.sess, end.r, Reply{Text: limitwait.JoinText(next, nowFunc())})
}

// limitUser returns the owner for a wait that starts after the turn p, or "" when not known.
// It is the sender of an owner message, or else the owner who sent the newest message of the
// key, or else the user of sess. A shared topic has no user in its session.
func (g *Gateway) limitUser(p *pendingTurn, sess *sessions.Session) string {
	if p.isSender() && p.in.Owner {
		if user := senderOf(p.in); user != "" {
			return user
		}
	}
	var last string
	g.mu.Lock()
	if ks := g.keys[p.in.Key]; ks != nil && ks.last.Owner {
		last = senderOf(ks.last)
	}
	g.mu.Unlock()
	if last != "" || sess == nil {
		return last
	}
	return sess.UserID
}

// applyGoalDecision makes the step result res the only open decision of the goal of
// sessionID. The step started at epoch. A goal turn that waits in the queue, or a retry
// timer, comes from an older decision. It must not run after a park, an end, or a new
// continuation of the step. The removal runs before Arm, so a wake that Arm causes keeps
// its turn. A result with no decision, for example after a failed write, keeps the queue.
// A still-parked result also keeps the queue. A wake can queue its turn after the step
// saw the barrier hold, and the barrier is clear after that, so no later Arm wakes the goal.
func (g *Gateway) applyGoalDecision(key, sessionID string, epoch int64, p *pendingTurn, rs *RunState, res goals.StepResult) {
	decided := res.Ran && (res.Continuation != nil || newPark(res) || res.RetryAfter > 0 ||
		!g.Deps.Goals.IsCurrent(sessionID, epoch))
	if !decided {
		return
	}
	g.mu.Lock()
	// /stop or the stop of the gateway owns the queue after it came.
	if p.dropped() || rs.stopped || g.stopping.Load() {
		g.mu.Unlock()
		return
	}
	removeGoalTurnsLocked(g.key(key), sessionID, epoch)
	g.queueChangedLocked(key)
	g.mu.Unlock()
	if res.RetryAfter <= 0 {
		g.GoalWaker().StopRetry(sessionID)
	}
}

// newPark reports if the step itself parked the goal. Only a judge park and a limit park
// write a barrier. A barrier that still holds, or a park of the owner during the step, has
// neither mark, and the owner command handles its own queue.
func newPark(res goals.StepResult) bool {
	return res.Parked && (res.LimitPark || slices.ContainsFunc(res.Notices, func(n goals.Notice) bool {
		return n.Kind == goals.NoticeParkedJudge
	}))
}

// newGoalTurnLocked returns a goal turn for text on the key of ks. It uses the newest
// message of the key and its renderer. The renderer is nil when the key has none. The
// caller holds g.mu.
func (g *Gateway) newGoalTurnLocked(ks *keyState, text string) *pendingTurn {
	// Only an owner starts a goal, so a goal turn is an owner turn.
	return &pendingTurn{kind: turnGoal, in: textTurn(ks.last, text, true), newRenderer: ks.lastRenderer}
}

// goalTurnLocked returns the queued goal turn of c for the key of p. It uses the newest
// message of the key, or else the message of p. In a group, the goal line has the short text
// of an error, because each member can read it. The caller holds g.mu.
func (g *Gateway) goalTurnLocked(ks *keyState, p *pendingTurn, c goals.Continuation) *pendingTurn {
	if groupKey(p.in.Key) {
		c = c.ForGroup()
	}
	gt := g.newGoalTurnLocked(ks, c.Text)
	if gt.newRenderer == nil {
		gt.in, gt.newRenderer = textTurn(p.in, c.Text, true), p.newRenderer
	}
	gt.in.Key = p.in.Key
	gt.goalSession, gt.goalEpoch, gt.goalLine = c.SessionID, c.Epoch, c.StatusLine()
	gt.goalOutside = c.Outside
	return gt
}

// armAfterStep arms the waker for a parked goal or a retry of a step result. A plain result
// reads no goal.
func armAfterStep(ctx context.Context, d Deps, w *GoalWaker, key, sessionID string, res goals.StepResult, log *slog.Logger) {
	if !res.Parked && res.RetryAfter <= 0 {
		return
	}
	st, ok, err := d.Goals.Load(ctx, sessionID)
	if err != nil {
		log.Warn("gateway: cannot read the goal to arm the waker", "key", key, "session", sessionID, "err", err.Error())
	}
	if !ok {
		return
	}
	if res.Parked {
		w.Arm(key, sessionID, st)
	}
	if res.RetryAfter > 0 {
		w.ArmRetry(key, sessionID, st.Epoch, res.RetryAfter)
	}
}
