package sessions

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// QueuedText is one text that waits behind a running turn. Lost counts the texts that the
// queue dropped, so the resume can tell the model about them.
type QueuedText struct {
	Text string `json:"text"`
	Lost int    `json:"lost"`
	// Owner is the owner flag of the text. A row of v0.18 has no owner field, so Owner is
	// nil. The gateway then uses the owner flag of the session.
	Owner *bool `json:"owner,omitempty"`
	// Outside is the JSON of the outside facts of the text. An empty string means no facts.
	// This package does not read the value.
	Outside string `json:"outside,omitempty"`
}

// TurnMarker is one row of the turn_markers table. It records a busy session key, so the
// next gateway can continue a turn that a restart cut.
type TurnMarker struct {
	SessionKey, SessionID string
	UpdatedAt             time.Time
	Resumes               int
	Queued                []QueuedText
	// InStep is true while the gateway runs the goal step after the reply of the turn.
	InStep bool
}

// UpsertMarker writes the marker of a busy key. A new row starts with zero resumes. An
// existing row keeps its resumes and gets the new session, queue, and time.
func (s *Store) UpsertMarker(ctx context.Context, key, sessionID string, queued []QueuedText, now time.Time) error {
	if queued == nil {
		queued = []QueuedText{}
	}
	b, err := json.Marshal(queued)
	if err != nil {
		return fmt.Errorf("encode the queue of marker %s: %w", key, err)
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO turn_markers (session_key, session_id, updated_at, queued)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(session_key) DO UPDATE SET session_id = excluded.session_id,
			updated_at = excluded.updated_at, queued = excluded.queued`,
		key, sessionID, now.UnixMilli(), string(b))
	if err != nil {
		return fmt.Errorf("write marker %s: %w", key, err)
	}
	return nil
}

// TouchMarker sets the time of a marker. A missing marker is not an error.
func (s *Store) TouchMarker(ctx context.Context, key string, now time.Time) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE turn_markers SET updated_at = ? WHERE session_key = ?`,
		now.UnixMilli(), key); err != nil {
		return fmt.Errorf("touch marker %s: %w", key, err)
	}
	return nil
}

// SetMarkerResumes sets the resume count of a marker.
func (s *Store) SetMarkerResumes(ctx context.Context, key string, resumes int) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE turn_markers SET resumes = ? WHERE session_key = ?`,
		resumes, key); err != nil {
		return fmt.Errorf("set resumes of marker %s: %w", key, err)
	}
	return nil
}

// SetMarkerInStep sets the in_step flag of a marker. A missing marker is not an error.
func (s *Store) SetMarkerInStep(ctx context.Context, key string, inStep bool) error {
	v := 0
	if inStep {
		v = 1
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE turn_markers SET in_step = ? WHERE session_key = ?`,
		v, key); err != nil {
		return fmt.Errorf("set in_step of marker %s: %w", key, err)
	}
	return nil
}

// DeleteMarker removes a marker. A missing marker is not an error.
func (s *Store) DeleteMarker(ctx context.Context, key string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM turn_markers WHERE session_key = ?`, key); err != nil {
		return fmt.Errorf("delete marker %s: %w", key, err)
	}
	return nil
}

// Markers returns all markers ordered by session key. It closes the rows before it returns,
// because the database has one connection.
func (s *Store) Markers(ctx context.Context) ([]TurnMarker, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT session_key, session_id, updated_at, resumes, queued, in_step
		FROM turn_markers ORDER BY session_key`)
	if err != nil {
		return nil, fmt.Errorf("read markers: %w", err)
	}
	defer rows.Close()
	var out []TurnMarker
	for rows.Next() {
		var m TurnMarker
		var ms, inStep int64
		var q string
		if err := rows.Scan(&m.SessionKey, &m.SessionID, &ms, &m.Resumes, &q, &inStep); err != nil {
			return nil, fmt.Errorf("read markers: %w", err)
		}
		m.UpdatedAt = time.UnixMilli(ms)
		m.InStep = inStep != 0
		if err := json.Unmarshal([]byte(q), &m.Queued); err != nil {
			return nil, fmt.Errorf("decode the queue of marker %s: %w", m.SessionKey, err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read markers: %w", err)
	}
	return out, nil
}
