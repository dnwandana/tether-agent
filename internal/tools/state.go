package tools

import "sync"

// SessionState is the state of one session that lives across turns. The app keeps one
// for each session, and a child run gets its own.
type SessionState struct {
	Read *ReadTracker
	Todo *TodoStore
}

// TurnState is the state of one turn. turnSetup resets it in place, and it stays
// readable after RunTurn returns.
type TurnState struct {
	mu        sync.Mutex
	Edits     []EditRef
	Outside   outsideSet
	TurnTools turnTools
}

// NewSessionState returns a state with an empty read tracker and a todo store that
// uses limits.
func NewSessionState(limits TodoLimits) *SessionState {
	return &SessionState{
		Read: &ReadTracker{files: map[string]fileStamp{}},
		Todo: &TodoStore{lim: limits},
	}
}

// stateMu guards the lazy creation of Env.Session and Env.Turn.
var stateMu sync.Mutex

// turn returns the TurnState of e, and creates it on the first call.
func (e *Env) turn() *TurnState {
	stateMu.Lock()
	defer stateMu.Unlock()
	if e.Turn == nil {
		e.Turn = &TurnState{}
	}
	return e.Turn
}

// ResetTurn clears the edits, the outside set, and the turn tools of env in place.
// The TurnState pointer stays, so a reader after RunTurn sees the state of the turn.
func ResetTurn(env *Env) {
	if env == nil {
		return
	}
	t := env.turn()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.Edits = nil
	t.Outside = outsideSet{}
	t.TurnTools = turnTools{}
}
