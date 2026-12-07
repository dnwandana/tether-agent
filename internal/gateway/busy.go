package gateway

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/dnwandana/tether-agent/internal/goals"
)

// maxQueuedMessages is the maximum number of messages of the sender that wait in the queue
// of one key (senderQueued). Each one keeps its text and its images until its turn. The
// limit applies only to a new message in acceptMessage. A path that moves or keeps a text
// that the sender already sent does not check it: flushBusyText, /steer before the start,
// the text that /now moves, the leftover steer, and the resume path. The const is the
// fallback when gateway.max_queued_messages is not set.
const maxQueuedMessages = 20

// The busy texts of Tether Agent, in Markdown. A busy ack is one plain line.
const (
	SteerAck           = "↪️ Got it. I'll do this after the current step."
	QueueAck           = "⏳ Queued. I'll answer after the current task."
	QueueFullReply     = "⛔ **Queue full**\nThe message is not saved. Wait for the current task, or send /stop."
	StopReply          = "⏹ **Stopped**\nThe session is safe. Send a message to continue."
	NoTaskReply        = "💤 **No task to stop**"
	SteerStartingReply = "⏩ **Note saved**\nThe agent did not start yet. It reads the note at the start of the task."
	steerUsage         = "⏩ **Send a note with the command**\nExample: `/steer also check the error log`"
	// stopKeepOneReply and stopKeepManyReply are the replies to /stop keep while messages wait.
	stopKeepOneReply  = "⏹ **Stopped**\nThe waiting message runs now."
	stopKeepManyReply = "⏹ **Stopped**\nThe waiting messages run now, one at a time."
	// nowOneReply, nowManyReply, and nowNothingReply are the replies to /now.
	nowOneReply     = "⚡ Taking over. The current answer stopped."
	nowManyReply    = "⚡ Taking over. The current answer stopped. The waiting messages run now, one at a time."
	nowNothingReply = "✅ Nothing waits. The agent already has your message."
	// SteerReadAck, SteerLaterAck, and NotSentAck replace a steer ack when the steer is over.
	SteerReadAck  = "✅ The agent read your note."
	SteerLaterAck = "↪️ The task ended first. Your note runs as a new message."
	NotSentAck    = "⏹ Not sent. The task stopped."
	// QueueStartedAck replaces a queue ack when the last message that it covers starts.
	QueueStartedAck = "▶️ The agent works on your message now."
)

// GoalPausedLine goes after the reply to /stop and /stop keep when they pause a goal.
const GoalPausedLine = "⏸ Goal paused. Use /goal resume to continue."

// GoalBusyLine goes after BusyCommandReply when the key has an active goal. The key stays
// busy from one goal turn to the next.
const GoalBusyLine = "A goal runs. Send /goal pause first."

// The paused reasons of the goal code. The session and chat reasons live in goals, so the
// status text can read them.
const (
	ReasonStopped        = "stopped by /stop"
	ReasonSessionChanged = goals.ReasonSessionChanged
	ReasonChatEnded      = goals.ReasonChatEnded
	ReasonLoop           = "the turn crashed the gateway 3 times"
)

// stopButton is on the reply to a command that cannot run during a task. It runs /stop.
var stopButton = []Button{{Text: "⏹ Stop the task", Data: "/stop"}}

// canNow reports whether the sender of in can use /now. /now changes the session, so it is
// owner-only for a member in a shared session.
func canNow(in Inbound) bool { return in.Owner || !in.Shared }

// nowButton returns the button of the busy replies. It runs /now for the turn of the reply,
// so a tap on the reply of an old turn does nothing.
func nowButton(turn int) []Button {
	return []Button{{Text: "⚡ Do this now", Data: fmt.Sprintf("/now %d", turn)}}
}

const (
	// busyAckEvery is the minimum time between two busy acks of one kind in one session
	// (Hermes).
	busyAckEvery = 30 * time.Second
	// debounceWindow and debounceHardCap merge the busy texts of a key (Hermes). They are the
	// fallbacks when gateway.debounce_s and gateway.debounce_max_s are not set.
	debounceWindow  = 350 * time.Millisecond
	debounceHardCap = time.Second
)

// memberIntoOwnerRun reports whether in is a member text of a shared session and rs is an
// owner turn. Such a text must not run with the owner tools and the owner grants of the
// running turn.
func memberIntoOwnerRun(rs *RunState, in Inbound) bool {
	return in.Shared && !in.Owner && rs.owner
}

// flushBusyText handles the merged busy text of a key. It steers the text into the run,
// or queues it for the next turn. When the key is free again, it starts a turn.
func (g *Gateway) flushBusyText(ctx context.Context, in Inbound, newRenderer func() Renderer) {
	g.mu.Lock()
	if g.stoppingLocked(in.Key) {
		return
	}
	ks := g.key(in.Key)
	p := &pendingTurn{in: in, newRenderer: newRenderer}
	ad := g.admitLocked(ks, p, g.Deps.queueLimit())
	if ad.outcome == admitClaimed {
		g.start(ctx, p)
	}
	g.mu.Unlock()
	ad.after()
}

// lastMemberText returns the last waiting turn of ks when it is a plain member text of
// the sender of in. Otherwise it returns nil. g.mu must be held.
func lastMemberText(ks *keyState, in Inbound) *pendingTurn {
	if len(ks.queue) == 0 {
		return nil
	}
	p := ks.queue[len(ks.queue)-1]
	if !p.isSender() || p.dropped() || p.handed || !steerable(p.in) ||
		!p.in.Shared || p.in.Owner || senderOf(p.in) != senderOf(in) {
		return nil
	}
	return p
}

// steerable reports whether in is a plain text that can go into a run as a steer. A
// slash text is never a steer.
func steerable(in Inbound) bool {
	return in.IsText && len(in.Images) == 0 && len(in.Files) == 0 &&
		strings.TrimSpace(in.Text) != "" && !in.Slash && !isCommandText(in)
}

// isCommandText reports whether the text of in is a slash command that the queue drops.
// A marked slash text (Inbound.Slash) is a message.
func isCommandText(in Inbound) bool {
	if in.Slash {
		return false
	}
	_, _, ok := IsCommand(in.Text)
	return ok
}

// senderQueued returns the number of messages of the sender in the queue of ks. A system
// entry does not count. A slash command does not count, because next drops it. The caller
// holds g.mu.
func senderQueued(ks *keyState) int {
	n := 0
	for _, p := range ks.queue {
		if p.isSender() && !isCommandText(p.in) {
			n++
		}
	}
	return n
}

func (g *Gateway) clock() time.Time {
	if g.now != nil {
		return g.now()
	}
	return time.Now()
}

// queueLimit returns gateway.max_queued_messages, or maxQueuedMessages when the key is not
// set. It accepts a nil Deps and a nil Cfg.
func (d *Deps) queueLimit() int {
	if d != nil && d.Cfg != nil && d.Cfg.Gateway.MaxQueuedMessages > 0 {
		return d.Cfg.Gateway.MaxQueuedMessages
	}
	return maxQueuedMessages
}

// debounceTimes returns the window and the hard cap from gateway.debounce_s and
// gateway.debounce_max_s. A value that is not set gives debounceWindow or debounceHardCap.
// It accepts a nil Deps and a nil Cfg.
func (d *Deps) debounceTimes() (window, hardCap time.Duration) {
	window, hardCap = debounceWindow, debounceHardCap
	if d == nil || d.Cfg == nil {
		return window, hardCap
	}
	if f := d.Cfg.Gateway.DebounceS; f > 0 {
		window = time.Duration(f * float64(time.Second))
	}
	if f := d.Cfg.Gateway.DebounceMaxS; f > 0 {
		hardCap = time.Duration(f * float64(time.Second))
	}
	return window, hardCap
}

func (g *Gateway) debouncer() *Debouncer {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.debouncerLocked()
}

// debouncerLocked is debouncer for a caller that holds g.mu.
func (g *Gateway) debouncerLocked() *Debouncer {
	if g.debounce == nil {
		g.debounce = NewDebouncer(g.Deps.debounceTimes())
	}
	return g.debounce
}
