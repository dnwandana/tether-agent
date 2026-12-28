package gateway

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"

	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// EnqueueAs adds a turn with text for key, for example a synthetic turn or a queued
// follow-up. owner is the owner flag of the turn that asked for the text, for example the
// turn that started a background batch. The turn runs after the current turn and the turns
// that wait before it. EnqueueAs does not wait for the turn. The answer goes to the channel
// of the newest message of the key, or else to the channel and the chat of the active
// session of the key. While the gateway stops, it returns ErrStopping. The turn is not a
// message of the sender, so the queue limit and /now do not count it. The turn starts with
// the outside facts of outside.
func (g *Gateway) EnqueueAs(ctx context.Context, key, text string, owner bool, outside tools.OutsideFacts) error {
	return g.enqueue(ctx, key, text, true, owner, outside)
}

// enqueueGoal adds the continuation turn c of a goal at the end of the queue of key. It
// replaces a queued turn of the same goal, so the goal has at most one queued turn. The
// turn is system, so /now does not count it, and it gets no queue ack. The turn checks
// before its start that the goal is still current. A turn after a limit wait has no goal
// line, because its line shows only when the model answers.
func (g *Gateway) enqueueGoal(ctx context.Context, key string, c goals.Continuation) error {
	return g.enqueueGoalBy(ctx, key, c, false)
}

// enqueueGoalBy is enqueueGoal. byOwner is true for a turn that a command of the owner
// started. It has an effect only for a turn after a limit wait. In a group, the goal line
// has the short text of an error, because each member can read it.
func (g *Gateway) enqueueGoalBy(ctx context.Context, key string, c goals.Continuation, byOwner bool) error {
	if groupKey(key) {
		c = c.ForGroup()
	}
	g.mu.Lock()
	p := g.newGoalTurnLocked(g.key(key), c.Text)
	g.mu.Unlock()
	p.goalSession, p.goalEpoch = c.SessionID, c.Epoch
	if c.Limit {
		p.limit = &limitRun{byOwner: byOwner, line: c.StatusLine(), outside: c.Outside}
	} else {
		p.goalLine, p.goalOutside = c.StatusLine(), c.Outside
	}
	p.goalStart = isGoalStart(c)
	return g.enqueueTurn(ctx, key, p)
}

// dropGoalTurns removes the queued goal turns of key and returns their count. A goal turn
// is not in the marker, so the marker does not change.
func (g *Gateway) dropGoalTurns(key string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	ks := g.keys[key]
	if ks == nil {
		return 0
	}
	n := 0
	kept := ks.queue[:0]
	for _, p := range ks.queue {
		if p.isGoal() {
			n++
			continue
		}
		kept = append(kept, p)
	}
	clear(ks.queue[len(kept):])
	ks.queue = kept
	if n > 0 {
		g.queueChangedLocked(key)
	}
	return n
}

// queueGoalTurnLocked puts the goal turn p at the end of the queue of ks. Two queued turns
// of one goal give two model turns for one decision, and the second one can run through a
// barrier. So p replaces the queued turns of its goal. A queued turn with a newer epoch
// stays, and p is dropped, because p is stale. The caller holds g.mu.
func queueGoalTurnLocked(ks *keyState, p *pendingTurn) {
	for _, q := range ks.queue {
		if q.isGoal() && q.goalSession == p.goalSession && q.goalEpoch > p.goalEpoch {
			return
		}
	}
	removeGoalTurnsLocked(ks, p.goalSession, p.goalEpoch)
	ks.queue = append(ks.queue, p)
}

// removeGoalTurnsLocked removes the queued turns of the goal of sessionID whose epoch is not
// newer than epoch. A turn with a newer epoch comes from a later goal command, so it stays.
// The caller holds g.mu.
func removeGoalTurnsLocked(ks *keyState, sessionID string, epoch int64) {
	ks.queue = slices.DeleteFunc(ks.queue, func(q *pendingTurn) bool {
		return q.isGoal() && q.goalSession == sessionID && q.goalEpoch <= epoch
	})
}

// enqueue is EnqueueAs. system is false for a message of the sender, for example a queued
// text that a restart resumes. owner is the owner flag of the turn. The turn starts with the
// outside facts of outside.
func (g *Gateway) enqueue(ctx context.Context, key, text string, system, owner bool, outside tools.OutsideFacts) error {
	p := &pendingTurn{goalOutside: outside}
	if system {
		p.kind = turnSystem
	}
	p.in.Text = text
	p.in.Owner = owner
	return g.enqueueTurn(ctx, key, p)
}

// enqueueTurn queues p for key, or starts p when the key is free. The text of p is in
// p.in.Text. enqueueTurn fills the other fields of p.in and p.newRenderer from the newest
// message of the key, or else from the active session of the key.
func (g *Gateway) enqueueTurn(ctx context.Context, key string, p *pendingTurn) error {
	text, owner := p.in.Text, p.in.Owner
	if strings.TrimSpace(text) == "" {
		return errors.New("gateway: enqueue: the text is empty")
	}
	if g.stopping.Load() {
		return ErrStopping
	}
	g.mu.Lock()
	ks := g.key(key)
	in, newRenderer := ks.last, ks.lastRenderer
	g.mu.Unlock()
	if newRenderer == nil {
		var err error
		if in, newRenderer, err = g.sendRenderer(ctx, key); err != nil {
			return err
		}
	}
	in.Key = key
	// The flag comes from the caller, never from the newest message of the key.
	in = textTurn(in, text, owner)
	// An enqueued turn has no sender, so its prompts go to any owner.
	in.UserID, in.SenderID = "", ""
	// in can be a copy of a skill command. Only a text of the sender can be a slash command,
	// so a restart keeps a queued skill command, and a system text never is one. The restart
	// marker does not keep the source of a text. So a steer text that the agent did not read
	// before a restart, for example "/arxiv x" from "/steer /arxiv x", runs as a skill
	// command after the restart.
	in.Slash = p.isSender() && SlashCandidate(text)
	p.in, p.newRenderer = in, newRenderer
	g.mu.Lock()
	if g.stopping.Load() {
		g.mu.Unlock()
		return ErrStopping
	}
	ad := g.admitLocked(ks, p, 0)
	if ad.outcome == admitClaimed {
		g.start(ctx, p)
	}
	g.mu.Unlock()
	ad.after()
	return nil
}

// admitOutcome tells what admitLocked did with a turn.
type admitOutcome int

const (
	// admitClaimed means the key was free and p holds it now. The caller starts p.
	admitClaimed admitOutcome = iota
	// admitSteered means the text went into the running turn as a steer.
	admitSteered
	// admitQueued means p waits in the queue, and an ack tells the sender.
	admitQueued
	// admitQueuedNoAck means p waits in the queue, and no ack goes out.
	admitQueuedNoAck
	// admitMerged means the text joined the last waiting member text.
	admitMerged
	// admitFull means the queue is full and p was not taken.
	admitFull
)

// admission is the result of admitLocked. slot is the ack slot of the steer or queue ack,
// or nil. after runs the effects that must run after the unlock. It is never nil.
type admission struct {
	outcome admitOutcome
	slot    *ackSlot
	after   func()
}

// admitLocked takes p for the key of ks. A free key goes to p. A busy key gets p as a steer,
// a merged text, or a queued turn, or refuses p when the queue is full. A limit of 0 or less,
// or a turn that is not a message of the sender, only queues p: it never steers, merges,
// refuses, or acks. The caller holds g.mu, and it runs after after the unlock.
func (g *Gateway) admitLocked(ks *keyState, p *pendingTurn, limit int) admission {
	key := p.in.Key
	none := func() {}
	if !ks.busy {
		ks.claim(p)
		return admission{outcome: admitClaimed, after: none}
	}
	if limit <= 0 || !p.isSender() {
		if p.isGoal() {
			queueGoalTurnLocked(ks, p)
		} else {
			ks.queue = append(ks.queue, p)
		}
		g.queueChangedLocked(key)
		op := g.markerUpsertOp(ks, key)
		return admission{outcome: admitQueuedNoAck, after: func() { g.sendMarker(op) }}
	}
	if steerable(p.in) {
		rs := ks.running
		memberRun := rs != nil && memberIntoOwnerRun(rs, p.in)
		if rs.steerOpenLocked(g.stopping.Load()) && !memberRun {
			if seq, ok := rs.Steer.PushSeq(p.in.Text); ok {
				addSteerSenderLocked(rs, seq, senderOf(p.in), p.in.Owner)
				if p.in.Owner {
					g.addOwnerSteerLocked(rs.SessionID, p.in.Text)
				}
				turn := ks.currentTurn()
				slot, send := g.reserveAckLocked(rs, key, ackSteer, seq)
				return admission{outcome: admitSteered, slot: slot, after: func() {
					if send {
						g.sendAckFor(slot, SteerAck, turn, p.in, p.newRenderer())
					}
				}}
			}
		}
		if memberRun {
			// A refused member steer joins the last waiting member text of the same sender.
			// Each burst then does not add a model call.
			if last := lastMemberText(ks, p.in); last != nil {
				last.in.Text += "\n" + p.in.Text
				op := g.markerUpsertOp(ks, key)
				return admission{outcome: admitMerged, after: func() { g.sendMarker(op) }}
			}
		}
	}
	if senderQueued(ks) >= limit {
		return admission{outcome: admitFull, after: func() {
			ackReply(p.newRenderer(), Reply{Text: QueueFullReply})
		}}
	}
	ks.queue = append(ks.queue, p)
	g.queueChangedLocked(key)
	op := g.markerUpsertOp(ks, key)
	if isCommandText(p.in) {
		// A built-in or reserved slash text is dropped when it leaves the queue, so it gets no ack.
		return admission{outcome: admitQueuedNoAck, after: func() { g.sendMarker(op) }}
	}
	slot, send := g.reserveAckLocked(ks.running, key, ackQueue, 0)
	p.ack = slot
	turn := ks.currentTurn()
	return admission{outcome: admitQueued, slot: slot, after: func() {
		g.sendMarker(op)
		if send {
			g.sendAckFor(slot, QueueAck, turn, p.in, p.newRenderer())
		}
	}}
}

// textTurn returns route as the input of a plain text turn: it sets the text and the owner
// flag, and it clears the images, the files, and the slash mark. A steer text, a queued
// text, and a goal text are never a skill command or a media message.
func textTurn(route Inbound, text string, owner bool) Inbound {
	route.Text, route.Images, route.Files = text, nil, nil
	route.IsText, route.Slash, route.Owner = true, false, owner
	return route
}

// QueueItem is one message that waits for the key: its kind ("goal", "system", "media",
// "skill", or "text") and a short preview of its text. A continuation after a limit has the
// kind "system", and its preview is its status line, not the text that the model gets.
type QueueItem struct{ Kind, Preview string }

// Queue returns the messages that wait for key, in order. It is a copy, and it does
// not show the running turn.
func (g *Gateway) Queue(key string) []QueueItem {
	g.mu.Lock()
	defer g.mu.Unlock()
	ks := g.keys[key]
	if ks == nil {
		return nil
	}
	var out []QueueItem
	for _, p := range ks.queue {
		if p.dropped() || isCommandText(p.in) {
			continue
		}
		out = append(out, queueItem(p))
	}
	return out
}

// OnQueueChange sets the function that gets the key after a message joins or leaves
// its queue. f runs in a new goroutine, never under the lock of the gateway, so it
// can call Queue. Two calls can run in any order, so f must not send a queue that it read
// before a newer call: for example, one worker can read the queue after the last call.
func (g *Gateway) OnQueueChange(f func(key string)) {
	g.mu.Lock()
	g.onQueue = f
	g.mu.Unlock()
}

// queueChangedLocked starts the queue hook for key. The caller holds g.mu.
func (g *Gateway) queueChangedLocked(key string) {
	if f := g.onQueue; f != nil {
		go f(key)
	}
}

// queueItem returns the kind and the preview of p.
func queueItem(p *pendingTurn) QueueItem {
	var it QueueItem
	text := p.in.Text
	switch {
	case p.isGoal():
		it.Kind = "goal"
		switch {
		case p.limit != nil && p.limit.line != "":
			text = p.limit.line
		case p.goalLine != "":
			text = p.goalLine
		}
	case p.kind == turnLimit:
		it.Kind, text = "system", p.limit.line
	case !p.isSender():
		it.Kind = "system"
	case len(p.in.Images) > 0 || len(p.in.Files) > 0:
		it.Kind = "media"
	case p.in.Slash:
		it.Kind = "skill"
	default:
		it.Kind = "text"
	}
	for line := range strings.SplitSeq(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			text = line
			break
		}
	}
	text = strings.TrimSpace(text)
	if r := []rune(text); len(r) > 60 {
		text = string(r[:60]) + "…"
	}
	it.Preview = text
	return it
}

// ownerSteerBase is higher than each messages.id, so a steer number reads as a newer message.
const ownerSteerBase = math.MaxInt64 / 2

// ownerSteersMax is the number of steer texts that a session keeps.
const ownerSteersMax = 10

// ownerSteerLog holds the owner steers of one session and the number of its last change.
type ownerSteerLog struct {
	texts  []string
	newest int64
}

// addOwnerSteerLocked keeps text as an owner steer of the session. The caller holds g.mu.
func (g *Gateway) addOwnerSteerLocked(sessionID, text string) {
	if sessionID == "" {
		return
	}
	if g.ownerSteers == nil {
		g.ownerSteers = map[string]*ownerSteerLog{}
	}
	entry := g.ownerSteers[sessionID]
	if entry == nil {
		entry = &ownerSteerLog{}
		g.ownerSteers[sessionID] = entry
	}
	entry.texts = append(entry.texts, text)
	if len(entry.texts) > ownerSteersMax {
		entry.texts = slices.Clone(entry.texts[len(entry.texts)-ownerSteersMax:])
	}
	g.ownerSteerSeq++
	entry.newest = ownerSteerBase + g.ownerSteerSeq
}

// clearOwnerSteersLocked removes the steer texts of the session, because the owner wrote a
// new user row or set a new goal. A session with an entry gets a higher number. The caller holds g.mu.
func (g *Gateway) clearOwnerSteersLocked(sessionID string) {
	entry := g.ownerSteers[sessionID]
	if entry == nil {
		return
	}
	entry.texts = nil
	g.ownerSteerSeq++
	entry.newest = ownerSteerBase + g.ownerSteerSeq
}

// ForgetOwnerSteers removes the steer texts and the number of the session. Call it when the
// session ends.
func (g *Gateway) ForgetOwnerSteers(sessionID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.ownerSteers, sessionID)
}

// OwnerSteers returns a copy of the steer texts that an owner sent to the session since the
// last user row of the owner, oldest first. newest is 0 for a session with no entry. Else it
// is higher than each messages.id, and it grows with each steer and each clear.
func (g *Gateway) OwnerSteers(sessionID string) (texts []string, newest int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	entry := g.ownerSteers[sessionID]
	if entry == nil {
		return nil, 0
	}
	return slices.Clone(entry.texts), entry.newest
}
