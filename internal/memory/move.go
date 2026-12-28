package memory

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// archiveTopic returns the note that holds the entries that a tidy run takes out of target.
func archiveTopic(target string) string { return "archive-" + target }

// errTidyTopic is the refusal of a tidy remove that names a note.
const errTidyTopic = "memory tidy removes only entries of memory, user, and rule; it moves each one to note archive-<target>"

// move moves one entry between the tier-1 file op.Target and the note topic.
// With op.To "note", the entry goes from the file to the note. With op.To
// "file", the entry goes from the note to the file. The destination is
// written first, so a failed write keeps two copies and never loses the
// entry. With op.To "file", the entry passes the threat scan and the block list
// before the write. The list of an ambiguous match shows the line of op.Mask or
// of op.NoteMask in place of a blocked entry. Call it with the lock held.
func (s *Store) move(ctx context.Context, op Op, path string, limit int, entries []string, oldText, topic string) (Result, error) {
	if op.To == "note" {
		i, err := find(entries, oldText, op.Exact, op.Mask)
		if err != nil {
			return Result{}, err
		}
		if i < 0 {
			return Result{}, fmt.Errorf("no entry matches %q in %s", oldText, op.Target)
		}
		return s.moveToNote(ctx, op, path, limit, entries, i, topic)
	}

	n, err := s.openNote(topic)
	if err != nil {
		return Result{}, err
	}
	i, err := find(n.Entries, oldText, false, op.NoteMask.forTopic(topic))
	if err != nil {
		return Result{}, err
	}
	if i < 0 {
		return Result{}, fmt.Errorf("no entry matches %q in note %s", oldText, topic)
	}
	entry := n.Entries[i]
	next := entries
	had := slices.Contains(entries, entry)
	if !had {
		if err := s.checkMoved(ctx, op, entry); err != nil {
			return Result{}, err
		}
		next = append(slices.Clip(entries), entry)
		if size(next) > limit {
			if op.Target == TargetRule {
				return Result{}, rulesFull(entries, limit)
			}
			return Result{}, fmt.Errorf("the entry does not fit in %s (%d/%d characters), so nothing moved; "+
				"remove or shorten an entry of %s first", op.Target, size(entries), limit, op.Target)
		}
		if err := writeAtomic(path, strings.Join(next, Separator)); err != nil {
			return Result{}, err
		}
	}
	n.Entries = append(n.Entries[:i:i], n.Entries[i+1:]...)
	if err := s.writeNote(n); err != nil {
		return Result{}, err
	}
	if had {
		// The file did not change. A move row would let Undo take the older file
		// entry out, so the row is a remove from the note. Undo only puts the entry back.
		ids := s.recordIDs(ctx, op, Edit{Target: noteTarget(topic), Idx: i, Action: ActionRemove, OldText: entry})
		return Result{Text: s.summary(op.Target, next, limit, "The file "+op.Target+" had the entry already. Entry removed from note "+topic+"."), Tier1Changed: true, Note: topic, EditIDs: ids}, nil
	}
	ids := s.recordIDs(ctx, op, Edit{Target: noteTarget(topic), Idx: i, Action: ActionMove, Dest: op.Target, OldText: entry, NewText: entry})
	return Result{Text: s.summary(op.Target, next, limit, "Entry moved from note "+topic+"."), Tier1Changed: true, Note: topic, EditIDs: ids}, nil
}

// NoteEntry returns the one entry of the note topic that oldText selects, with the rule of
// a move into a file. It takes no lock and writes nothing. mask applies to the error only:
// the list of an ambiguous match shows the line of a non-nil mask in place of a blocked
// entry. The entry of one match is the stored text.
func (s *Store) NoteEntry(topic, oldText string, mask NoteMask) (string, error) {
	oldText = strings.TrimSpace(oldText)
	if oldText == "" {
		return "", errors.New("old_text is required for move")
	}
	t, err := topicOf(topic)
	if err != nil {
		return "", err
	}
	if t == "" {
		return "", fmt.Errorf("the topic %q has no letters a-z or digits; use a topic from the topic list", topic)
	}
	n, err := s.openNote(t)
	if err != nil {
		return "", err
	}
	i, err := find(n.Entries, oldText, false, mask.forTopic(t))
	if err != nil {
		return "", err
	}
	if i < 0 {
		return "", fmt.Errorf("no entry matches %q in note %s", oldText, t)
	}
	return n.Entries[i], nil
}

// FileEntry returns the one entry of the file of target that oldText selects, with the rule
// of a replace. It returns "" when no entry matches or oldText is empty, and an error for two
// different entries. It takes no lock and writes nothing.
func (s *Store) FileEntry(target, oldText string, mask func(string) (string, bool)) (string, error) {
	oldText = strings.TrimSpace(oldText)
	if oldText == "" {
		return "", nil
	}
	entries, err := s.ReadEntries(target)
	if err != nil {
		return "", err
	}
	i, err := find(entries, oldText, false, mask)
	if err != nil || i < 0 {
		return "", err
	}
	return entries[i], nil
}

// EntryText returns the text that the add or the replace op stores: the trimmed content with
// its until line.
func (s *Store) EntryText(op Op) (string, error) {
	return s.checkUntil(op, strings.TrimSpace(op.Content))
}

// threatError is ErrThreat with the text of the scan as its message.
type threatError struct{ msg string }

func (e *threatError) Error() string { return e.msg }

func (e *threatError) Unwrap() error { return ErrThreat }

// checkMoved runs the checks of an add on an entry that moves from a note into a tier-1
// file. The memory tool cannot run them, because a move call has no content. The threat
// scan applies to each source. The block list has the exceptions of an add: the owner, and
// a chat write with a valid quote, pass.
func (s *Store) checkMoved(ctx context.Context, op Op, entry string) error {
	if s.Threat != nil {
		if msg := s.Threat(entry); msg != "" {
			return &threatError{msg: msg}
		}
	}
	if RulesFor(op.Source, op.Target, ActionAdd, "", op.QuoteOK, op.Quote != "").SkipBlock {
		return nil
	}
	return s.checkBlockedText(ctx, entry)
}

// moveToNote moves entry i of the tier-1 file to the note topic. The note
// write comes first, then the file write. A tidy remove uses it too. Call it
// with the lock held.
func (s *Store) moveToNote(ctx context.Context, op Op, path string, limit int, entries []string, i int, topic string) (Result, error) {
	entry := entries[i]
	name, _, _, err := s.appendToNote(topic, op.Target, entry)
	if err != nil {
		return Result{}, err
	}
	rest := append(entries[:i:i], entries[i+1:]...)
	if err := writeAtomic(path, strings.Join(rest, Separator)); err != nil {
		return Result{}, err
	}
	ids := s.recordIDs(ctx, op, Edit{Target: op.Target, Idx: i, Action: ActionMove, Dest: noteTarget(name), OldText: entry, NewText: entry})
	return Result{Text: s.summary(op.Target, rest, limit, "Entry moved to note "+name+"."), Tier1Changed: true, Note: name, EditIDs: ids}, nil
}
