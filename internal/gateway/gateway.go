package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// Target is the place where a channel sends a message.
type Target struct {
	Source, ChatID, ThreadID string
}

// Button is one button of an inline keyboard.
type Button struct {
	Text, Data string
}

// Outbound is one message to a channel.
type Outbound struct {
	Text     string
	Files    []string
	Keyboard [][]Button
	ReplyTo  string
	// Raw skips the outbound scan of the channel. The owner chose to post the full text.
	Raw bool
	// NoSound sends the message and its files with no sound.
	NoSound bool
}

// Channel is a source of inbound messages and a place to send answers.
type Channel interface {
	Name() string
	// Run is the receive loop. It calls gw.Handle for each inbound message.
	Run(ctx context.Context, gw *Gateway) error
	// Send sends text, files, or a keyboard.
	Send(ctx context.Context, to Target, msg Outbound) error
}

// InflightChannel is a Channel that prepares an inbound message before it calls Submit, for
// example with a media download or speech to text. Inflight returns the number of messages
// that the channel received and did not submit yet. The channel must count a message until
// Submit returns. Wait waits for these messages.
type InflightChannel interface {
	Channel
	Inflight() int
}

// Inbound is one message from a channel.
type Inbound struct {
	// Key is the session key of the message.
	Key                                              string
	Source, ChatID, ThreadID, UserID, UserName, Text string
	Images                                           []provider.Image
	Files                                            []string
	IsText                                           bool
	// Target is the place of the answer.
	Target Target
	// ButtonMsgID is the message ID of the pressed button, or 0 for a typed message.
	ButtonMsgID int
	// Owner is true when the sender is an owner. The channel sets it. A member runs only the
	// commands with MemberOK.
	Owner bool
	// Shared is true when all users of the chat or the topic share the session of Key.
	Shared bool
	// SenderID is the user ID of the sender. The channel sets it. It stays set when the
	// channel clears UserID for a shared session, so a prompt of the turn binds to the
	// sender. When it is "", the turn uses UserID (senderOf).
	SenderID string
	// Slash is true when the sender typed a slash command that is not a built-in and not a
	// reserved name. The gateway treats the text as a message. Deps.Turn runs the skill of
	// the command at the start of the turn.
	Slash bool
}

// Renderer shows one turn on a channel. The channel builds one for each turn.
type Renderer interface {
	agent.Sink
	// Done receives the final text of the turn and its error.
	Done(final string, err error)
	// Ack sends a short text at once, for example a command reply.
	Ack(text string)
	// AckReplyHandle sends a reply with buttons and returns a handle to edit it later. The
	// handle is nil when the renderer cannot edit a sent reply.
	AckReplyHandle(r Reply) AckHandle
	// GoalLine shows the goal line of a continuation turn before the agent starts, for
	// example as the first line of the status bubble.
	GoalLine(line string)
	// TurnContext receives the context of the turn before the turn starts. The context
	// ends at /stop and at the end of the turn, so the renderer can end a wait of its own.
	TurnContext(ctx context.Context)
	// SetSession receives the id of the session of the turn before the agent starts. A
	// channel uses it to find the handle values of the session for its outbound scan.
	SetSession(id string)
}

// NopRenderer gives the four turn hooks of Renderer with no effect. Embed it in a renderer
// that has no use for them. Its AckReplyHandle sends nothing.
type NopRenderer struct{}

// AckReplyHandle sends nothing and returns nil.
func (NopRenderer) AckReplyHandle(Reply) AckHandle { return nil }

// GoalLine does nothing.
func (NopRenderer) GoalLine(string) {}

// TurnContext does nothing.
func (NopRenderer) TurnContext(context.Context) {}

// SetSession does nothing.
func (NopRenderer) SetSession(string) {}

// ReplyRenderer is a capability of a Renderer: it shows buttons and rich messages. The
// gateway checks it by type, for example in sendCard. The CLI and sendRenderer do not have it.
type ReplyRenderer interface{ AckReply(r Reply) }

// SilentAcker is a capability of a Renderer: it sends a text with no sound. sendCard uses it
// for a change line when the renderer has no AckReply.
type SilentAcker interface{ AckSilent(text string) }

// AckHandle edits a busy ack that was sent.
type AckHandle interface {
	// MsgID returns the message ID of the ack.
	MsgID() int
	// Close edits the ack to text and removes its buttons. It runs once and does not
	// block. The channel closes when the edit ends. Close("") closes with no edit.
	Close(text string) <-chan struct{}
}

// RunState describes the running turn of a key.
type RunState struct {
	// Cancel stops the turn (/stop).
	Cancel context.CancelFunc
	// Steer receives the guidance for the running turn.
	Steer   *agent.SteerQueue
	Started time.Time
	// SessionID is the session of the turn. The busy acks are limited per session.
	SessionID string
	// StepCancel ends the after-turn step of the run: the judge call and the gates. It is
	// nil when no step runs. Gateway.mu guards it.
	StepCancel context.CancelFunc

	// ended is true after the turn returned, and stopped is true after /stop. A run in
	// either state takes no steer. Gateway.mu guards both.
	ended, stopped bool
	// owner is the owner flag of the turn. In a shared session, a member text does not
	// steer an owner turn. It does not change while the run lives.
	owner bool
	// steerAcks holds the steer acks of the run that are not closed. Gateway.mu guards it.
	steerAcks []*ackSlot
	// steerSenders holds the senders of the steer texts that the agent did not read.
	// Gateway.mu guards it.
	steerSenders []steerSender
}

// Gateway routes the inbound messages of all channels to the agent. It runs one turn for
// each key at a time, and it queues the other messages of a busy key.
type Gateway struct {
	Deps     *Deps
	Channels map[string]Channel
	Log      *slog.Logger

	// mu guards keys. A holder of mu can take Debouncer.mu, but the Debouncer never takes
	// mu, so the two locks cannot deadlock.
	mu   sync.Mutex
	keys map[string]*keyState
	// active counts the turns that run or are about to run, for a graceful stop.
	active atomic.Int64
	// now is the clock of the busy acks. Nil uses time.Now.
	now func() time.Time
	// debounce merges the busy texts of a key. Nil uses 350 ms and a hard cap of 1 s.
	debounce *Debouncer
	// lastAck holds one mark for each session and ack kind: the turn, the time, and the slot
	// of the last busy ack. Each new turn resets the limit.
	lastAck map[ackKey]ackMark
	// markers writes the turn markers of the busy keys. Use markerW.
	markers    *markerWriter
	markerOnce sync.Once
	// stopping is set by BeginStopping, under mu. Then the gateway takes no new work, and
	// no queued turn starts.
	stopping atomic.Bool
	// statusOff is set by StopStarted. Then ShowStatus sends no new status message and no
	// running edit, so no status message comes after the stop notice.
	statusOff atomic.Bool
	// waker wakes the parked goals. Use GoalWaker.
	waker     *GoalWaker
	wakerOnce sync.Once
	// onQueue is the queue hook. Gateway.mu guards it.
	onQueue func(key string)
	// ownerSteers holds, for each session id, the steer texts that an owner sent since the
	// last user row or the last new goal of the owner. ownerSteerSeq counts the changes. mu guards both.
	ownerSteers   map[string]*ownerSteerLog
	ownerSteerSeq int64
	// limitRestarted holds the keys whose continuation a restart cut. RecoverLimits sets it
	// before the first turn, so it needs no lock.
	limitRestarted map[string]bool
}

// ackMark is the turn, the time, and the slot of the last busy ack of one kind in a session.
type ackMark struct {
	turn int
	at   time.Time
	slot *ackSlot
}

// keyState is the state of one session key. Gateway.mu guards it.
type keyState struct {
	// busy is true from the start of a turn until the queue is empty. running is set
	// while the agent runs.
	busy    bool
	running *RunState
	// current is the message that owns the key: the turn that runs or starts.
	current *pendingTurn
	// turns counts the turns that took the key. The number of the current turn is
	// current.turn.
	turns int
	// queue holds the messages that wait for the key, in order.
	queue []*pendingTurn
	// last is the route of the newest message of the key (routeOf) and its renderer
	// factory, for EnqueueAs.
	last         Inbound
	lastRenderer func() Renderer
	// markerSession is the session id of the marker of the key. It is empty until the turn
	// has its session, and again after the marker is removed. markerSeq counts the marker
	// ops of the key, so the writer can skip an old op.
	markerSession string
	markerSeq     uint64
}

// turnKind tells who started a pendingTurn.
type turnKind int

const (
	// turnSender is a message of the sender.
	turnSender turnKind = iota
	// turnSystem is a turn from EnqueueAs, for example a batch result or a resume note.
	turnSystem
	// turnGoal is a turn from the goal loop. It is also a system turn.
	turnGoal
	// turnLimit continues a turn that stopped at a limit. It is also a system turn.
	turnLimit
)

// stopMark tells how /stop, /new, /now, or the slash command rule ended a pendingTurn.
type stopMark int

const (
	// stopNone means no stop touched the turn.
	stopNone stopMark = iota
	// stopDropped means a stop dropped the message.
	stopDropped
	// stopTookOver means /now or /stop keep stopped the turn. It also counts as dropped.
	stopTookOver
)

// pendingTurn is one queued message. ready is closed when the message can run. A
// synthetic turn (EnqueueAs, a pending steer) has no ready channel: the gateway starts it.
type pendingTurn struct {
	in          Inbound
	newRenderer func() Renderer
	ready       chan struct{}
	// handed is true when next gave the key to the message. Then the message counts in
	// Gateway.active, and its waiter must run it, so the key goes on. Gateway.mu guards it.
	handed bool
	// turn is the number of the turn of the message in its key. It is 0 until the message
	// takes the key. Gateway.mu guards it.
	turn int
	// ack is the queue ack slot that covers the message, or nil. Gateway.mu guards it.
	ack *ackSlot
	// steerAcks are the open steer acks of the steer text that /now moved into this
	// message. Gateway.mu guards it.
	steerAcks []*ackSlot
	// kind tells who started the turn. It is set when the turn is made. A system turn (a
	// batch result or a resume note) and a goal turn do not count as a waiting message of
	// the sender for the queue limit and for /now.
	kind turnKind
	// stop tells how a stop ended the turn. stopDropped is set by /stop, /new, or the slash
	// command rule. stopTookOver is set by /now or /stop keep, and then the end of the turn
	// keeps its steer. Gateway.mu guards it.
	stop stopMark
	// cancel ends the work of a message that holds the key with no agent run, for example
	// the call of /goal draft. /stop calls it, so the key is free at once. It is nil for
	// other messages. Gateway.mu guards it.
	cancel context.CancelFunc
	// goalSession is the session of the goal.
	goalSession string
	// goalEpoch is the goal epoch when the turn was queued.
	goalEpoch int64
	// goalLine is the first line of the status bubble of the turn, or "".
	goalLine string
	// goalStart is true for the first turn of a goal that the owner set.
	goalStart bool
	// goalOutside holds the outside facts that the turn starts with: the facts of the goal, for
	// a goal turn and for a turn that a restart resumes, or the facts of the caller of EnqueueAs.
	// A turn after a usage limit uses the facts of limit.
	goalOutside tools.OutsideFacts
	// limit marks a continuation after a usage limit. It is nil for other turns.
	limit *limitRun
	// force makes the turn also try the entries that the chain skips, for example for a
	// message of the owner on a key with a wait. A continuation does this without the flag.
	force bool
}

// isSender is true for a message of the sender.
func (p *pendingTurn) isSender() bool { return p.kind == turnSender }

// isGoal is true for a turn from the goal loop.
func (p *pendingTurn) isGoal() bool { return p.kind == turnGoal }

// dropped is true when a stop dropped the message. Gateway.mu guards it.
func (p *pendingTurn) dropped() bool { return p.stop != stopNone }

// tookOver is true when /now or /stop keep stopped the turn. Gateway.mu guards it.
func (p *pendingTurn) tookOver() bool { return p.stop == stopTookOver }

// setStop records the stop mark. Gateway.mu guards it.
func (p *pendingTurn) setStop(m stopMark) { p.stop = m }

// take gives the key to p and gives p the next turn number. The caller holds Gateway.mu
// and sets busy.
func (ks *keyState) take(p *pendingTurn) {
	ks.turns++
	p.turn = ks.turns
	ks.current = p
}

// claim sets the key busy and gives it to p. The caller holds Gateway.mu.
func (ks *keyState) claim(p *pendingTurn) {
	ks.busy = true
	ks.take(p)
}

// steerOpenLocked reports whether a steer text can go into the run rs. It is false when the
// gateway stops, when rs has no steer queue yet, or when the run ended or stopped. It
// accepts a nil rs. The caller holds Gateway.mu.
func (rs *RunState) steerOpenLocked(stopping bool) bool {
	return !stopping && rs != nil && rs.Steer != nil && !rs.ended && !rs.stopped
}

// currentTurn returns the number of the turn that holds the key, or 0 when no message
// holds it. The caller holds Gateway.mu.
func (ks *keyState) currentTurn() int {
	if ks.current == nil {
		return 0
	}
	return ks.current.turn
}

// currentTurn returns the number of the turn that holds key, or 0 when no message holds it.
func (g *Gateway) currentTurn(key string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	if ks := g.keys[key]; ks != nil {
		return ks.currentTurn()
	}
	return 0
}

// Handle routes one inbound message. A slash command from the command table runs at once.
// While the key is busy, only a command with WhileBusy runs; another command gets
// BusyCommandReply (Hermes). A slow command takes its key, and its rest runs the command.
// Its replies go to Renderer.Ack. Other text runs one agent
// turn. When the key is busy, a text goes into the running turn as a steer,
// and other messages wait for their turn. Handle returns when the turn of this message
// ends, or at once for a steer. Channels call it from their own goroutine.
func (g *Gateway) Handle(ctx context.Context, in Inbound, newRenderer func() Renderer) error {
	return g.accept(ctx, in, newRenderer)()
}

// Submit routes in like Handle, but it does not wait for the turn. It returns when the
// gateway has taken the message: the command ran, a slow command took its key, the text
// went to the steer debouncer, the message is in the queue of the key, or its turn owns the
// key. The wait in the queue, the work of a slow command, and the turn go on in a new
// goroutine, and then done (when not nil) gets the result of Handle. A channel that calls
// Submit for the messages of one chat one after the other keeps their order, and a long
// turn does not block the next message. While the gateway stops, done gets ErrStopping at
// once.
func (g *Gateway) Submit(ctx context.Context, in Inbound, newRenderer func() Renderer, done func(error)) {
	if g.stopping.Load() {
		if done != nil {
			done(ErrStopping)
		}
		return
	}
	g.active.Add(1)
	rest := g.accept(ctx, in, newRenderer)
	go func() {
		defer g.active.Add(-1)
		err := rest()
		if done != nil {
			done(err)
		}
	}()
}

// accept does the part of Handle that must keep the order of the messages of a key. It
// returns the rest: the wait in the queue and the turn.
func (g *Gateway) accept(ctx context.Context, in Inbound, newRenderer func() Renderer) (rest func() error) {
	if name, args, ok := IsCommand(in.Text); ok {
		if cmd, ok := lookupCommand(name); ok {
			return g.runCommand(ctx, in, newRenderer, cmd, args)
		}
	}
	// The check reads no skill folder. Deps.Turn resolves the skill when the turn starts.
	in.Slash = SlashCandidate(in.Text)
	return g.acceptMessage(ctx, in, newRenderer)
}

// acceptMessage takes in: it gives the free key to in, steers in into the busy key, or
// queues in. It returns the rest, which waits in the queue and runs the turn. While the
// gateway stops, the rest returns ErrStopping.
func (g *Gateway) acceptMessage(ctx context.Context, in Inbound, newRenderer func() Renderer) (rest func() error) {
	g.mu.Lock()
	if g.stopping.Load() {
		g.mu.Unlock()
		return func() error { return ErrStopping }
	}
	ks := g.key(in.Key)
	ks.last, ks.lastRenderer = routeOf(in), newRenderer
	if ks.busy && steerable(in) {
		// Several texts in a short time become one steer (Hermes debounce). The text goes
		// in under g.mu, so BeginStopping either takes it or refuses it.
		// The merged text gets a sender only when all of its texts come from one sender. It
		// is an owner text only when each text comes from an owner.
		g.debouncerLocked().AddFrom(in.Key, senderOf(in), in.Text, in.Owner, func(merged, sender string, owner bool) {
			m := withSender(in, sender)
			m.Owner = owner
			m.Text = merged
			g.flushBusyText(ctx, m, newRenderer)
		})
		g.mu.Unlock()
		return func() error { return nil }
	}
	p := &pendingTurn{in: in, newRenderer: newRenderer}
	if ks.busy {
		p.ready = make(chan struct{})
	}
	ad := g.admitLocked(ks, p, g.Deps.queueLimit())
	if ad.outcome == admitClaimed {
		// The turn counts as active from now, so Wait does not miss it.
		g.active.Add(1)
	}
	g.mu.Unlock()
	ad.after()
	switch ad.outcome {
	case admitClaimed:
		return func() error {
			defer g.active.Add(-1)
			g.run(ctx, p)
			return nil
		}
	case admitFull:
		return func() error { return nil }
	}
	return func() error {
		select {
		case <-p.ready:
		case <-ctx.Done():
			g.mu.Lock()
			for i, q := range ks.queue {
				if q == p {
					ks.queue = slices.Delete(ks.queue, i, i+1)
					g.queueChangedLocked(in.Key)
					// While the gateway stops, BeginStopping owns the ack.
					var left ackClose
					if !g.stopping.Load() {
						left = g.releaseAckLocked(p, NotSentAck)
					}
					op := g.markerUpsertOp(ks, in.Key)
					g.mu.Unlock()
					g.sendMarker(op)
					left.run()
					return ctx.Err()
				}
			}
			g.mu.Unlock()
			// The key was given to this message at the same time. Run it, so that the
			// queue of the key goes on.
		}
		g.mu.Lock()
		handed := p.handed
		g.mu.Unlock()
		if !handed {
			// /stop, /new, or the slash command rule dropped the message from the queue.
			return nil
		}
		// next counted the message in active. A message that /stop dropped after the
		// handoff runs no turn, but run gives the key to the next message.
		defer g.active.Add(-1)
		g.run(ctx, p)
		return nil
	}
}

// Running returns the state of the running turn of key.
func (g *Gateway) Running(key string) (*RunState, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if ks, ok := g.keys[key]; ok && ks.running != nil {
		return ks.running, true
	}
	return nil, false
}

// GoalWaker returns the goal waker of the gateway. Its Fire enqueues the continuation, and
// BeginStopping stops it.
func (g *Gateway) GoalWaker() *GoalWaker {
	g.wakerOnce.Do(func() {
		w := &GoalWaker{Log: g.Log}
		if g.Deps != nil {
			w.Goals = g.Deps.Goals
			w.Log = g.logger()
		}
		w.Fire = func(ctx context.Context, key, _ string, c goals.Continuation) error {
			return g.fireGoal(ctx, key, c)
		}
		g.waker = w
	})
	return g.waker
}

// Wait waits until no channel prepares a message, no turn runs, no submitted message waits
// for its turn, and no busy text waits in the steer debouncer, or until timeout. It returns
// false at the timeout.
func (g *Gateway) Wait(timeout time.Duration) bool {
	end := time.Now().Add(timeout)
	// The checks follow the hand-offs of a message. A channel counts the message until
	// Submit returns, and Submit puts the text into the debouncer or counts the turn before
	// it returns. A flush starts its turn before it stops to count. So each check that reads
	// zero sees the hand-off of the check before it.
	for g.preparing() || g.debouncer().Pending() || g.active.Load() > 0 {
		if time.Now().After(end) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
	return true
}

// senderOf returns the user ID of the sender of in: SenderID, or else UserID. The CLI and
// some tests set only UserID.
func senderOf(in Inbound) string {
	if in.SenderID != "" {
		return in.SenderID
	}
	return in.UserID
}

// routeOf returns in with no text, images, or files. A keyState keeps it as the newest
// message of the key, and the card closure of Gateway.turn keeps it for the cards of a turn.
// These users need only the route of the message: they set their own text, and no images
// or files. Thus the key and the turn do not keep the image data of an old message.
func routeOf(in Inbound) Inbound {
	in.Text, in.Images, in.Files = "", nil, nil
	return in
}

// preparing reports whether a channel prepares a message that it did not submit yet.
func (g *Gateway) preparing() bool {
	for _, ch := range g.Channels {
		if p, ok := ch.(InflightChannel); ok && p.Inflight() > 0 {
			return true
		}
	}
	return false
}

// key returns the state of key and creates it when necessary. The caller holds g.mu.
func (g *Gateway) key(key string) *keyState {
	if g.keys == nil {
		g.keys = map[string]*keyState{}
	}
	ks, ok := g.keys[key]
	if !ok {
		ks = &keyState{}
		g.keys[key] = ks
	}
	return ks
}

// start runs p in a new goroutine. The caller owns the key.
func (g *Gateway) start(ctx context.Context, p *pendingTurn) {
	g.active.Add(1)
	go func() {
		defer g.active.Add(-1)
		g.run(ctx, p)
	}()
}

// run runs the turn of p and then gives the key to the next message in the queue. The
// caller owns the key.
func (g *Gateway) run(ctx context.Context, p *pendingTurn) {
	g.active.Add(1)
	defer g.active.Add(-1)
	end := g.turn(ctx, p)
	// The goal step runs while the key is still busy, so a sender text that comes during
	// the step goes into the steer queue of the run, and the steer turn runs first.
	step := g.goalStep(ctx, p, end)
	// The key is also busy while limitStep starts, joins, or ends the wait of a limit.
	g.limitStep(ctx, p, end, step)
	g.mu.Lock()
	ks := g.key(p.in.Key)
	var pending string
	var sender textSender
	var closes []ackClose
	rs := ks.running
	if rs != nil {
		rs.ended = true
		// The steer that the turn did not deliver is in the queue of the run. A steer that
		// came after the last check of the agent is there too, so it is not lost.
		pending = rs.Steer.Drain()
		takeSteerSendersLocked(rs, math.MaxUint64, &sender)
		// While the gateway stops, BeginStopping closes the acks.
		if text := steerEndText(len(pending), p.stop, g.stopping.Load()); text != "" {
			closes = g.closeSteerAcksLocked(rs, math.MaxUint64, text)
		}
	}
	ks.running = nil
	if pending != "" && !p.dropped() && g.stopping.Load() {
		// BeginStopping saved the steer that was in the queue of the run. Only a steer that
		// the agent drained at the same time can come here.
		g.logger().Warn("gateway: a steer text is lost in the stop", "key", p.in.Key)
	}
	// A stop drops the steer, because the run that it guides has ended (Hermes). A
	// take-over keeps it, because the sender asked for the waiting text to run now.
	if pending != "" && (!p.dropped() || p.tookOver() && !g.stopping.Load()) {
		// The steer that the turn did not deliver becomes the next turn, before the queue.
		// It gets a sender only when all of its texts come from one sender.
		// The flag comes from the steer texts, not from the running turn. A steer text is
		// never a skill command.
		in := textTurn(withSender(p.in, sender.id()), pending, sender.owner())
		ks.queue = append([]*pendingTurn{{in: in, newRenderer: p.newRenderer}}, ks.queue...)
		g.queueChangedLocked(p.in.Key)
	}
	// The continuation goes to the end of the queue, after the leftover steer and each
	// queued sender message. It replaces a goal turn that a wake queued during the step.
	// /stop or the stop of the gateway can come during the step, so the check runs again
	// under g.mu. A goal turn has no marker text, so it needs no marker op.
	if cont := step.Continuation; cont != nil && !p.dropped() && (rs == nil || !rs.stopped) && !g.stopping.Load() {
		queueGoalTurnLocked(ks, g.goalTurnLocked(ks, p, *cont))
		g.queueChangedLocked(p.in.Key)
	}
	g.next(ctx, p.in.Key, ks)
	for _, c := range closes {
		c.run()
	}
}

// next gives the key to the next message in the queue, or frees the key. A queued slash
// command is dropped. The caller holds g.mu, and next unlocks it. A free key loses its
// marker. While the gateway stops, next does nothing: BeginStopping saved the queue in the
// marker, and the key stays busy, so the marker stays.
func (g *Gateway) next(ctx context.Context, key string, ks *keyState) {
	var op markerOp
	var started []ackClose
	// Deferred calls run in reverse order: the unlock first, then the ack edits and the
	// marker op.
	defer func() { g.sendMarker(op) }()
	defer func() {
		for _, c := range started {
			c.run()
		}
	}()
	defer g.mu.Unlock()
	if g.stopping.Load() {
		// The waiters stay in the queue and leave at the end of their context.
		return
	}
	for len(ks.queue) > 0 {
		nx := ks.queue[0]
		// Clear the slot, so the old backing array does not keep the turn and its images.
		ks.queue[0] = nil
		ks.queue = ks.queue[1:]
		g.queueChangedLocked(key)
		if isCommandText(nx.in) {
			nx.setStop(stopDropped)
			started = append(started, g.releaseAckLocked(nx, NotSentAck))
			started = append(started, g.releaseSteerAcksLocked(nx, NotSentAck)...)
			g.logger().Info("gateway: a queued slash command is dropped", "key", nx.in.Key)
			if nx.ready != nil {
				close(nx.ready)
			}
			continue
		}
		ks.take(nx)
		started = append(started, g.releaseAckLocked(nx, QueueStartedAck))
		// A steer that /now moved here runs as a new message now.
		started = append(started, g.releaseSteerAcksLocked(nx, SteerLaterAck)...)
		if nx.ready != nil {
			// The waiter of nx runs it. Count it now, so Wait does not see zero turns
			// before the waiter wakes up.
			g.active.Add(1)
			nx.handed = true
			close(nx.ready)
		} else {
			g.start(ctx, nx)
		}
		return
	}
	ks.busy, ks.current = false, nil
	op = g.markerRemoveOp(ks, key)
}

// turnEnd is the result of turn for the after-turn step. ran is true when the agent
// started. r and sess are nil when turn did not get them.
type turnEnd struct {
	res  agent.TurnResult
	err  error
	r    Renderer
	sess *sessions.Session
	ran  bool
}

// turn runs one agent turn. The steer text that the turn did not deliver stays in the
// steer queue of the run, and run drains it. A panic in the turn becomes an error of the
// turn, so the queue of the key goes on. A message that /stop dropped before its start
// runs no turn. While the gateway stops, no agent starts: BeginStopping saved the text of
// the message in the marker. A goal turn runs only when its goal is still current and its
// session is still the active session of the key. A continuation after a limit runs only when
// its wait row still names it and its session is still the active session of the key.
func (g *Gateway) turn(ctx context.Context, p *pendingTurn) (end turnEnd) {
	g.mu.Lock()
	skip := p.dropped() || g.stopping.Load()
	g.mu.Unlock()
	if skip {
		return end
	}
	// IsCurrent reads only the cache of the manager, so this check makes no database call.
	if p.isGoal() && (g.Deps.Goals == nil || !g.Deps.Goals.IsCurrent(p.goalSession, p.goalEpoch)) {
		g.logger().Info("gateway: a stale goal turn is dropped", "key", p.in.Key, "session", p.goalSession, "epoch", p.goalEpoch)
		return end
	}
	r := p.newRenderer()
	end.r = r
	tctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r.TurnContext(tctx)
	rs := &RunState{
		Cancel:  cancel,
		Steer:   agent.NewSteerQueue(),
		Started: time.Now(),
		owner:   p.in.Owner,
	}
	defer func() {
		if v := recover(); v != nil {
			g.logger().Error("gateway: the turn panicked", "key", p.in.Key, "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			end.err = errors.New("internal error in the turn")
			r.Done("", end.err)
		}
	}()
	sess, err := g.Deps.Store.ActiveOrCreate(tctx, p.in.Key, sessions.Session{
		Source: p.in.Source, ChatID: p.in.ChatID, ThreadID: p.in.ThreadID, UserID: p.in.UserID, Kind: "chat",
	})
	if err != nil {
		g.logger().Error("gateway: cannot get the session", "key", p.in.Key, "err", err.Error())
		if p.kind == turnLimit {
			g.requeueLimit(context.WithoutCancel(tctx), p, agent.TurnResult{})
		}
		end.err = err
		r.Done("", err)
		return end
	}
	end.sess = sess
	if p.isGoal() && sess.ID != p.goalSession {
		// The key has a new session, so the continuation of the old session must not run in
		// it. Done with context.Canceled sends nothing.
		g.logger().Info("gateway: a goal turn of another session is dropped", "key", p.in.Key, "session", p.goalSession, "epoch", p.goalEpoch)
		r.Done("", context.Canceled)
		return end
	}
	if p.kind == turnLimit && !g.limitTurnCurrent(context.WithoutCancel(tctx), p, sess) {
		r.Done("", context.Canceled)
		return end
	}
	if p.isGoal() {
		// A turn that ran while p waited in the queue can have added facts to the goal.
		if f := activeGoalOutside(context.WithoutCancel(tctx), g.Deps, sess, g.logger()); len(f.Sources) > 0 {
			p.goalOutside = f
			if p.limit != nil {
				p.limit.outside = f
			}
		}
	}
	rs.SessionID = sess.ID
	r.SetSession(sess.ID)
	p.force = p.force || g.limitForce(context.WithoutCancel(tctx), p, sess)
	g.mu.Lock()
	if p.dropped() || g.stopping.Load() {
		// /stop or the stop of the gateway came while the turn started.
		g.mu.Unlock()
		r.Done("", context.Canceled)
		return end
	}
	ks := g.key(p.in.Key)
	ks.running = rs
	// A new goal is a new instruction of the owner. A later goal turn and a batch result are not.
	if p.in.Owner && (p.isSender() || p.goalStart) {
		g.clearOwnerSteersLocked(sess.ID)
	}
	// From now on the key has a marker, so a restart can continue the turn.
	ks.markerSession = sess.ID
	op := g.markerUpsertOp(ks, p.in.Key)
	g.mu.Unlock()
	g.sendMarker(op)
	// A change line or a change card goes out as its own message after the answer.
	turnUser := senderOf(p.in)
	if !p.isSender() {
		turnUser = ""
	}
	notify, release := agent.HoldNotices(r.Ack)
	// The card closure keeps the route only: sendCard reads no text, image, or file.
	cardIn := routeOf(p.in)
	card, releaseCards := agent.HoldCards(func(n agent.Notice) {
		g.sendCard(context.WithoutCancel(tctx), cardIn, r, turnUser, n)
	})
	if p.goalLine != "" {
		r.GoalLine(p.goalLine)
	}
	end.ran = true
	in := TurnInput{
		Text: p.in.Text, Images: p.in.Images, Channel: p.in.Source, UserID: turnUser, Sink: r, Steer: rs.Steer, Notify: notify,
		Slash: p.in.Slash, Card: card,
		Owner: p.in.Owner, Shared: p.in.Shared,
		OnSteerRead:  func(seq uint64) { g.steerRead(rs, seq) },
		Force:        p.force,
		OutsideFacts: p.goalOutside,
	}
	if l := p.limit; l != nil {
		in.Force, in.ReuseNote, in.Limit = true, true, true
		in.OutsideFacts = l.outside
		if l.line != "" {
			in.OnStream = func() { r.GoalLine(l.line) }
		}
	}
	res, err := g.Deps.Turn(tctx, sess, in)
	end.res, end.err = res, err
	// Put the steer that the turn did not deliver back before the answer goes out. The send
	// can take long, and BeginStopping in that time saves the steer queue in the marker.
	rs.Steer.Push(res.PendingSteer)
	// The renderer sends the files of the MEDIA tags. A TTS file goes out also when the
	// model left out its tag (Hermes _collect_auto_append_media_tags).
	final := agent.AppendMediaTags(res.Final, res.Media)
	doneErr := g.limitDone(p, sess.ID, res, err)
	if SilentEnd(doneErr) {
		final = ""
	}
	r.Done(final, doneErr)
	if err == nil && final != "" && g.Deps.TurnAnswered != nil {
		g.Deps.TurnAnswered()
	}
	release()
	releaseCards()
	return end
}

// endKind is the way a turn ends for a renderer.
type endKind int

const (
	// endReply shows the text of the replyError. It is the zero value.
	endReply endKind = iota
	// endPaused is a turn that waits for a usage limit. A renderer shows only the partial text.
	endPaused
	// endSilent is a try that got the limit again. A renderer shows nothing.
	endSilent
)

// replyError shows text in the reply of a failed turn in place of the text of err. It wraps
// err, so that errors.Is and errors.As still find it. It also marks a paused or a silent end,
// which have no text.
type replyError struct {
	text string
	err  error
	kind endKind
}

// Error returns a fixed text for a paused or a silent end, so that a renderer that does not
// know the end shows no provider body.
func (e *replyError) Error() string {
	if e.kind != endReply {
		return "the turn waits for a usage limit"
	}
	return e.text
}

func (e *replyError) Unwrap() error { return e.err }

// PausedEnd reports whether the turn waits for a usage limit.
func (e *replyError) PausedEnd() bool { return e.kind == endPaused }

// SilentEnd reports whether the turn ends with no output.
func (e *replyError) SilentEnd() bool { return e.kind == endSilent }

// pausedErr marks the end of a turn that waits for a usage limit. A renderer shows the
// partial text with no error part.
func pausedErr(err error) error { return &replyError{err: err, kind: endPaused} }

// silentErr marks the end of a try that got the limit again. A renderer shows nothing.
func silentErr(err error) error { return &replyError{err: err, kind: endSilent} }

// PausedEnd reports whether err is the end of a turn that waits for a usage limit. A renderer
// then shows only the partial text, because a card tells the rest. It looks for a method, so
// that a test of another package can use its own error type.
func PausedEnd(err error) bool {
	e, ok := errors.AsType[interface {
		error
		PausedEnd() bool
	}](err)
	return ok && e.PausedEnd()
}

// SilentEnd reports whether err is the end of a try that got the limit again. A renderer then
// shows nothing.
func SilentEnd(err error) bool {
	e, ok := errors.AsType[interface {
		error
		SilentEnd() bool
	}](err)
	return ok && e.SilentEnd()
}

// ReplyText returns the text of a reply error of Tether Agent, for example the limit text of
// a failed turn. The text is Markdown of Tether Agent, so a renderer shows it as it is. ok is
// false for each other error. A renderer redacts and escapes such an error. ok is also false
// for a paused or a silent end, which have no text.
func ReplyText(err error) (string, bool) {
	if re, ok := errors.AsType[*replyError](err); ok && re.kind == endReply {
		return re.text, true
	}
	return "", false
}

func (g *Gateway) logger() *slog.Logger {
	if g.Log != nil {
		return g.Log
	}
	return g.Deps.logger()
}
