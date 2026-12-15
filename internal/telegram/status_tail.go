package telegram

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/dnwandana/tether-agent/internal/obs"
)

// tailDecor returns the shown tail of each line index of the open bubble. s.mu is held.
func (s *Status) tailDecor() map[int]*tailEntry {
	var out map[int]*tailEntry
	for _, e := range s.tails {
		i, ok := s.lineIdx[groupKey{src: e.src, tool: e.tool}]
		if !ok || e.elapsed == "" {
			continue
		}
		if out == nil {
			out = map[int]*tailEntry{}
		}
		if _, seen := out[i]; !seen { // the oldest entry of a line wins
			out[i] = e
		}
	}
	return out
}

// detachTails returns the plain line of each source and tool with a running tail in the open
// bubble, in line order, and removes the line indexes. The closed bubble then keeps the
// plain lines. s.mu is held.
func (s *Status) detachTails() []movedLine {
	var out []movedLine
	for _, e := range s.tails {
		key := groupKey{src: e.src, tool: e.tool}
		if i, ok := s.lineIdx[key]; ok && i < len(s.lines) {
			out = append(out, movedLine{key: key, idx: i, line: s.lines[i]})
		}
	}
	slices.SortFunc(out, func(a, b movedLine) int { return a.idx - b.idx })
	out = slices.CompactFunc(out, func(a, b movedLine) bool { return a.key == b.key })
	s.lineIdx = nil
	return out
}

// reattach adds the moved lines to the open bubble, so each tail shows under its line
// again. s.mu is held.
func (s *Status) reattach(moved []movedLine) {
	for _, m := range moved {
		s.lines = append(s.lines, m.line)
		s.setLineIdx(m.key, len(s.lines)-1)
	}
}

// StartTail shows the elapsed time of a running tool call of src after 10 s, and the
// last output lines from read. Both go on the newest line of src and tool. The entry shows
// no time while the open bubble has no such line. Two entries on one line show the time of
// the oldest entry. A nil read shows the time only. The time and the lines update each TailEvery through the flush, so the edit pacing
// and the pace holds stay the same. stop removes both, and the line is the same as before.
// "off" mode and a message that cannot be edited show nothing.
func (s *Status) StartTail(ctx context.Context, src Source, tool string, read func() ([]byte, bool)) (stop func()) {
	if s.mode() == "off" {
		return func() {}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.noEdit {
		return func() {}
	}
	if s.flushCtx == nil {
		s.flushCtx = context.WithoutCancel(ctx)
	}
	now := s.now()
	e := &tailEntry{src: src, tool: tool, read: read, start: now, due: now.Add(tailFirst)}
	s.tails = append(s.tails, e)
	s.armTail()
	var once sync.Once
	return func() { once.Do(func() { s.endTail(e) }) }
}

// endTail removes e. When e showed a time, a flush shows the plain line again.
func (s *Status) endTail(e *tailEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.Index(s.tails, e)
	if i < 0 {
		return
	}
	s.tails = slices.Delete(s.tails, i, i+1)
	s.armTail()
	if e.elapsed == "" || s.closed || s.noEdit || s.flushCtx == nil {
		return
	}
	ctx, cancel := context.WithTimeout(s.flushCtx, flushTimeout)
	defer cancel()
	s.flush(ctx, false)
}

// armTail starts the tail timer for the next due tail. With no tail, it only stops the
// timer. s.mu is held.
func (s *Status) armTail() {
	s.stopTail()
	if len(s.tails) == 0 || s.closed {
		return
	}
	next := s.tails[0].due
	for _, e := range s.tails[1:] {
		if e.due.Before(next) {
			next = e.due
		}
	}
	s.tailGen++
	gen := s.tailGen
	f := func() { s.onTail(gen) }
	d := max(next.Sub(s.now()), 0)
	if s.tailAfter != nil {
		s.tailTimer = s.tailAfter(d, f)
		return
	}
	s.tailTimer = time.AfterFunc(d, f).Stop
}

// stopTail stops the tail timer. It changes the generation, so a callback that fired
// already does nothing. s.mu is held.
func (s *Status) stopTail() {
	if s.tailTimer != nil {
		s.tailTimer()
		s.tailTimer = nil
		s.tailGen++
	}
}

// onTail updates the time and the lines of each due tail, and flushes one time. A text
// that does not fit closes the bubble, and the lines of the tails move into the new one.
func (s *Status) onTail(gen uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if gen != s.tailGen {
		return
	}
	s.tailTimer = nil
	if s.closed || s.noEdit || s.flushCtx == nil {
		return
	}
	now := s.now()
	for _, e := range s.tails {
		if now.Before(e.due) {
			continue
		}
		e.elapsed = obs.FormatElapsed(now.Sub(e.start))
		if e.read != nil && s.TailLines != nil {
			raw, mid := e.read()
			e.block = s.TailLines(raw, mid)
		}
		e.due = now.Add(s.tailEvery())
	}
	ctx, cancel := context.WithTimeout(s.flushCtx, flushTimeout)
	defer cancel()
	if len(s.lines) > 0 && !s.fits(s.lines) {
		s.split(ctx)
	}
	if !s.noEdit {
		s.flush(ctx, false)
	}
	s.armTail()
}

// tailEvery returns TailEvery, or 10 s for 0.
func (s *Status) tailEvery() time.Duration {
	if s.TailEvery <= 0 {
		return defaultTailEvery
	}
	return s.TailEvery
}
