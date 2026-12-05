package agent

import (
	"context"
	"slices"

	"github.com/dnwandana/tether-agent/internal/sessions"
)

// turnHistory holds the stored rows of the session for one call of RunTurn. Round 1 reads
// all rows. Each later round reads only the rows with a higher id, so the one connection
// is free after round 1 and the cost of a round does not grow with the history.
//
// The list is correct only because no code changes or deletes a stored row of a running
// session. The steer update of steerStored changes the newest tool row before refresh reads
// it, and the retention delete skips the active sessions. A compaction writes no message
// row. A new writer that changes an older row breaks the request with no error.
type turnHistory struct {
	store     *sessions.Store
	sessionID string
	list      []sessions.StoredMessage
	lastID    int64
}

// newTurnHistory returns an empty list for the session. Call load before refresh.
func newTurnHistory(s *sessions.Store, sessionID string) *turnHistory {
	return &turnHistory{store: s, sessionID: sessionID}
}

// load reads all stored rows of the session.
func (h *turnHistory) load(ctx context.Context) error {
	msgs, err := h.store.Messages(ctx, h.sessionID)
	if err != nil {
		return err
	}
	h.list = msgs
	h.lastID = 0
	if n := len(msgs); n > 0 {
		h.lastID = msgs[n-1].ID
	}
	return nil
}

// refresh adds the rows with an id above the highest id of the list.
func (h *turnHistory) refresh(ctx context.Context) error {
	more, err := h.store.MessagesAfter(ctx, h.sessionID, h.lastID)
	if err != nil {
		return err
	}
	if len(more) == 0 {
		return nil
	}
	h.list = append(h.list, more...)
	h.lastID = more[len(more)-1].ID
	return nil
}

// rows returns the list. The caller must not change its elements. The slice has no spare
// capacity, so an append by the caller copies it and does not write into the list.
func (h *turnHistory) rows() []sessions.StoredMessage {
	return slices.Clip(h.list)
}
