package gateway

import (
	"strings"
	"sync"
	"time"
)

// Debouncer merges the texts that arrive for one key within a short time. A text waits
// for window. Each new text restarts the wait, but the merged text flushes at hardCap
// after the first text at the latest. It is safe for concurrent use.
type Debouncer struct {
	window, hardCap time.Duration

	mu      sync.Mutex
	pending map[string]*debounceEntry
	// flushing counts the flush functions that run now.
	flushing int
}

type debounceEntry struct {
	texts []string
	// sender is the sender of the merged text.
	sender textSender
	first  time.Time
	timer  *time.Timer
	flush  func(merged, sender string, owner bool)
	// gen counts the texts, so that an old timer does not flush.
	gen int
}

// NewDebouncer returns a Debouncer. Hermes uses a window of 350 ms and a hard cap of 1 s.
func NewDebouncer(window, hardCap time.Duration) *Debouncer {
	return &Debouncer{window: window, hardCap: hardCap, pending: map[string]*debounceEntry{}}
}

// Add adds text with no sender for key. flush receives the texts of the key joined with
// "\n". The flush function of the last Add runs, in a goroutine of its own.
func (d *Debouncer) Add(key, text string, flush func(merged string)) {
	d.AddFrom(key, "", text, true, func(merged, _ string, _ bool) { flush(merged) })
}

// AddFrom is Add for a text of sender. owner tells whether the text comes from an owner.
// flush also receives the sender of the merged text: the sender when all texts come from
// one sender, else "". It receives owner true only when each text comes from an owner.
func (d *Debouncer) AddFrom(key, sender, text string, owner bool, flush func(merged, sender string, owner bool)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	e := d.pending[key]
	if e == nil {
		e = &debounceEntry{first: time.Now()}
		d.pending[key] = e
	}
	e.texts = append(e.texts, text)
	e.sender.add(sender, owner)
	e.flush = flush
	e.gen++
	gen := e.gen
	wait := d.window
	if left := d.hardCap - time.Since(e.first); left < wait {
		wait = max(left, 0)
	}
	if e.timer != nil {
		e.timer.Stop()
	}
	e.timer = time.AfterFunc(wait, func() { d.fire(key, e, gen) })
}

// Drop removes the waiting texts of key with no flush.
func (d *Debouncer) Drop(key string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if e := d.pending[key]; e != nil {
		e.timer.Stop()
		delete(d.pending, key)
	}
}

// Take returns the merged waiting text of key and forgets it, with no flush. It returns ""
// when no text waits.
func (d *Debouncer) Take(key string) string {
	text, _, _ := d.TakeFrom(key)
	return text
}

// TakeFrom is Take, and it also returns the sender and the owner flag of the merged text,
// as AddFrom gives them to flush.
func (d *Debouncer) TakeFrom(key string) (text, sender string, owner bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	e := d.pending[key]
	if e == nil {
		return "", "", false
	}
	e.timer.Stop()
	delete(d.pending, key)
	return strings.Join(e.texts, "\n"), e.sender.id(), e.sender.owner()
}

func (d *Debouncer) fire(key string, e *debounceEntry, gen int) {
	d.mu.Lock()
	if d.pending[key] != e || e.gen != gen {
		d.mu.Unlock()
		return
	}
	delete(d.pending, key)
	d.flushing++
	merged, sender, owner, flush := strings.Join(e.texts, "\n"), e.sender.id(), e.sender.owner(), e.flush
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.flushing--
		d.mu.Unlock()
	}()
	flush(merged, sender, owner)
}

// textSender is the sender of a text of several parts, for example a merged busy text or
// a left-over steer. The text has a sender only when all parts come from one sender. Else
// its sender is "", and only an owner answers the prompts of its turn. The text is an
// owner text only when each part comes from an owner.
type textSender struct {
	first  string
	parts  int
	mixed  bool
	member bool
}

// owner reports whether each part is an owner text. A text with no part is not an owner
// text.
func (s textSender) owner() bool { return s.parts > 0 && !s.member }

// add counts one part of the sender id. A part that is not an owner text makes the text a
// member text.
func (s *textSender) add(id string, owner bool) {
	if !owner {
		s.member = true
	}
	if s.parts > 0 && id != s.first {
		s.mixed = true
	}
	if s.parts == 0 {
		s.first = id
	}
	s.parts++
}

// id returns the sender of the text, or "" when the parts have several senders or the text
// has no part.
func (s textSender) id() string {
	if s.mixed {
		return ""
	}
	return s.first
}

// withSender returns in with the sender id. An empty id also clears UserID, so the turn has
// no sender.
func withSender(in Inbound, id string) Inbound {
	in.SenderID = id
	if id == "" {
		in.UserID = ""
	}
	return in
}

// steerSender is the sender of one steer text of a run.
type steerSender struct {
	seq   uint64
	id    string
	owner bool
}

// addSteerSenderLocked keeps the sender of the steer text seq of rs. The caller holds g.mu.
func addSteerSenderLocked(rs *RunState, seq uint64, id string, owner bool) {
	rs.steerSenders = append(rs.steerSenders, steerSender{seq: seq, id: id, owner: owner})
}

// takeSteerSendersLocked removes the senders of the steer texts of rs with seq <= upTo and
// adds them to s. The caller holds g.mu.
func takeSteerSendersLocked(rs *RunState, upTo uint64, s *textSender) {
	if rs == nil {
		return
	}
	kept := rs.steerSenders[:0]
	for _, ss := range rs.steerSenders {
		if ss.seq <= upTo {
			if s != nil {
				s.add(ss.id, ss.owner)
			}
			continue
		}
		kept = append(kept, ss)
	}
	rs.steerSenders = kept
}

// Pending reports whether a text waits or a flush function runs.
func (d *Debouncer) Pending() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.pending) > 0 || d.flushing > 0
}
