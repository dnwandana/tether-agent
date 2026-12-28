package tools

import (
	"errors"

	"github.com/dnwandana/tether-agent/internal/memory"
)

// EditRef is the change of one tool call that a card can undo, or a held write.
// Kind is "memory", "skill", "held", or "waiting". A "waiting" ref is a refused repeat of a
// write of a memory tidy, and ID is the held row that waits already.
type EditRef struct {
	Kind string
	ID   int64
	// Old is the stored entry that a held write of a memory tidy moves or replaces, or that a
	// held remove by ID removes. New is the stored text of the add or the replace of a tidy, and
	// "" for a move. Other refs leave them empty.
	Old, New string
}

// AddEdit adds a change to the edit sink of env. A nil env does nothing.
func AddEdit(env *Env, kind string, id int64) {
	addEditRef(env, EditRef{Kind: kind, ID: id})
}

// addEditRef adds ref to the edit sink of env. A nil env does nothing.
func addEditRef(env *Env, ref EditRef) {
	if env == nil {
		return
	}
	t := env.turn()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.Edits = append(t.Edits, ref)
}

// Edits returns a copy of the edit sink of env, or nil when the sink is empty.
func Edits(env *Env) []EditRef {
	if env == nil {
		return nil
	}
	t := env.turn()
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.Edits) == 0 {
		return nil
	}
	return append([]EditRef(nil), t.Edits...)
}

// MemorySource maps a run kind to the source of a memory change. A kind that cannot
// write memory returns an error.
func MemorySource(kind string) (string, error) {
	switch kind {
	case "chat":
		return memory.SourceChat, nil
	case "review":
		return memory.SourceReview, nil
	case "tidy":
		return memory.SourceTidy, nil
	case "cron":
		return memory.SourceCron, nil
	}
	return "", errors.New("memory: this run kind cannot write memory")
}
