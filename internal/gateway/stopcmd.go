package gateway

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"

	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

func init() {
	Register(Command{Name: "stop", Help: "Stop the running task", Run: cmdStop, WhileBusy: true, MemberOK: true, MemberOwnSession: true})
	Register(Command{Name: "steer", Help: "Guide the running task: /steer <text>", Run: cmdSteer, WhileBusy: true, MemberOK: true})
	Register(Command{Name: "now", Help: "Stop the task and run your waiting message now", Run: cmdNow, WhileBusy: true, MemberOK: true, MemberOwnSession: true})
}

// cmdStop stops the run of the key and ends its limit wait. The Stop hook of the channel
// sends the reply. With no hook, no task runs. "/stop keep" stops only the running task and
// keeps the queue. Other arguments do not change /stop.
func cmdStop(ctx context.Context, c *CommandCtx, args string) error {
	if strings.TrimSpace(args) == "keep" {
		stopKeep(ctx, c)
		return nil
	}
	if c.Hooks.Stop == nil {
		c.reply("%s", NoTaskReply)
		return nil
	}
	c.Hooks.Stop()
	return nil
}

// stopKeep runs the StopKeep hook and replies with the number of the waiting messages. For
// an owner, it also ends the limit wait of the key. With no running task, the reply then
// tells that the wait is cancelled.
func stopKeep(ctx context.Context, c *CommandCtx) {
	if c.Hooks.StopKeep == nil {
		c.reply("%s", NoTaskReply)
		return
	}
	stopped, waiting, paused := c.Hooks.StopKeep()
	// The stop comes first. A turn that stores a wait at the same moment then sees the stop.
	cancelled := c.Owner && c.Hooks.WaitCancel != nil && c.Hooks.WaitCancel(ctx, "")
	switch {
	case !stopped && cancelled:
		c.reply("%s", stopGoalText(limitwait.TextCancelled, paused))
	case !stopped:
		c.reply("%s", stopGoalText(NoTaskReply, paused))
	case waiting == 1:
		c.reply("%s", stopGoalText(stopKeepOneReply, paused))
	case waiting > 1:
		c.reply("%s", stopGoalText(stopKeepManyReply, paused))
	default:
		c.reply("%s", stopGoalText(StopReply, paused))
	}
}

// errGoalNotActive tells pauseGoal that the session has no active goal, so the update
// writes nothing.
var errGoalNotActive = errors.New("gateway: the goal is not active")

// pauseGoal pauses the goal of the session with reason when its status is active. A
// parked goal is active, so it pauses too, and its wait barrier is cleared. It returns
// false when the session has no active goal, or when d has no goal manager.
func pauseGoal(ctx context.Context, d *Deps, sessionID, reason string) (bool, error) {
	if d == nil || d.Goals == nil {
		return false, nil
	}
	_, err := d.Goals.Update(ctx, sessionID, func(st *goals.State, exists bool) error {
		if !exists || st.Status != goals.StatusActive {
			return errGoalNotActive
		}
		st.SetStatus(goals.StatusPaused, reason)
		st.ClearWait()
		return nil
	})
	// A wake timer of the goal stays. IsCurrent is false for the new epoch, so the timer
	// does nothing when it fires.
	switch {
	case errors.Is(err, errGoalNotActive):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, nil
}

// stopGoalText returns the reply to /stop or /stop keep. When a goal paused, a reply with
// no task becomes GoalPausedLine, and another reply gets GoalPausedLine as a new line.
func stopGoalText(reply string, paused bool) string {
	switch {
	case !paused:
		return reply
	case reply == NoTaskReply:
		return GoalPausedLine
	default:
		return reply + "\n" + GoalPausedLine
	}
}

// pauseGoalForStop pauses the active goal of sess for /stop and /stop keep, and removes
// the queued goal turns of key. A failure is logged, and the stop goes on.
func (g *Gateway) pauseGoalForStop(ctx context.Context, key string, sess *sessions.Session) bool {
	if g.Deps == nil || g.Deps.Goals == nil || sess == nil {
		return false
	}
	paused := pauseForStop(ctx, *g.Deps, sess.ID, g.logger())
	g.dropGoalTurns(key)
	return paused
}

// pauseForStop pauses the active goal of the session for /stop and /stop keep. It returns
// true when it paused a goal. A failure is logged, and the stop goes on.
func pauseForStop(ctx context.Context, d Deps, sessionID string, log *slog.Logger) bool {
	paused, err := pauseGoal(ctx, &d, sessionID, ReasonStopped)
	if err != nil {
		log.Warn("gateway: cannot pause the goal for /stop", "session", sessionID, "err", err.Error())
	}
	return paused
}

// cmdSteer gives the text to the Steer hook of the channel, which sends the reply.
func cmdSteer(_ context.Context, c *CommandCtx, args string) error {
	text := strings.TrimSpace(args)
	if text == "" {
		c.reply("%s", steerUsage)
		return nil
	}
	if c.Hooks.Steer == nil {
		c.reply("%s", NoTaskReply)
		return nil
	}
	c.Hooks.Steer(text)
	return nil
}

// cmdNow stops the running task and runs the waiting messages of the sender at once. The
// argument is the number of the turn of the button. With no number, /now acts on the
// current turn. Each reply edits the message of the pressed button.
func cmdNow(_ context.Context, c *CommandCtx, args string) error {
	turn, err := strconv.Atoi(strings.TrimSpace(args))
	if err != nil || turn < 0 {
		turn = 0
	}
	if c.Hooks.Now == nil {
		c.send(Reply{Text: nowNothingReply, Edit: true})
		return nil
	}
	took, waiting, stopping := c.Hooks.Now(turn)
	switch {
	case stopping:
		// A command during the stop of the gateway gets no reply.
	case !took:
		c.send(Reply{Text: nowNothingReply, Edit: true})
	case waiting > 1:
		c.send(Reply{Text: nowManyReply, Edit: true})
	default:
		c.send(Reply{Text: nowOneReply, Edit: true})
	}
	return nil
}

// steerCommand runs /steer text for the key of in. With a run, the text goes into the
// run. While the agent starts, the text waits for the next turn. With no run, the text
// runs as a normal message: the returned rest runs its turn. A member text of a shared
// session does not go into an owner turn: it takes the path of a normal message and waits
// as a member turn. Its reply has no busy limit.
func (g *Gateway) steerCommand(ctx context.Context, in Inbound, newRenderer func() Renderer, r Renderer, text string) (rest func() error) {
	rest = func() error { return nil }
	m := textTurn(in, text, in.Owner)
	g.mu.Lock()
	ks := g.key(in.Key)
	if !ks.busy {
		g.mu.Unlock()
		return g.acceptMessage(ctx, m, newRenderer)
	}
	if rs := ks.running; rs != nil && memberIntoOwnerRun(rs, in) {
		g.mu.Unlock()
		return g.acceptMessage(ctx, m, newRenderer)
	}
	if rs := ks.running; rs.steerOpenLocked(g.stopping.Load()) {
		if seq, ok := rs.Steer.PushSeq(text); ok {
			addSteerSenderLocked(rs, seq, senderOf(in), in.Owner)
			if in.Owner {
				g.addOwnerSteerLocked(rs.SessionID, text)
			}
			// The /steer ack has no busy limit, so its slot has no mark.
			slot := &ackSlot{kind: ackSteer, seq: seq}
			rs.steerAcks = append(rs.steerAcks, slot)
			turn := ks.currentTurn()
			g.mu.Unlock()
			g.sendAckFor(slot, SteerAck, turn, in, r)
			return rest
		}
	}
	if g.stopping.Load() {
		g.mu.Unlock()
		return func() error { return ErrStopping }
	}
	ad := g.admitLocked(ks, &pendingTurn{in: m, newRenderer: newRenderer}, 0)
	g.mu.Unlock()
	ad.after()
	r.Ack(SteerStartingReply)
	return rest
}

// queuePolicy tells haltLocked what to do with the queue of the key.
type queuePolicy int

const (
	// queueDrop drops the queued turns and cancels the background work of the key.
	queueDrop queuePolicy = iota
	// queueKeep keeps the queued turns. The end of the stopped turn runs the next one.
	queueKeep
	// queueFront keeps the queued turns and puts one turn in front of them.
	queueFront
)

// haltLocked stops the run of key under g.mu, which the caller holds. It marks the
// current turn, sets the stop flag of the run, and changes the queue by q. For queueFront,
// front goes to the head of the queue when it is not nil. It does not unlock g.mu and it
// does not touch the debouncer. The returned after runs the effects that need no lock, and
// the caller runs it after the unlock. It is never nil.
func (g *Gateway) haltLocked(ks *keyState, key string, q queuePolicy, front *pendingTurn) (after func()) {
	var workCancel context.CancelFunc
	if cur := ks.current; cur != nil {
		// A stop after /now or /stop keep also drops the steer that the turn holds. For
		// queueKeep and queueFront, a turn that starts now runs no agent, and the steer
		// that the turn holds becomes the next turn.
		// A second halt keeps stopDropped. /stop ends the wait of a continuation after it
		// stops the turn, and that halt must not keep the steer of the turn.
		if q == queueDrop {
			cur.setStop(stopDropped)
		} else if cur.stop != stopDropped {
			cur.setStop(stopTookOver)
		}
		workCancel = cur.cancel
	}
	rs := ks.running
	var stepCancel context.CancelFunc
	if rs != nil {
		rs.stopped = true
		stepCancel = rs.StepCancel
	}
	var dropped []*pendingTurn
	var closes []ackClose
	switch q {
	case queueDrop:
		dropped = ks.queue
		ks.queue = nil
		for _, p := range dropped {
			p.setStop(stopDropped)
			closes = append(closes, g.releaseAckLocked(p, NotSentAck))
			closes = append(closes, g.releaseSteerAcksLocked(p, NotSentAck)...)
		}
		if len(dropped) > 0 {
			g.queueChangedLocked(key)
		}
	case queueFront:
		if front != nil {
			ks.queue = append([]*pendingTurn{front}, ks.queue...)
			g.queueChangedLocked(key)
		}
	}
	// A stopped turn does not continue after a restart. For queueKeep and queueFront, the
	// next queued turn writes the marker again when it starts.
	op := g.markerRemoveOp(ks, key)
	return func() {
		g.sendMarker(op)
		for _, c := range closes {
			c.run()
		}
		for _, p := range dropped {
			if p.ready != nil {
				close(p.ready)
			}
		}
		if rs != nil {
			rs.Cancel()
		}
		// This ends the judge call and the gates of a running goal step.
		if stepCancel != nil {
			stepCancel()
		}
		// This ends the draft call of /goal draft, so the key does not wait for the model.
		if workCancel != nil {
			workCancel()
		}
		if q == queueDrop && g.Deps.CancelKey != nil {
			g.Deps.CancelKey(key)
		}
	}
}

// stopKey stops the run of key, drops its queued messages and its merged busy text, and
// cancels its background work. It returns false when the key had no run.
func (g *Gateway) stopKey(key string) bool {
	g.debouncer().Drop(key)
	g.mu.Lock()
	ks := g.key(key)
	had := ks.current != nil || ks.running != nil
	dropped := len(ks.queue)
	after := g.haltLocked(ks, key, queueDrop, nil)
	g.mu.Unlock()
	after()
	if had {
		g.logger().Info("gateway: the run is stopped", "key", key, "dropped", dropped)
	}
	return had
}

// stopKeepQueue stops the run of key and drops its merged busy text, but it keeps the queue.
// The end of the stopped turn gives the key to the next queued message. It does not cancel
// the background work of the key. It returns false when the key had no run, and the number
// of the queued messages that will run. A queued continuation of a limit wait does not
// count, because the end of the wait removes it.
func (g *Gateway) stopKeepQueue(key string) (stopped bool, waiting int) {
	g.debouncer().Drop(key)
	g.mu.Lock()
	ks := g.key(key)
	stopped = ks.current != nil || ks.running != nil
	for _, p := range ks.queue {
		// next drops a queued slash command, so it does not count.
		if !isCommandText(p.in) && p.kind != turnLimit {
			waiting++
		}
	}
	after := g.haltLocked(ks, key, queueKeep, nil)
	g.mu.Unlock()
	after()
	if stopped {
		g.logger().Info("gateway: the run is stopped, the queue stays", "key", key, "waiting", waiting)
	}
	return stopped, waiting
}

// takeOver stops the turn of key and runs the waiting messages of the sender at once. A
// turn above 0 must still hold the key, else nothing changes. The waiting steer text and
// the merged busy text become the next turn, before the queue. Queued slash commands and
// EnqueueAs turns do not count, and they stay in their place. took is false when the turn
// was already stopped, or when no message of the sender waits, and then nothing changes.
// waiting is the number of the turns that wait now. stopping is true when the gateway
// stops, and then nothing changes. msgID is the message ID of the pressed button, or 0. The
// open busy ack of that message closes with no edit, because the /now reply goes into that
// message.
func (g *Gateway) takeOver(key string, turn, msgID int) (took bool, waiting int, stopping bool) {
	g.mu.Lock()
	if g.stopping.Load() {
		// BeginStopping saved the steer queue and the queue in the marker.
		g.mu.Unlock()
		return false, 0, true
	}
	ks := g.key(key)
	// The /now reply goes into the tapped message. The tapped ack closes with no edit only
	// when /now takes the turn. When /now takes nothing, the ack stays open, so a later
	// outcome can still edit it.
	tapped := tappedSlotLocked(ks, msgID)
	var tappedClose ackClose
	// Each return unlocks g.mu first, so the deferred run comes after the unlock.
	defer func() { tappedClose.run() }()
	cur := ks.current
	// A turn that /stop, /stop keep, or an earlier /now stopped does not go on, and its
	// end already applies the rule for its steer.
	if !ks.busy || cur == nil || cur.dropped() || turn > 0 && turn != cur.turn {
		g.mu.Unlock()
		return false, 0, false
	}
	// The agent drains the steer queue without g.mu, so the decision uses the drained text.
	var parts []string
	var drained uint64
	var sender textSender
	rs := ks.running
	if rs != nil {
		if s, seq := rs.Steer.DrainSeq(); s != "" {
			parts = append(parts, s)
			drained = seq
			takeSteerSendersLocked(rs, seq, &sender)
		}
	}
	if s, id, owner := g.debouncerLocked().TakeFrom(key); s != "" {
		parts = append(parts, s)
		sender.add(id, owner)
	}
	text := strings.Join(parts, "\n")
	waiting = senderQueued(ks)
	if text == "" && waiting == 0 {
		g.mu.Unlock()
		return false, 0, false
	}
	tappedClose = g.closeSlotLocked(tapped, "")
	var moved *pendingTurn
	if text != "" {
		// The text gets a sender only when all of its parts come from one sender. It is an
		// owner text only when each part is an owner text.
		in := textTurn(withSender(cur.in, sender.id()), text, sender.owner())
		// The agent cannot read the drained text now. Its steer acks move with the text, so
		// the start, the drop, or a restart of the new message closes them.
		moved = &pendingTurn{in: in, newRenderer: cur.newRenderer, steerAcks: takeSteerAcksLocked(rs, drained)}
		waiting++
	}
	after := g.haltLocked(ks, key, queueFront, moved)
	g.mu.Unlock()
	after()
	g.logger().Info("gateway: the run is stopped, and the waiting messages run now", "key", key, "waiting", waiting)
	return true, waiting, false
}
