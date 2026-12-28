package tools

import (
	"context"
	"strings"
	"unicode"

	"github.com/dnwandana/tether-agent/internal/memory"
)

// HeldResultPrefix starts the tool text of a memory write that waits for the owner.
const HeldResultPrefix = "Held for the owner:"

// HeldStore keeps a memory write that waits for the owner. It returns the id of the held
// row.
type HeldStore interface {
	Hold(ctx context.Context, op memory.Op, matched, sessionKey string, sources, hosts []string) (id int64, err error)
	// Waiting returns the id of a held row that waits for the owner with the same write as op
	// and the same matched entry, or 0.
	Waiting(ctx context.Context, op memory.Op, matched string) (id int64, err error)
}

// TidyHeldText is the tool text of a move of a memory tidy into a memory file.
const TidyHeldText = "Held for the owner: a move of a memory tidy into a memory file waits for the owner. The owner decides with a card. Do not try again."

// TidyHeldWriteText is the tool text of an add or a replace of a memory tidy in memory.md.
const TidyHeldWriteText = "Held for the owner: an add or a replace of a memory tidy in the memory file waits for the owner. The owner decides with a card. Do not try again."

// HoldSources returns the outside sources of f that make a write wait for the owner. A
// source that starts with "terminal:" does not.
func HoldSources(f OutsideFacts) []string {
	var out []string
	for _, s := range f.Sources {
		if !strings.HasPrefix(s, "terminal:") {
			out = append(out, s)
		}
	}
	return out
}

// cronOutside reports whether env is a cron run, or a child of a cron run, that read outside
// content. Each source counts, also a "terminal:" source.
func cronOutside(env *Env) bool {
	if env == nil || (env.Kind != "cron" && env.RootKind != "cron") {
		return false
	}
	return len(Outside(env).Sources) > 0
}

// gatePrograms holds the network programs whose output is a fetched body.
var gatePrograms = map[string]bool{
	"curl": true, "wget": true, "lynx": true, "w3m": true, "links": true, "aria2c": true,
	"http": true, "https": true, "xh": true, "nc": true, "ncat": true, "socat": true, "gh": true,
}

// GateSources returns the outside sources of f that set the outside mark of an approval
// request. A source that starts with "terminal:" sets the mark only when its program is in
// gatePrograms. Thus git and ssh do not set the mark. The program of a source can have a
// subcommand, for example "gh api", so the test reads the first word only.
func GateSources(f OutsideFacts) []string {
	var out []string
	for _, s := range f.Sources {
		program, ok := strings.CutPrefix(s, "terminal:")
		program, _, _ = strings.Cut(program, " ")
		if !ok || gatePrograms[program] {
			out = append(out, s)
		}
	}
	return out
}

// NormTopic lower-cases topic and turns each run of other runes than a-z and 0-9 into one "-".
func NormTopic(topic string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(topic) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			dash = false
		} else if !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

// heldTopic reports whether topic names a note that keeps held writes.
func heldTopic(topic string) bool {
	return memory.IsHeldNote(NormTopic(topic))
}

// heldNoteErr is the error for a read or a write of a held note.
func heldNoteErr(topic string) error {
	return toolErr("the note %s holds writes that wait for the owner; the agent cannot read or change it", NormTopic(topic))
}

// maybeHold holds a write of a chat or review run that read outside content. It also holds each
// move of a memory tidy into a memory file, and the writes of holdTidyWrite. It returns held
// true with the tool text when it holds the write. It returns an error when the write is
// refused. It refuses each write of a cron run that read outside content, because no owner
// watches that run. The edit of a held remove by ID keeps the full entry for the card, because
// the arguments of the call have the ID only.
func (t MemoryTool) maybeHold(ctx context.Context, env *Env, op memory.Op) (out string, held bool, err error) {
	if cronOutside(env) {
		return "", false, toolErr("this cron run read outside content, so it cannot write memory. Put the fact in the output of the job. The owner can save it.")
	}
	if op.Source == memory.SourceTidy && op.Action == memory.ActionMove && op.To == "file" {
		return t.holdTidyMove(ctx, env, op)
	}
	if op.Source == memory.SourceTidy && op.Target == memory.TargetMemory && strings.TrimSpace(op.Topic) == "" &&
		(op.Action == memory.ActionAdd || op.Action == memory.ActionReplace) {
		return t.holdTidyWrite(ctx, env, op)
	}
	if op.Source != memory.SourceChat && op.Source != memory.SourceReview {
		return "", false, nil
	}
	facts := Outside(env)
	sources := HoldSources(facts)
	if len(sources) == 0 {
		return "", false, nil
	}
	if err := t.Store.CheckBlocked(ctx, op); err != nil {
		return "", false, toolErr("%v", err)
	}
	// The store runs this check only at the write, and a held add or replace goes to a note at
	// the sweep. Refuse the text now, so that the held write can be saved later.
	if separatorLine(op.Content) {
		return "", false, toolErr("content must not have a line that holds only §, because § separates the entries")
	}
	if t.Held == nil {
		return "", false, toolErr("this turn read outside content, and the held-write store is not set; the write is refused")
	}
	matched := ""
	if op.Topic == "" && (op.Action == memory.ActionReplace || op.Action == memory.ActionRemove ||
		(op.Action == memory.ActionMove && op.To == "note")) {
		matched = t.matchedEntry(op)
	}
	op.Outside = sources
	id, err := t.Held.Hold(ctx, op, matched, env.SessionKey, sources, facts.Hosts)
	if err != nil {
		return "", false, toolErr("%v", err)
	}
	ref := EditRef{Kind: "held", ID: id}
	// Only a remove by ID sets Exact on this path.
	if op.Action == memory.ActionRemove && op.Exact {
		ref.Old = op.OldText
	}
	addEditRef(env, ref)
	out = HeldResultPrefix + " this turn read outside content (" + strings.Join(sources, ", ")
	if len(facts.Hosts) > 0 {
		out += " " + strings.Join(facts.Hosts, ", ")
	}
	out += "). The owner decides with a card. Do not try again, and do not write the text to a file."
	return out, true, nil
}

// holdTidyMove holds a move of a memory tidy into a memory file, also when the run read no
// outside content. The held row has the full note entry, so the owner sees the text that
// moves. The error of an ambiguous match shows the line of op.NoteMask in place of a
// blocked entry.
func (t MemoryTool) holdTidyMove(ctx context.Context, env *Env, op memory.Op) (out string, held bool, err error) {
	if t.Held == nil {
		return "", false, toolErr("the held-write store is not set, so a move of a memory tidy into a memory file is refused")
	}
	// The stored row and the repeat test use one spelling of the topic.
	op.Topic = NormTopic(op.Topic)
	entry, err := t.Store.NoteEntry(op.Topic, op.OldText, op.NoteMask)
	if err != nil {
		return "", false, toolErr("%v", err)
	}
	return t.holdTidy(ctx, env, op, entry, TidyHeldText, "this move already waits for the owner")
}

// holdTidyWrite holds an add of a memory tidy to memory.md, and a replace there that has a
// word that is not in the file. Such a write can bring the text of a note into the file with
// no move. A replace that only shortens or merges the entries of the file is not held, and a
// write into a note is not held.
func (t MemoryTool) holdTidyWrite(ctx context.Context, env *Env, op memory.Op) (out string, held bool, err error) {
	text, err := t.Store.EntryText(op)
	if err != nil {
		return "", false, toolErr("%v", err)
	}
	if text == "" {
		// The store refuses an empty text with its own error.
		return "", false, nil
	}
	entry := ""
	if op.Action == memory.ActionReplace {
		if entry, err = t.Store.FileEntry(op.Target, op.OldText, op.Mask); err != nil {
			return "", false, toolErr("%v", err)
		}
		if entry == "" {
			// The store changes an entry of a note, or it finds no entry.
			return "", false, nil
		}
		entries, err := t.Store.ReadEntries(op.Target)
		if err != nil {
			return "", false, toolErr("%v", err)
		}
		if onlyWordsOf(text, entries) {
			return "", false, nil
		}
		// Save changes only this entry, also when old_text matches a different entry then.
		op.OldText, op.Exact = entry, true
	}
	// The row keeps the text with its until line, so the owner sees all of the entry.
	op.Content, op.Until = text, ""
	if err := t.Store.CheckBlocked(ctx, op); err != nil {
		return "", false, toolErr("%v", err)
	}
	if separatorLine(text) {
		return "", false, toolErr("content must not have a line that holds only §, because § separates the entries")
	}
	if t.Held == nil {
		return "", false, toolErr("the held-write store is not set, so this write of a memory tidy into the memory file is refused")
	}
	return t.holdTidy(ctx, env, op, entry, TidyHeldWriteText, "this change already waits for the owner")
}

// holdTidy adds the held row of a write of a memory tidy. entry is the stored entry that the
// write moves or replaces. A repeat of a write that waits gives the error repeat.
func (t MemoryTool) holdTidy(ctx context.Context, env *Env, op memory.Op, entry, text, repeat string) (out string, held bool, err error) {
	ref := EditRef{Kind: "held", Old: entry}
	if op.Action != memory.ActionMove {
		ref.New = op.Content
	}
	id, err := t.Held.Waiting(ctx, op, entry)
	if err != nil {
		return "", false, toolErr("%v", err)
	}
	if id != 0 {
		ref.Kind, ref.ID = "waiting", id
		addEditRef(env, ref)
		return "", false, toolErr("%s", repeat)
	}
	facts := Outside(env)
	sources := HoldSources(facts)
	op.Outside = sources
	if ref.ID, err = t.Held.Hold(ctx, op, entry, env.SessionKey, sources, facts.Hosts); err != nil {
		return "", false, toolErr("%v", err)
	}
	addEditRef(env, ref)
	return text, true, nil
}

// onlyWordsOf reports whether each word of text is a word of entries. A word is the text
// between white space, without the punctuation at its ends and without the case. A mark in a
// word stays, so "10.0.0.5" is one word.
func onlyWordsOf(text string, entries []string) bool {
	known := map[string]bool{}
	for _, e := range entries {
		for _, w := range tidyWords(e) {
			known[w] = true
		}
	}
	for _, w := range tidyWords(text) {
		if !known[w] {
			return false
		}
	}
	return true
}

// tidyWords returns the words of s for onlyWordsOf.
func tidyWords(s string) []string {
	var out []string
	for f := range strings.FieldsSeq(strings.ToLower(s)) {
		w := strings.TrimFunc(f, func(r rune) bool { return r == '`' || unicode.IsPunct(r) })
		// A lone "=" or "+" is a mark between words.
		if w != "" && w != "=" && w != "+" {
			out = append(out, w)
		}
	}
	return out
}

// matchedEntry returns the one tier-1 entry that op.OldText selects, or "" when none or
// several match.
func (t MemoryTool) matchedEntry(op memory.Op) string {
	entries, err := t.Store.ReadEntries(op.Target)
	if err != nil {
		return ""
	}
	found := ""
	n := 0
	for _, e := range entries {
		if (op.Exact && e == op.OldText) || (!op.Exact && strings.Contains(e, op.OldText)) {
			found = e
			n++
		}
	}
	if n != 1 {
		return ""
	}
	return found
}

// separatorLine reports whether s has a line that holds only "§", the separator of the
// memory entries.
func separatorLine(s string) bool {
	for line := range strings.SplitSeq(s, "\n") {
		if strings.TrimSpace(line) == "§" {
			return true
		}
	}
	return false
}
