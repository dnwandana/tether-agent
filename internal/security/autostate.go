package security

import (
	"slices"
	"sync"
)

// The limits of the blocks of one root session in an auto chat.
const (
	// autoBlocksInRow is the count of blocks in a row after which the next block is a card.
	autoBlocksInRow = 3
	// autoBlocksTotal is the count of blocks since the last owner message after which the
	// next block is a card.
	autoBlocksTotal = 10
	// autoBlockedMax is the most blocked actions of one period between two owner messages, and
	// the most blocked actions in the input of one check.
	autoBlockedMax = 10
	// autoNoticeMax is the most block notices of one root session between two owner messages.
	autoNoticeMax = 3
)

// autoBlocked is one blocked action of a root session: the hash of the command, the
// redacted preview, and the reason of the block.
type autoBlocked struct {
	hash, preview, reason string
}

// autoState is the check state of one root session of an auto chat. blocks holds the blocked
// actions since the newest owner message. prev holds the blocked actions of the period before
// that message, because the message can answer them.
type autoState struct {
	inRow, total int
	blocks, prev []autoBlocked
	ownerID      int64
	denied       bool
	notices      int
	noAnswerSent bool
}

// autoStates holds the check state of each root session of an auto chat. A chat session and
// its subagents share one state. The state is in memory only. The zero value is ready.
type autoStates struct {
	mu sync.Mutex
	m  map[string]*autoState
}

// autoRoot returns the key of the check state of req: the root session, or the session of
// req when it has no root.
func autoRoot(req ApprovalRequest) string {
	if req.RootSessionID != "" {
		return req.RootSessionID
	}
	return req.SessionID
}

// childRequest reports whether req is a request of a subagent.
func childRequest(req ApprovalRequest) bool {
	return req.Kind == "subagent"
}

// get returns the state of root, or nil when it has none. The caller holds s.mu.
func (s *autoStates) get(root string) *autoState {
	if s.m == nil {
		return nil
	}
	return s.m[root]
}

// ensure returns the state of root, and creates it when it has none. The caller holds s.mu.
func (s *autoStates) ensure(root string) *autoState {
	if s.m == nil {
		s.m = map[string]*autoState{}
	}
	st := s.m[root]
	if st == nil {
		st = &autoState{}
		s.m[root] = st
	}
	return st
}

// owner stores newest as the id of the newest owner message of root. A higher id resets the
// two block counters and the notice count, clears the latch, and starts a new period of
// blocked actions. An equal or lower id, and the id 0, change nothing.
func (s *autoStates) owner(root string, newest int64) {
	if newest == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.ensure(root)
	if newest <= st.ownerID {
		return
	}
	st.ownerID = newest
	st.inRow, st.total, st.notices = 0, 0, 0
	st.denied = false
	st.prev, st.blocks = st.blocks, nil
}

// ownerSeen returns the id of the newest owner message of root that the state knows, or 0.
func (s *autoStates) ownerSeen(root string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.get(root); st != nil {
		return st.ownerID
	}
	return 0
}

// repeat returns the stored reason and true when root has a blocked action with hash since the
// newest owner message. A repeat is not a new sample of the model until a new owner message.
func (s *autoStates) repeat(root, hash string) (reason string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.get(root)
	if st == nil {
		return "", false
	}
	for _, b := range st.blocks {
		if b.hash == hash {
			return b.reason, true
		}
	}
	return "", false
}

// atLimit reports whether root has 3 or more blocks in a row, or 10 or more blocks in total.
func (s *autoStates) atLimit(root string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.get(root)
	if st == nil {
		return false
	}
	return st.inRow >= autoBlocksInRow || st.total >= autoBlocksTotal
}

// addBlock stores a blocked action of root and adds 1 to each block counter. It keeps at most
// 10 actions, and replaces an action with the same hash. seen is the newest owner message that
// the check knew. When the state knows a newer one, the call changes nothing.
func (s *autoStates) addBlock(root string, seen int64, hash, preview, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.ensure(root)
	if st.ownerID > seen {
		return
	}
	st.inRow++
	st.total++
	entry := autoBlocked{hash: hash, preview: preview, reason: reason}
	for i := range st.blocks {
		if st.blocks[i].hash == hash {
			st.blocks[i] = entry
			return
		}
	}
	if len(st.blocks) == autoBlockedMax {
		st.blocks = append(st.blocks[1:], entry)
		return
	}
	st.blocks = append(st.blocks, entry)
}

// allowed sets the blocks in a row of root to 0. An allow of the check and an approved card
// call it. When the state knows an owner message newer than seen, the call changes nothing.
func (s *autoStates) allowed(root string, seen int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.get(root); st != nil && st.ownerID <= seen {
		st.inRow = 0
	}
}

// deny sets the latch of root. Each later check case gets a block with no model call and no
// card until a new owner message. When the state knows an owner message newer than seen, the
// call changes nothing.
func (s *autoStates) deny(root string, seen int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.ensure(root); st.ownerID <= seen {
		st.denied = true
	}
}

// latched reports whether root has the latch of a denied card.
func (s *autoStates) latched(root string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.get(root)
	return st != nil && st.denied
}

// previews returns the previews of the blocked actions of root, oldest first and at most 10:
// the actions of the period before the newest owner message, then the actions since it. One
// answer of the owner can permit more than one action, so a read removes nothing. An action
// that got a new block is in the result one time.
func (s *autoStates) previews(root string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.get(root)
	if st == nil {
		return nil
	}
	var out []string
	for _, b := range st.prev {
		if !slices.ContainsFunc(st.blocks, func(n autoBlocked) bool { return n.hash == b.hash }) {
			out = append(out, b.preview)
		}
	}
	for _, b := range st.blocks {
		out = append(out, b.preview)
	}
	return out[max(0, len(out)-autoBlockedMax):]
}

// notice reports whether root sends a block notice, and whether it is the third notice since
// the last owner message. A call after the third returns false, false. With noAnswer, only
// the first such call for root sends a notice, also after a new owner message. When the state
// knows an owner message newer than seen, the notice goes out and does not count.
func (s *autoStates) notice(root string, seen int64, noAnswer bool) (send, last bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.ensure(root)
	late := st.ownerID > seen
	if !late && st.notices >= autoNoticeMax {
		return false, false
	}
	if noAnswer && st.noAnswerSent {
		return false, false
	}
	if noAnswer {
		st.noAnswerSent = true
	}
	if late {
		return true, false
	}
	st.notices++
	return true, st.notices == autoNoticeMax
}

// drop deletes the state of root.
func (s *autoStates) drop(root string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m != nil {
		delete(s.m, root)
	}
}
