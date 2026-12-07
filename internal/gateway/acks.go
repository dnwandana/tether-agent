package gateway

// ackKind tells a steer ack from a queue ack. Each kind has its own busy limit.
type ackKind int

const (
	ackSteer ackKind = iota
	ackQueue
)

// ackSlot is one busy ack, from the reservation until its outcome. Gateway.mu guards it.
type ackSlot struct {
	kind ackKind
	// seq is the highest steer sequence number that the ack covers. A queue ack has 0.
	seq uint64
	// pending counts the queued messages that a queue ack covers.
	pending int
	// outcome is the text of the close. It stays when the slot closes before its send
	// returns, so sendAck can edit the ack then.
	outcome string
	// handle is nil until the send returns, and stays nil for a renderer with no handle.
	handle AckHandle
	closed bool
	// markKey is the key of the busy limit mark of the slot. The /steer ack has no mark and
	// a zero markKey.
	markKey ackKey
}

// ackKey is the key of a busy limit mark: a session (or a key with no session yet) and a kind.
type ackKey struct {
	id   string
	kind ackKind
}

// ackClose is an edit of an ack. Collect it under Gateway.mu and run it after the unlock.
type ackClose struct {
	h    AckHandle
	text string
}

// run starts the edit. The channel closes when the edit ends. With no handle, it is closed.
func (c ackClose) run() <-chan struct{} {
	if c.h == nil {
		done := make(chan struct{})
		close(done)
		return done
	}
	return c.h.Close(c.text)
}

// reserveAckLocked reserves the busy ack of kind for a message of key. In one turn of the
// key, one ack of each kind per session goes out in busyAckEvery (Hermes). A new turn can
// get an ack at once. When send is false, the open slot of the mark covers the message. The
// caller holds g.mu, and it calls sendAck after the unlock when send is true.
func (g *Gateway) reserveAckLocked(rs *RunState, key string, kind ackKind, seq uint64) (slot *ackSlot, send bool) {
	id := key
	if rs != nil && rs.SessionID != "" {
		id = rs.SessionID
	}
	turn := 0
	if ks := g.keys[key]; ks != nil {
		turn = ks.currentTurn()
	}
	k, now := ackKey{id: id, kind: kind}, g.clock()
	if m, ok := g.lastAck[k]; ok && m.slot != nil && !m.slot.closed && m.turn == turn && now.Sub(m.at) < busyAckEvery {
		// The open ack of this kind covers the new message.
		if kind == ackSteer {
			m.slot.seq = max(m.slot.seq, seq)
		} else {
			m.slot.pending++
		}
		return m.slot, false
	}
	slot = &ackSlot{kind: kind, seq: seq, markKey: k}
	if kind == ackSteer {
		rs.steerAcks = append(rs.steerAcks, slot)
	} else {
		slot.pending = 1
	}
	if g.lastAck == nil {
		g.lastAck = map[ackKey]ackMark{}
	}
	g.lastAck[k] = ackMark{turn: turn, at: now, slot: slot}
	return slot, true
}

// sendAckFor sends the busy ack of the message in. The ack has the button of turn only when
// the sender of in can use /now (canNow), because a tap of another sender always fails.
// The caller must not hold g.mu.
func (g *Gateway) sendAckFor(slot *ackSlot, text string, turn int, in Inbound, r Renderer) {
	if canNow(in) {
		g.sendAck(slot, text, turn, r)
		return
	}
	g.sendAckReply(slot, Reply{Text: text}, r)
}

// sendAck sends text with the button of turn to r and attaches the handle to slot. The
// caller must not hold g.mu.
func (g *Gateway) sendAck(slot *ackSlot, text string, turn int, r Renderer) {
	g.sendAckReply(slot, Reply{Text: text, Buttons: [][]Button{nowButton(turn)}}, r)
}

// sendAckReply sends rep to r and attaches the handle to slot. When the slot closed before
// the send returned, it edits the ack to the outcome at once. The caller must not hold g.mu.
func (g *Gateway) sendAckReply(slot *ackSlot, rep Reply, r Renderer) {
	h := ackReply(r, rep)
	if h == nil {
		return
	}
	g.mu.Lock()
	slot.handle = h
	closed, outcome := slot.closed, slot.outcome
	g.mu.Unlock()
	if closed {
		ackClose{h: h, text: outcome}.run()
	}
}

// closeSlotLocked closes s with text, or with no edit when text is "". The first outcome
// wins, so a second close returns a zero ackClose. The mark of s goes away only when it
// still points to s, so a newer ack keeps its limit. The caller holds g.mu, and it runs the
// result after the unlock.
func (g *Gateway) closeSlotLocked(s *ackSlot, text string) ackClose {
	if s == nil || s.closed {
		return ackClose{}
	}
	s.closed, s.outcome = true, text
	if m, ok := g.lastAck[s.markKey]; ok && m.slot == s {
		delete(g.lastAck, s.markKey)
	}
	return ackClose{h: s.handle, text: text}
}

// closeSteerAcksLocked closes the open steer acks of rs with seq <= upTo and removes them
// from rs.steerAcks. The caller holds g.mu, and it runs the result after the unlock.
func (g *Gateway) closeSteerAcksLocked(rs *RunState, upTo uint64, text string) []ackClose {
	var closes []ackClose
	for _, s := range takeSteerAcksLocked(rs, upTo) {
		closes = append(closes, g.closeSlotLocked(s, text))
	}
	return closes
}

// takeSteerAcksLocked removes the open steer acks of rs with seq <= upTo from rs.steerAcks
// and returns them. It also removes the closed acks. The caller holds g.mu.
func takeSteerAcksLocked(rs *RunState, upTo uint64) []*ackSlot {
	if rs == nil {
		return nil
	}
	var taken []*ackSlot
	open := rs.steerAcks[:0]
	for _, s := range rs.steerAcks {
		switch {
		case s.closed:
		case s.seq <= upTo:
			taken = append(taken, s)
		default:
			open = append(open, s)
		}
	}
	clear(rs.steerAcks[len(open):])
	rs.steerAcks = open
	return taken
}

// releaseSteerAcksLocked closes the steer acks that moved with p, with text. The caller holds
// g.mu, and it runs the result after the unlock.
func (g *Gateway) releaseSteerAcksLocked(p *pendingTurn, text string) []ackClose {
	var closes []ackClose
	for _, s := range p.steerAcks {
		closes = append(closes, g.closeSlotLocked(s, text))
	}
	p.steerAcks = nil
	return closes
}

// releaseAckLocked counts the queued message p as over for its queue ack. When p is the
// last message that the ack covers, it closes the slot with text. The caller holds g.mu.
func (g *Gateway) releaseAckLocked(p *pendingTurn, text string) ackClose {
	s := p.ack
	if s == nil {
		return ackClose{}
	}
	p.ack = nil
	s.pending--
	if s.pending > 0 {
		return ackClose{}
	}
	return g.closeSlotLocked(s, text)
}

// tappedSlotLocked returns the open busy ack slot of ks whose message has the ID msgID,
// or nil. The caller holds g.mu.
func tappedSlotLocked(ks *keyState, msgID int) *ackSlot {
	if msgID == 0 {
		return nil
	}
	match := func(s *ackSlot) bool {
		return s != nil && !s.closed && s.handle != nil && s.handle.MsgID() == msgID
	}
	if rs := ks.running; rs != nil {
		for _, s := range rs.steerAcks {
			if match(s) {
				return s
			}
		}
	}
	for _, p := range ks.queue {
		if match(p.ack) {
			return p.ack
		}
	}
	return nil
}

// steerRead closes the steer acks of rs that the agent read: the acks with seq <= seq.
func (g *Gateway) steerRead(rs *RunState, seq uint64) {
	g.mu.Lock()
	closes := g.closeSteerAcksLocked(rs, seq, SteerReadAck)
	takeSteerSendersLocked(rs, seq, nil)
	g.mu.Unlock()
	for _, c := range closes {
		c.run()
	}
}

// steerEndText returns the text for the open steer acks at the end of a run. pending is the
// length of the steer text that the agent did not read. The text is "" while the gateway stops,
// because BeginStopping closes the acks then. A read closes its acks before the run ends, so an
// open ack with no pending text belongs to a lost steer, for example after a panic in the turn.
func steerEndText(pending int, stop stopMark, stopping bool) string {
	switch {
	case stopping:
		return ""
	case stop == stopDropped:
		return NotSentAck
	case pending > 0 || stop == stopTookOver:
		return SteerLaterAck
	default:
		return NotSentAck
	}
}

// ackReply sends rep and returns a handle to edit it. The handle is nil when r cannot edit a
// sent reply.
func ackReply(r Renderer, rep Reply) AckHandle {
	return r.AckReplyHandle(rep)
}
