package memory

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dnwandana/tether-agent/internal/textutil"
)

// MaxReadChars is the largest result of Read in characters (runes). It is the
// fallback when Store.ReadMaxChars is 0.
const MaxReadChars = 32000

// maxTopics is the largest number of topics that Topics returns.
const maxTopics = 2000

// NoteMask returns the line that replaces a blocked entry of the note topic. blocked is
// false for an entry that shows as it is.
type NoteMask func(topic, entry string) (line string, blocked bool)

// forTopic returns m for the entries of the note topic, or nil for a nil m.
func (m NoteMask) forTopic(topic string) func(entry string) (string, bool) {
	if m == nil {
		return nil
	}
	return func(entry string) (string, bool) { return m(topic, entry) }
}

// Read returns the note topic as a header line and numbered entries, from
// the entry from. The result has at most min(maxChars, Store.ReadMaxChars)
// runes; maxChars <= 0 means Store.ReadMaxChars, and a ReadMaxChars of 0
// means MaxReadChars. It shows the raw text of each entry. It takes no lock.
func (s *Store) Read(topic string, from, maxChars int) (string, error) {
	return s.ReadMasked(topic, from, maxChars, nil)
}

// ReadMasked is Read with mask applied to each entry, before the cut at the limit.
// mask gets the normalized topic. A nil mask shows each entry as it is.
func (s *Store) ReadMasked(topic string, from, maxChars int, mask NoteMask) (string, error) {
	if strings.TrimSpace(topic) == "" {
		return "", errors.New("topic is required for read")
	}
	t, err := topicOf(topic)
	if err != nil {
		return "", err
	}
	if t == "" {
		return "", fmt.Errorf("the topic %q has no letters a-z or digits; use a topic from the topic list", strings.TrimSpace(topic))
	}
	names, _, err := s.listNotes()
	if err != nil && !errors.Is(err, errNotesNotFolder) {
		return "", fmt.Errorf("cannot list memory/notes: %w", err)
	}
	// A symlink in notes/ is not in names, so Read never follows it.
	if !slices.Contains(names, t) {
		return "", noNote(t, names)
	}
	n, err := s.readNote(t)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", noNote(t, names)
	case unreadableNote(t, err) != nil:
		return "", unreadableNote(t, err)
	case err != nil:
		// readNote names the note in its error.
		return "", err
	}

	count := len(n.Entries)
	limit := s.ReadMaxChars
	if limit <= 0 {
		limit = MaxReadChars
	}
	if maxChars > 0 && maxChars < limit {
		limit = maxChars
	}
	var b strings.Builder
	fmt.Fprintf(&b, "note %s (", t)
	if n.Type != "" {
		fmt.Fprintf(&b, "type %s, ", n.Type)
	}
	fmt.Fprintf(&b, "modified %s), %d entries:", n.Modified.UTC().Format(time.RFC3339), count)
	if count == 0 {
		return textutil.CutRunes(b.String(), limit), nil
	}
	from = max(from, 1)
	if from > count {
		return "", fmt.Errorf("note %s has %d entries; from must be 1 to %d", t, count, count)
	}

	total := utf8.RuneCountInString(b.String())
	for i := from; i <= count; i++ {
		entry := n.Entries[i-1]
		if mask != nil {
			if blockLine, blocked := mask(t, entry); blocked {
				entry = blockLine
			}
		}
		line := "\n" + fmt.Sprintf("%d. %s", i, entry)
		runes := utf8.RuneCountInString(line)
		if i == count && total+runes <= limit {
			b.WriteString(line)
			break
		}
		// An entry is shown in full only when the cut line after it also
		// fits, because the next entry can be too long.
		after := utf8.RuneCountInString(cutLine(limit, i, count, true))
		if i < count && total+runes+after <= limit {
			b.WriteString(line)
			total += runes
			continue
		}
		k := i - 1
		if i == from {
			// The first shown entry does not fit, so cut inside it, at a rune
			// boundary.
			cut := cutLine(limit, from, count, from < count)
			keep := max(0, limit-total-utf8.RuneCountInString(cut))
			b.WriteString(string([]rune(line)[:min(keep, runes)]))
			k = from
		}
		b.WriteString(cutLine(limit, k, count, k < count))
		break
	}
	// A limit that is shorter than the header and the cut line cuts them too.
	return textutil.CutRunes(b.String(), limit), nil
}

// cutLine returns the last line of a Read result that is cut after entry k.
func cutLine(limit, k, count int, again bool) string {
	s := "\n" + fmt.Sprintf("… output cut at %d characters after entry %d; the note has %d entries.", limit, k, count)
	if again {
		s += fmt.Sprintf(" Read again with from %d.", k+1)
	}
	return s
}

// noNote returns the error for a topic that is not in names.
func noNote(topic string, names []string) error {
	if len(names) == 0 {
		//lint:ignore ST1005 the text is a fixed user message with a full sentence.
		return fmt.Errorf("no note %q; there are no notes yet.", topic)
	}
	//lint:ignore ST1005 the text is a fixed user message with full sentences.
	return fmt.Errorf("no note %q. The notes are: %s.", topic, joinCapped(names, 40))
}

// HeldNote is the topic of the notes that keep memory writes that wait for the owner. The model
// never sees them.
const HeldNote = "held-memory"

// IsHeldNote reports whether topic is HeldNote or one of its continuation notes
// (held-memory-2, held-memory-3, and so on).
func IsHeldNote(topic string) bool {
	if topic == HeldNote {
		return true
	}
	rest, ok := strings.CutPrefix(topic, HeldNote+"-")
	if !ok || rest == "" || rest[0] == '0' {
		return false
	}
	k, err := strconv.Atoi(rest)
	return err == nil && k >= 2 && strconv.Itoa(k) == rest
}

// Topics returns the note topics, new first by file mtime, then by name, at
// most 2000. It opens no note, so a prompt build reads no note text.
func (s *Store) Topics() ([]string, error) {
	root, err := s.openNotes()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer root.Close()
	d, err := root.Open(".")
	if err != nil {
		return nil, fmt.Errorf("cannot list the memory notes: %w", err)
	}
	des, err := d.ReadDir(-1)
	d.Close()
	if err != nil {
		return nil, fmt.Errorf("cannot list the memory notes: %w", err)
	}
	type entry struct {
		topic string
		mtime time.Time
	}
	var es []entry
	for _, de := range des {
		if !IsNoteName(de.Name()) {
			continue
		}
		fi, err := root.Lstat(de.Name())
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		topic := strings.TrimSuffix(de.Name(), ".md")
		if IsHeldNote(topic) {
			continue
		}
		es = append(es, entry{topic, fi.ModTime()})
	}
	slices.SortFunc(es, func(a, b entry) int {
		if c := b.mtime.Compare(a.mtime); c != 0 {
			return c
		}
		return strings.Compare(a.topic, b.topic)
	})
	var out []string
	for _, e := range es[:min(len(es), maxTopics)] {
		out = append(out, e.topic)
	}
	return out, nil
}

// TopicInfo is one note in the topic list of the dashboard.
type TopicInfo struct {
	Name, Type string
	Modified   time.Time
	Entries    int
	// Held is true for a held note. The dashboard marks it.
	Held bool
}

// TopicInfos returns the notes with type, modified time, and entry count, new first by
// Modified, then by name. It reads the notes like a search, so the 2000-note and 16 MiB limits
// apply, and a note that is too large or binary is not in the list.
func (s *Store) TopicInfos() ([]TopicInfo, error) {
	names, _, err := s.listNotes()
	if errors.Is(err, errNotesNotFolder) || errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []TopicInfo
	s.eachNote(names, maxNoteBytes, func(n note) {
		out = append(out, TopicInfo{Name: n.Topic, Type: n.Type, Modified: n.Modified, Entries: len(n.Entries), Held: IsHeldNote(n.Topic)})
	})
	slices.SortStableFunc(out, func(a, b TopicInfo) int {
		if c := b.Modified.Compare(a.Modified); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out, nil
}

// Limit returns the limit in runes of the target file, separators included. An unknown target
// gives 0.
func (s *Store) Limit(target string) int {
	_, limit, err := s.file(target)
	if err != nil {
		return 0
	}
	return limit
}
