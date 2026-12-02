package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// RollbackNotePrefix starts each note that /rollback writes for the next turn of a session.
const RollbackNotePrefix = "[System note: "

// rollbackNoteKey is the kv key prefix of the restore notes. The key ends with the session id.
const rollbackNoteKey = "rollback_note:"

// rollbackUndoKey is the kv key prefix of the notes that an undo can take back. The key ends
// with the session id. The value is a JSON object that maps the hash of the "before rollback"
// point of a restore to the note of that restore.
const rollbackUndoKey = "rollback_note_undo:"

// rollbackNoteEnd ends the note block in front of a user message. A note text never holds it.
const rollbackNoteEnd = "]\n\n"

// AddRollbackNote stores text as the note of the next turn of the session. A second note
// before that turn goes on a new line of the same note.
func (a *Agent) AddRollbackNote(ctx context.Context, sessionID, text string) error {
	if a.DB == nil {
		return errors.New("agent: the restore note needs state.db")
	}
	old, ok, err := a.DB.KVGet(ctx, rollbackNoteKey+sessionID)
	if err != nil {
		return err
	}
	if ok && old != "" {
		text = old + "\n" + text
	}
	return a.DB.KVSet(ctx, rollbackNoteKey+sessionID, text)
}

// AddRollbackNoteFor stores text like AddRollbackNote. It also records text under undo, the
// hash of the "before rollback" point of the restore, so TakeBackRollbackNote can remove it.
func (a *Agent) AddRollbackNoteFor(ctx context.Context, sessionID, text, undo string) error {
	if err := a.AddRollbackNote(ctx, sessionID, text); err != nil {
		return err
	}
	byUndo, err := a.rollbackUndoNotes(ctx, sessionID)
	if err != nil {
		return err
	}
	byUndo[undo] = text
	raw, err := json.Marshal(byUndo)
	if err != nil {
		return err
	}
	return a.DB.KVSet(ctx, rollbackUndoKey+sessionID, string(raw))
}

// TakeBackRollbackNote removes the note that AddRollbackNoteFor recorded under undo from the
// note of the next turn of the session. It returns false when the next turn already read the
// note, so the model knows about the restore.
func (a *Agent) TakeBackRollbackNote(ctx context.Context, sessionID, undo string) (bool, error) {
	if a.DB == nil {
		return false, errors.New("agent: the restore note needs state.db")
	}
	byUndo, err := a.rollbackUndoNotes(ctx, sessionID)
	if err != nil {
		return false, err
	}
	text, ok := byUndo[undo]
	if !ok {
		return false, nil
	}
	old, ok, err := a.DB.KVGet(ctx, rollbackNoteKey+sessionID)
	if err != nil || !ok {
		return false, err
	}
	// The notes are joined with "\n", so each note is the whole value, a line at the start, or
	// a line after a "\n".
	var rest string
	switch {
	case old == text:
	case strings.HasPrefix(old, text+"\n"):
		rest = old[len(text)+1:]
	case strings.Contains(old, "\n"+text):
		rest = strings.Replace(old, "\n"+text, "", 1)
	default:
		return false, nil
	}
	if rest == "" {
		err = a.DB.KVDelete(ctx, rollbackNoteKey+sessionID)
	} else {
		err = a.DB.KVSet(ctx, rollbackNoteKey+sessionID, rest)
	}
	if err != nil {
		return false, err
	}
	delete(byUndo, undo)
	raw, err := json.Marshal(byUndo)
	if err != nil {
		return true, err
	}
	return true, a.DB.KVSet(ctx, rollbackUndoKey+sessionID, string(raw))
}

// rollbackUndoNotes returns the recorded notes of the session by the hash of their "before
// rollback" point. A bad value gives an empty map.
func (a *Agent) rollbackUndoNotes(ctx context.Context, sessionID string) (map[string]string, error) {
	byUndo := map[string]string{}
	raw, ok, err := a.DB.KVGet(ctx, rollbackUndoKey+sessionID)
	if err != nil {
		return nil, err
	}
	if ok && json.Unmarshal([]byte(raw), &byUndo) != nil {
		byUndo = map[string]string{}
	}
	return byUndo, nil
}

// rollbackNote returns the stored notes of the session and "\n\n", or "" when the session
// has no note. A read error logs a warning and gives "".
func (a *Agent) rollbackNote(ctx context.Context, sessionID string) string {
	if a.DB == nil {
		return ""
	}
	v, ok, err := a.DB.KVGet(ctx, rollbackNoteKey+sessionID)
	if err != nil {
		a.logger().Warn("agent: cannot read the restore note", "session", sessionID, "err", err)
		return ""
	}
	if !ok || v == "" {
		return ""
	}
	return v + "\n\n"
}

// clearRollbackNote removes the note of the session and its records for an undo after the user
// row that holds the note is saved. An error logs a warning.
func (a *Agent) clearRollbackNote(ctx context.Context, sessionID string) {
	if a.DB == nil {
		return
	}
	for _, key := range []string{rollbackNoteKey, rollbackUndoKey} {
		if err := a.DB.KVDelete(ctx, key+sessionID); err != nil {
			a.logger().Warn("agent: cannot remove the restore note", "session", sessionID, "err", err)
		}
	}
}
