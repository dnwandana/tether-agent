package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// afterLimitInsert is a test seam. It is nil in production.
var afterLimitInsert func()

// limitStep applies the end of the chat turn p to the wait of its key. An answer ends the
// wait. A limit of an owner turn starts a wait with a card, or joins the wait that the
// session has. The end of a continuation with an error changes or ends its own wait. The key
// is still busy.
func (g *Gateway) limitStep(ctx context.Context, p *pendingTurn, end turnEnd, step goals.StepResult) {
	if g.limitTookOver(p) {
		if end.ran && end.err == nil && end.sess != nil {
			// The answer came before the take-over, so the task is finished.
			g.endLimitWait(ctx, p, end.sess)
			return
		}
		// The message that took over runs first. When it does not end the wait, the next tick
		// starts the continuation again.
		g.requeueLimit(context.WithoutCancel(ctx), p, end.res)
		return
	}
	if g.stopping.Load() || !end.ran || end.sess == nil || end.sess.Kind != "chat" || g.limitStopped(p) {
		return
	}
	if end.err == nil {
		g.endLimitWait(ctx, p, end.sess)
		return
	}
	l, limited := provider.LimitOf(end.err)
	rerun := p.limit != nil && p.limit.waitID != 0
	if !limited && !rerun {
		return
	}
	maxWait := g.Deps.limitWaitMax()
	if !rerun && (maxWait == 0 || !p.in.Owner) {
		// Done of the renderer gave the reply.
		return
	}
	key, dbCtx, log := p.in.Key, context.WithoutCancel(ctx), g.logger()
	if goalEndsLimit(step, limited) {
		g.forgetLimit(ctx, key)
		return
	}
	user := g.limitUser(p, end.sess)
	send := func(rep Reply) { g.sendLimit(dbCtx, key, end.sess, g.limitRenderer(p, end), user, rep) }
	// fail promises no continuation, because the wait is not stored.
	fail := func(cause error) {
		log.Warn("gateway: cannot store the limit wait", "key", key, "session", end.sess.ID, "err", cause.Error())
		send(Reply{Text: limitErrorText(end.err, g.Deps.Redact, IsGroupChat(end.sess.Source, end.sess.ChatID))})
	}
	if rerun {
		// A try shows nothing, so a store error gives no reply to it unless the owner asked.
		tell := fail
		if !limited || (!end.res.Streamed && !p.limit.byOwner) {
			tell = func(cause error) {
				log.Warn("gateway: cannot change the limit wait", "key", key, "session", end.sess.ID, "err", cause.Error())
			}
		}
		g.endRerun(ctx, p, end, maxWait, tell)
		return
	}
	if p.isGoal() {
		// The goal step did not take the wait, for example because the owner paused the goal
		// during the turn. A chat wait must not continue that work. A try shows nothing.
		if !limitTry(p, end.res, end.err) {
			send(Reply{Text: limitErrorText(end.err, g.Deps.Redact, IsGroupChat(end.sess.Source, end.sess.ChatID))})
		}
		return
	}
	old, err := g.limitRow(dbCtx, key, end.sess.ID)
	if err != nil {
		fail(err)
		return
	}
	now := nowFunc()
	if old != nil {
		// p.in.Owner is true here.
		owner := p.isSender()
		if old.State != sessions.LimitStopped {
			next, ok := joinLimit(*old, l, owner, end.res.Outside, now, maxWait)
			var done bool
			if ok {
				done, err = g.Deps.Store.ChangeLimitWait(dbCtx, *old, next)
			} else {
				done, err = g.Deps.Store.DeleteLimitWait(dbCtx, *old)
			}
			switch {
			case err != nil && owner:
				fail(err)
			case err != nil:
				log.Warn("gateway: cannot change the limit wait", "key", key, "session", end.sess.ID, "err", err.Error())
			case !done:
				// Another event changed the row first.
			case !ok:
				log.Info("gateway: the limit wait ended", "key", key, "session", end.sess.ID, "cause", "too far")
				info := g.limitInfo(next)
				info.Busy, info.FreeModel = l.Busy, l.FreeModel
				send(Reply{Text: limitwait.EndText(info)})
			case owner:
				send(Reply{Text: limitwait.JoinText(next.NextAt, now)})
			}
			return
		}
		// Only a message of the owner starts a stopped wait again. Each other turn keeps the row.
		if !owner {
			return
		}
	}
	// An outside value that does not marshal is an empty object.
	outside, err := json.Marshal(end.res.Outside)
	if err != nil {
		outside = []byte("{}")
	}
	w, ok := planLimit(sessions.LimitWait{Key: key, SessionID: end.sess.ID, UserID: user,
		State: sessions.LimitWaiting, Since: now, Outside: string(outside)}, l, now, maxWait)
	info := g.limitInfo(w)
	info.Busy, info.FreeModel = l.Busy, l.FreeModel
	if !ok {
		if _, err := g.Deps.Store.DeleteLimitWaitKey(dbCtx, key); err != nil {
			fail(err)
			return
		}
		send(Reply{Text: limitwait.EndText(info)})
		return
	}
	if w, err = g.Deps.Store.PutLimitWait(dbCtx, w); err != nil {
		fail(err)
		return
	}
	if afterLimitInsert != nil {
		afterLimitInsert()
	}
	// A /stop or a /new can come during the write.
	if g.limitStopped(p) {
		if _, err := g.Deps.Store.DeleteLimitWait(dbCtx, w); err != nil {
			log.Warn("gateway: cannot delete the limit wait of a stopped turn", "key", key, "err", err.Error())
		}
		return
	}
	log.Info("gateway: the task waits for a limit", "key", key, "session", end.sess.ID, "entry", w.Entry, "next", w.NextAt)
	send(limitCard(limitwait.CardText(info), w))
}

// endRerun applies the error of the continuation p to its wait. A wait that does not match
// the continuation stays, because a cancel came first. tell reports a store error.
func (g *Gateway) endRerun(ctx context.Context, p *pendingTurn, end turnEnd, maxWait time.Duration, tell func(error)) {
	key, dbCtx, log := p.in.Key, context.WithoutCancel(ctx), g.logger()
	w, err := g.limitRow(dbCtx, key, end.sess.ID)
	if err != nil {
		tell(err)
		return
	}
	if w == nil || w.ID != p.limit.waitID || w.Stamp != p.limit.stamp || w.State != sessions.LimitRunning {
		return
	}
	l, limited := provider.LimitOf(end.err)
	if !limited && (end.res.Streamed || !limitTransient(end.err)) {
		ok, err := g.Deps.Store.DeleteLimitWait(dbCtx, *w)
		if err != nil {
			tell(err)
		} else if ok {
			log.Info("gateway: the limit wait ended", "key", key, "session", end.sess.ID, "cause", "error")
		}
		return
	}
	if !limited {
		l = provider.Limit{Entry: w.Entry}
	}
	send := func(rep Reply) {
		g.sendLimit(dbCtx, key, end.sess, g.limitRenderer(p, end), w.UserID, rep)
	}
	if maxWait == 0 {
		ok, err := g.Deps.Store.DeleteLimitWait(dbCtx, *w)
		if err != nil {
			tell(err)
		} else if ok {
			log.Info("gateway: the limit wait ended", "key", key, "session", end.sess.ID, "cause", "off")
			send(Reply{Text: limitwait.TextOff})
		}
		return
	}
	now := nowFunc()
	next, show := rerunLimit(*w, l, end.res.Streamed, p.limit.byOwner, end.res.Outside, now, maxWait)
	var done bool
	if show == limitShowEnd {
		done, err = g.Deps.Store.DeleteLimitWait(dbCtx, *w)
	} else {
		done, err = g.Deps.Store.ChangeLimitWait(dbCtx, *w, next)
	}
	if err != nil {
		tell(err)
		return
	}
	if !done {
		// Another event changed the row first.
		return
	}
	// A /stop or a /new can come during the write.
	if g.limitStopped(p) {
		if _, err := g.Deps.Store.DeleteLimitWait(dbCtx, next); err != nil {
			log.Warn("gateway: cannot delete the limit wait of a stopped turn", "key", key, "err", err.Error())
		}
		return
	}
	if !end.res.Streamed && show != limitShowEnd {
		log.Info("gateway: the continuation waits again", "key", key, "session", end.sess.ID, "entry", next.Entry,
			"tries", next.Tries, "next", next.NextAt)
	}
	info := g.limitInfo(next)
	info.Busy, info.FreeModel = l.Busy, l.FreeModel
	switch show {
	case limitShowCard:
		send(limitCard(limitwait.CardText(info), next))
	case limitShowStill:
		send(limitCard(limitwait.StillText(info), next))
	case limitShowAsk:
		send(limitAskCard(limitwait.StoppedText(info), "▶ Continue at "+limitwait.ResetText(next.NextAt, now), next))
	case limitShowEnd:
		cause := "no answer for 24 hours"
		if !next.ResetAt.IsZero() {
			cause = "too far"
		}
		log.Info("gateway: the limit wait ended", "key", key, "session", end.sess.ID, "cause", cause)
		send(Reply{Text: limitwait.EndText(info)})
	}
}

// limitShow is the message after a continuation that got the limit again.
type limitShow int

const (
	limitShowNone  limitShow = iota
	limitShowCard            // CardText with Cancel and Try now
	limitShowStill           // StillText with Cancel and Try now
	limitShowAsk             // StoppedText with one Continue button
	limitShowEnd             // EndText. The wait is over.
)

// rerunLimit returns the row after a continuation of w got the limit l. A zero l with only an
// Entry is a try with no known reset.
func rerunLimit(w sessions.LimitWait, l provider.Limit, streamed, byOwner bool, f tools.OutsideFacts,
	now time.Time, max time.Duration) (next sessions.LimitWait, show limitShow) {
	next = w
	next.State = sessions.LimitWaiting
	// The store keeps milliseconds.
	later := l.ResetAt.Truncate(time.Millisecond).After(w.ResetAt)
	switch {
	case streamed:
		// The turn added the facts of the row at its start, so f already has them.
		next.Outside = mergeOutside("{}", f)
		next.Stamp, next.Since, next.Tries = sessions.NewLimitStamp(), now, 0
	default:
		// The try did not run.
		if next.Continues > 0 {
			next.Continues--
		}
		next.Tries++
		if byOwner {
			next.Stamp = sessions.NewLimitStamp()
		}
		if l.ResetAt.IsZero() {
			if w.ResetAt.After(now) {
				l.ResetAt = w.ResetAt
			} else if w.ResetAt.After(next.Since) {
				// The time with no known reset starts at the reset that passed.
				next.Since = w.ResetAt
			}
		}
	}
	next, ok := planLimit(next, l, now, max)
	switch {
	case !ok:
		return next, limitShowEnd
	case streamed && next.Continues >= limitwait.MaxContinues:
		next.State = sessions.LimitStopped
		return next, limitShowAsk
	case streamed:
		return next, limitShowCard
	case byOwner:
		return next, limitShowStill
	case later:
		return next, limitShowCard
	}
	return next, limitShowNone
}

// limitTransient reports whether err has the class Retry, Busy, or Timeout.
func limitTransient(err error) bool {
	return provider.Retryable(err) || provider.ErrorClass(err) == provider.ClassBusy
}

// forgetLimit deletes the wait of key. A failure is logged, and the caller goes on.
func (g *Gateway) forgetLimit(ctx context.Context, key string) {
	if _, err := g.Deps.Store.DeleteLimitWaitKey(context.WithoutCancel(ctx), key); err != nil {
		g.logger().Warn("gateway: cannot delete the limit wait", "key", key, "err", err.Error())
	}
}

// limitStopped reports whether a stop dropped or stopped the turn p.
func (g *Gateway) limitStopped(p *pendingTurn) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	rs := g.key(p.in.Key).running
	return p.dropped() || rs == nil || rs.stopped
}

// limitTookOver reports whether another message took over the continuation p of a wait, as /now
// does. The stop of the gateway is not a take-over.
func (g *Gateway) limitTookOver(p *pendingTurn) bool {
	if p.limit == nil || p.limit.waitID == 0 || g.stopping.Load() {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return p.tookOver()
}

// goalEndsLimit reports whether the result of the goal step ends the wait of the chat. It does
// when the goal has the wait, or when its notice told the owner that the task stops. limited
// tells that the turn ended at a limit. Only then the end of the turn budget counts.
func goalEndsLimit(step goals.StepResult, limited bool) bool {
	return step.LimitPark || slices.ContainsFunc(step.Notices, func(n goals.Notice) bool {
		return n.Kind == goals.NoticeLimitPause || n.Kind == goals.NoticeNoCredit ||
			(limited && n.Kind == goals.NoticeBudget)
	})
}

// limitRow returns the row of key for the session, or nil. A row of another session counts as no row.
func (g *Gateway) limitRow(ctx context.Context, key, sessionID string) (*sessions.LimitWait, error) {
	w, err := g.Deps.Store.LimitWaitByKey(ctx, key)
	if err != nil || w == nil || w.SessionID != sessionID {
		return nil, err
	}
	return w, nil
}

// readOutside decodes the outside facts of a limit wait row or of a queued text. A text that does not parse gives one generic source.
func readOutside(s string) tools.OutsideFacts {
	var f tools.OutsideFacts
	if err := json.Unmarshal([]byte(s), &f); err != nil {
		return tools.OutsideFacts{Sources: []string{"limit_wait"}}
	}
	return f
}

// mergeOutside returns the JSON of the facts of a row and of f.
func mergeOutside(row string, f tools.OutsideFacts) string {
	// AddOutside keeps the limit of the number of hosts.
	env := &tools.Env{}
	tools.AddOutside(env, readOutside(row))
	tools.AddOutside(env, f)
	// An outside value that does not marshal is an empty object.
	out, err := json.Marshal(tools.Outside(env))
	if err != nil {
		return "{}"
	}
	return string(out)
}

// joinLimit returns the row after another turn got the limit l. ok is false when no wait is possible.
func joinLimit(w sessions.LimitWait, l provider.Limit, owner bool, f tools.OutsideFacts, now time.Time, max time.Duration) (next sessions.LimitWait, ok bool) {
	next, ok = w, true
	next.Outside = mergeOutside(w.Outside, f)
	switch {
	case owner:
		next.Continues = 0
	case w.State == sessions.LimitRunning && next.Continues > 0:
		// The continuation did not run.
		next.Continues--
	}
	// A running row has no turn after this one, so it waits again.
	next.State = sessions.LimitWaiting
	if !l.ResetAt.IsZero() {
		next, ok = planLimit(next, l, now, max)
	}
	if !ok || next.NextAt.After(now) {
		return next, ok
	}
	// A start that is due now makes the next tick try at once.
	next.Tries++
	// When a known reset passed and l names none, the time with no known reset starts at
	// that reset.
	if l.ResetAt.IsZero() && next.ResetAt.After(next.Since) && !next.ResetAt.After(now) {
		next.Since = next.ResetAt
	}
	return planLimit(next, l, now, max)
}

// endLimitWait applies an answer of the turn p to the row of its key.
func (g *Gateway) endLimitWait(ctx context.Context, p *pendingTurn, sess *sessions.Session) {
	key, dbCtx, log := p.in.Key, context.WithoutCancel(ctx), g.logger()
	w, err := g.limitRow(dbCtx, key, sess.ID)
	if err != nil {
		log.Warn("gateway: cannot read the limit wait", "key", key, "err", err.Error())
		return
	}
	if w == nil {
		return
	}
	var cause string
	switch {
	case p.limit != nil && p.limit.waitID == w.ID:
		cause = "answer"
	case p.isSender() && p.in.Owner:
		cause = "owner message"
	case w.State == sessions.LimitWaiting:
		// The provider works again, so the next tick starts the continuation.
		next := *w
		next.NextAt = nowFunc()
		if _, err := g.Deps.Store.ChangeLimitWait(dbCtx, *w, next); err != nil {
			log.Warn("gateway: cannot change the limit wait", "key", key, "err", err.Error())
		}
		return
	default:
		return
	}
	ok, err := g.Deps.Store.DeleteLimitWait(dbCtx, *w)
	if err != nil {
		log.Warn("gateway: cannot delete the limit wait", "key", key, "err", err.Error())
		return
	}
	if ok {
		log.Info("gateway: the limit wait ended", "key", key, "session", sess.ID, "cause", cause)
	}
}

// planLimit sets the entry, the reset time, and the next start of w from l. ok is false when no wait is possible.
func planLimit(w sessions.LimitWait, l provider.Limit, now time.Time, max time.Duration) (next sessions.LimitWait, ok bool) {
	w.Entry, w.ResetAt = l.Entry, l.ResetAt
	w.NextAt, ok = limitwait.Plan(limitwait.Input{ResetAt: l.ResetAt, Since: w.Since, Now: now,
		Busy: l.Busy, Tries: w.Tries, Max: max})
	return w, ok
}

// limitInfo returns the facts of the texts for the row w. The row does not store a busy
// limit or a free model, so the caller sets these two from the limit.
func (g *Gateway) limitInfo(w sessions.LimitWait) limitwait.Info {
	return limitwait.Info{Entry: w.Entry, ResetAt: w.ResetAt, Next: w.NextAt,
		End: limitwait.End(w.Since, g.Deps.limitWaitMax()), Now: nowFunc()}
}

// limitRef names the row w in the action of a button.
func limitRef(w sessions.LimitWait) string { return fmt.Sprintf("%d.%s", w.ID, w.Stamp) }

// limitCard returns a reply with the buttons of the wait w.
func limitCard(text string, w sessions.LimitWait) Reply {
	ref := limitRef(w)
	return Reply{Text: text, Buttons: [][]Button{
		{{Text: "❌ Cancel", Data: "/wait cancel " + ref}},
		{{Text: "▶ Try now", Data: "/wait now " + ref}},
	}}
}

// limitAskCard returns a reply with the one button that starts the stopped wait w again.
func limitAskCard(text, label string, w sessions.LimitWait) Reply {
	return Reply{Text: text, Buttons: [][]Button{{{Text: label, Data: "/wait ok " + limitRef(w)}}}}
}

// limitDone returns the error that Done of the renderer gets.
func (g *Gateway) limitDone(p *pendingTurn, sessionID string, res agent.TurnResult, err error) error {
	if limitTry(p, res, err) {
		// A try shows nothing.
		g.logger().Info("gateway: the continuation got no answer from the model", "key", p.in.Key, "session", sessionID)
		return silentErr(err)
	}
	if _, ok := provider.LimitOf(err); ok && p.in.Owner && g.Deps.limitWaitMax() > 0 {
		// limitStep sends the text later as a card.
		return pausedErr(err)
	}
	if text, ok := agent.LimitReply(err, nowFunc(), !p.in.Owner); ok {
		return &replyError{text: text, err: err}
	}
	return err
}

// limitErrorText returns the text of the limit err when no wait starts. It promises no
// continuation. For an error with no limit text, a group gets the short cause of RawErrorText.
func limitErrorText(err error, redact func(string) string, group bool) string {
	if text, ok := agent.LimitReply(err, nowFunc(), false); ok {
		return text
	}
	return "error: " + doneErrorText(err, redact, group)
}

// limitForce reports whether the turn p must also call the entries in a skip.
func (g *Gateway) limitForce(ctx context.Context, p *pendingTurn, sess *sessions.Session) bool {
	if !p.isSender() || !p.in.Owner || g.Deps.limitWaitMax() <= 0 {
		return false
	}
	w, err := g.limitRow(ctx, p.in.Key, sess.ID)
	if err != nil {
		g.logger().Warn("gateway: cannot read the limit wait", "key", p.in.Key, "err", err.Error())
	}
	if w != nil {
		return true
	}
	if g.Deps.Goals == nil {
		return false
	}
	st, ok, err := g.Deps.Goals.Load(ctx, sess.ID)
	if err != nil {
		g.logger().Warn("gateway: cannot read the goal for a limit wait", "key", p.in.Key, "err", err.Error())
		return false
	}
	return ok && st.LimitWaiting()
}

// sendLimit sends rep and binds its buttons to userID. It adds HintCommands when no button shows.
func (g *Gateway) sendLimit(ctx context.Context, key string, sess *sessions.Session, r Renderer, userID string, rep Reply) {
	bound := *sess
	bound.UserID = userID
	if _, ok := r.(ReplyRenderer); !ok && len(rep.Buttons) > 0 && (bound.Source != "telegram" || userID == "") {
		// The buttons go away, so that no later path adds the line again.
		rep.Text += "\n" + limitwait.HintCommands
		rep.Buttons = nil
	}
	g.sendReplyNotice(ctx, key, &bound, r, rep)
}

// limitRenderer returns the renderer for a card after the turn p, or nil for Deps.SendNotice.
func (g *Gateway) limitRenderer(p *pendingTurn, end turnEnd) Renderer {
	// Telegram binds a button to one user, and the renderer of a system turn can belong to
	// a member.
	if !p.isSender() && end.sess != nil && end.sess.Source == "telegram" && g.Deps.SendNotice != nil {
		return nil
	}
	return end.r
}
