package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dnwandana/tether-agent/internal/obs"
	"github.com/dnwandana/tether-agent/internal/tools"
)

const (
	// previewMax is the default longest preview in "all" and "new" mode (Hermes).
	previewMax = 40
	// statusTextLimit is the longest status message: 4,096 less 64 (Hermes).
	statusTextLimit = 4032
	// defaultStatusInterval is the shortest time between two status edits.
	defaultStatusInterval = 1500 * time.Millisecond
	// maxInlineFloodWait is the longest rate-limit wait that a status or
	// stream call does inline. A longer wait fails the call (Hermes).
	maxInlineFloodWait = 5 * time.Second
	// flushTimeout limits a flush that a timer starts.
	flushTimeout = 30 * time.Second
	// maxClosedEditTries is the number of tries for the last edit of a
	// closed bubble, the first try included.
	maxClosedEditTries = 3
	// closedHoldLimit is the time after Close in which a pace hold keeps the
	// remaining work. A hold is not a try, so in a chat with a full budget
	// the holds can continue for ever. A later hold drops the waiting edit
	// or the queued message.
	closedHoldLimit = 5 * time.Minute
	// tailFirst is the run time of a terminal call before its time and its lines show.
	tailFirst = 10 * time.Second
	// defaultTailEvery is the time between two tail updates in a private chat.
	defaultTailEvery = 10 * time.Second
	// tailSep goes between a tool line and its elapsed time.
	tailSep = " · "
)

// ToolLine returns ToolLineWithin with the default preview limit.
func ToolLine(mode, tool, preview, argsJSON string) string {
	return ToolLineWithin(mode, tool, preview, argsJSON, 0)
}

// ToolLineWithin returns the status line for one tool call.
//
//   - "all" and "new" give `{emoji} {tool}: "{preview}"`, with the preview
//     cut to limit characters, or `{emoji} {tool}...` with no preview.
//     A limit of 0 or less uses 40.
//   - "verbose" gives `{emoji} {tool}({keys})` and the JSON arguments on the
//     next line. Empty arguments give the short form with the full preview.
func ToolLineWithin(mode, tool, preview, argsJSON string, limit int) string {
	preview = oneLine(preview)
	emoji := tools.Emoji(tool)
	if mode == "verbose" {
		if keys, compact, ok := argKeys(argsJSON); ok {
			return fmt.Sprintf("%s %s(%s)\n%s", emoji, tool, strings.Join(keys, ", "), compact)
		}
	} else {
		preview = cutPreview(preview, limit)
	}
	if preview == "" {
		return emoji + " " + tool + "..."
	}
	return fmt.Sprintf("%s %s: \"%s\"", emoji, tool, preview)
}

// oneLine replaces each run of white space in s with one space.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// cutPreview cuts s to limit characters, with "..." at the end of a cut. A
// limit of 0 or less uses previewMax.
func cutPreview(s string, limit int) string {
	if limit <= 0 {
		limit = previewMax
	}
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	if limit <= 3 {
		return string(r[:limit])
	}
	return string(r[:limit-3]) + "..."
}

// argKeys returns the top-level keys of a JSON object in their order, and
// the compact JSON. ok is false for an empty object or a value that is not an
// object.
func argKeys(argsJSON string) (keys []string, compact string, ok bool) {
	var buf bytes.Buffer
	if err := json.Compact(&buf, []byte(argsJSON)); err != nil {
		return nil, "", false
	}
	dec := json.NewDecoder(strings.NewReader(argsJSON))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, "", false
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, "", false
		}
		k, _ := t.(string)
		keys = append(keys, k)
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return nil, "", false
		}
	}
	return keys, buf.String(), len(keys) > 0
}

// Source is the origin of a tool call. The zero value is the main agent of
// the turn. A delegate_task child has the number of its batch and its name.
type Source struct {
	Batch uint64
	Child string
}

// groupKey identifies one line of the open bubble in "all" mode.
type groupKey struct {
	src  Source
	tool string
}

// statusGroup is the line of one group key and the number of its calls.
type statusGroup struct {
	idx   int // the index in Status.lines
	count int
}

// closedEdit is the last text of a closed bubble. The edit that closed the
// bubble failed for a short time, so the timer tries it again.
type closedEdit struct {
	msgID int
	text  string
	tries int
}

// queuedSend is a new message that waits in the send queue. When deletable is
// true, the sent message ID goes into Status.ids for the cleanup.
type queuedSend struct {
	text      string
	silent    bool
	deletable bool
}

// tailEntry is one running terminal call that shows its elapsed time, and its last output
// lines when read is not nil. elapsed is "" until the first update.
type tailEntry struct {
	src        Source
	read       func() ([]byte, bool)
	start, due time.Time
	elapsed    string
	block      []string
}

// movedLine is a line with a running tail that a split moves into the new bubble.
type movedLine struct {
	src  Source
	idx  int
	line string
}

// Status is the tool progress message of one run. All lines go
// into one message that is edited in place, at most once per Interval. A
// timer sends a pending edit when no new line arrives. The methods are safe
// for concurrent use. A running terminal call can also show its elapsed time and its last
// output lines (StartTail).
type Status struct {
	C        *Client
	ChatID   int64
	ThreadID string
	Mode     string
	Interval time.Duration
	// PreviewChars is the preview limit of a tool line. 0 uses 40.
	PreviewChars int
	Now          func() time.Time
	Cleanup      bool
	Log          *slog.Logger
	// FlushTimer starts the timer of a later flush and returns its stop function. Nil
	// means time.AfterFunc. Tests give a fake timer.
	FlushTimer func(d time.Duration, f func()) (stop func() bool)
	// TailLines builds the block lines of a terminal tail from the raw output. Nil shows the
	// elapsed time only.
	TailLines func(raw []byte, mid bool) []string
	// TailEvery is the time between two tail updates. 0 means 10 s.
	TailEvery time.Duration

	mu         sync.Mutex
	lines      []string                 // the lines of the open bubble
	msgID      int                      // the open bubble, 0 before its first send
	shown      string                   // the text that the open bubble shows
	groups     map[groupKey]statusGroup // the lines of the open bubble in "all" mode
	lastKey    groupKey                 // the key of the last call, for "new" mode
	lastLine   string                   // the line of the last call, with no count
	noEdit     bool                     // set after a permanent edit error: send each line alone
	splitting  bool                     // set while split closes the full bubble
	waiting    []closedEdit             // the edits of closed bubbles to try again, oldest first
	queue      []queuedSend             // the new messages that wait for a send, oldest first
	lastEdit   time.Time
	floodUntil time.Time
	holdUntil  time.Time   // the end of the last pace hold of a first send
	editHeld   bool        // the last forced edit got a pace hold and sent nothing
	ids        []int       // every status message, for the cleanup
	timer      func() bool // the stop function of the pending timer, nil when no timer waits
	timerGen   uint64      // the generation of the pending timer, for onTimer
	flushCtx   context.Context
	closed     bool
	closedAt   time.Time      // the time of Close
	tails      []*tailEntry   // the running terminal calls with a tail, oldest first
	lineIdx    map[Source]int // the newest line of each source in the open bubble
	tailTimer  func() bool    // the stop function of the tail timer, nil when none waits
	tailGen    uint64         // the generation of the tail timer, for onTail
	// tailAfter starts the tail timer. Nil means time.AfterFunc. Tests replace it.
	tailAfter func(d time.Duration, f func()) (stop func() bool)
}

// Add adds the line for one tool call from src. The main agent gets the
// ToolLine form. A delegate_task child gets `🔀 [i/n] tool "preview"` in all
// modes, with the preview cut to 40 characters and no arguments. In "all"
// mode, each source and tool has one line in the open bubble. A new call
// replaces that line with its own preview and the count "(×N)". "new" mode
// adds a line only when the source or the tool changes, and "off" mode does
// nothing. The todo_list call of the main agent gets no line, because the plan
// messages show the list.
func (s *Status) Add(ctx context.Context, src Source, tool, preview, args string) {
	if src == (Source{}) && tool == "todo_list" {
		return
	}
	mode := s.mode()
	if mode == "off" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	key := groupKey{src: src, tool: tool}
	if mode == "new" && key == s.lastKey {
		return
	}
	s.lastKey = key
	s.flushCtx = context.WithoutCancel(ctx)
	var line string
	if src.Child != "" {
		line = tools.ChildProgressLine(src.Child, tool, cutPreview(oneLine(preview), s.PreviewChars))
	} else {
		line = ToolLineWithin(mode, tool, preview, args, s.PreviewChars)
	}
	line = cutUTF16(line, statusTextLimit)

	if s.noEdit {
		// No line can change: send each new line once, with no groups.
		if mode != "verbose" && line == s.lastLine {
			return
		}
		s.lastLine = line
		s.sendLine(ctx, line)
		return
	}
	s.lastLine = line
	if g, ok := s.groups[key]; ok && mode == "all" {
		old := s.lines[g.idx]
		s.lines[g.idx] = fmt.Sprintf("%s (×%d)", line, g.count+1)
		if s.fits(s.lines) {
			g.count++
			s.groups[key] = g
			s.setLineIdx(src, g.idx)
			s.flush(ctx, false)
			return
		}
		// The update does not fit. Close the bubble with its old text, and
		// start the line again in a new bubble.
		s.lines[g.idx] = old
		if s.split(ctx) {
			return
		}
	} else if len(s.lines) > 0 && !s.fits(append(slices.Clone(s.lines), line)) {
		if s.split(ctx) {
			return
		}
	}
	if mode == "all" {
		if s.groups == nil {
			s.groups = map[groupKey]statusGroup{}
		}
		s.groups[key] = statusGroup{idx: len(s.lines), count: 1}
	}
	s.lines = append(s.lines, line)
	s.setLineIdx(src, len(s.lines)-1)
	s.flush(ctx, false)
}

// setLineIdx records that line i of the open bubble is the newest line of src. s.mu is
// held.
func (s *Status) setLineIdx(src Source, i int) {
	if s.lineIdx == nil {
		s.lineIdx = map[Source]int{}
	}
	s.lineIdx[src] = i
}

// SetGoalLine sends the goal line of the turn as its own silent message in each mode. The
// cleanup deletes it, except in "off" mode.
func (s *Status) SetGoalLine(ctx context.Context, line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.flushCtx = context.WithoutCancel(ctx)
	s.enqueue(ctx, cutUTF16(line, statusTextLimit), true, s.mode() != "off")
}

// SetPlan sends the plan message of one todo_list call of the main agent. before is the
// list before the call, and after is the list after the call. The message closes the open
// bubble, so the next tool line goes out below it. "off" mode sends no plan message.
func (s *Status) SetPlan(ctx context.Context, before, after []tools.TodoItem) {
	if s.mode() == "off" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	text, done := planMessage(before, after)
	if text == "" {
		return
	}
	s.flushCtx = context.WithoutCancel(ctx)
	s.closeBubble(ctx)
	// The next tool line is not a repeat of the line above the plan message.
	s.lastLine, s.lastKey = "", groupKey{}
	// The cleanup keeps the done list.
	s.enqueue(ctx, text, true, !done)
}

// textOf returns the text of a bubble with lines, at most statusTextLimit UTF-16 units.
// s.mu is held.
func (s *Status) textOf(lines []string) string {
	text, _ := s.compose(lines)
	return cutUTF16(text, statusTextLimit)
}

// fits reports whether the text of a bubble with lines fits in statusTextLimit with no
// cut. s.mu is held.
func (s *Status) fits(lines []string) bool {
	_, ok := s.compose(lines)
	return ok
}

// compose returns the text of a bubble with lines before the cut. A bubble shows tool
// lines. A line with a shown tail also gets its elapsed time at the end of its first text
// line and, under the line, its output lines with a 2-space indent. A "verbose" line has
// its JSON arguments on a second text line, so the time goes before them. ok is true when
// the text fits in statusTextLimit. s.mu is held.
func (s *Status) compose(lines []string) (text string, ok bool) {
	deco := s.tailDecor()
	if len(deco) == 0 {
		text = strings.Join(lines, "\n")
		return text, UTF16Len(text) <= statusTextLimit
	}
	var b strings.Builder
	for i, l := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		e := deco[i]
		if e == nil {
			b.WriteString(l)
			continue
		}
		head, args, multi := strings.Cut(l, "\n")
		b.WriteString(head)
		b.WriteString(tailSep)
		b.WriteString(e.elapsed)
		if multi {
			b.WriteByte('\n')
			b.WriteString(args)
		}
		for _, bl := range e.block {
			// A blank line tells nothing, so it never shows.
			if strings.TrimSpace(bl) != "" {
				b.WriteString("\n  ")
				b.WriteString(bl)
			}
		}
	}
	text = b.String()
	return text, UTF16Len(text) <= statusTextLimit
}

// tailDecor returns the shown tail of each line index of the open bubble. s.mu is held.
func (s *Status) tailDecor() map[int]*tailEntry {
	var out map[int]*tailEntry
	for _, e := range s.tails {
		i, ok := s.lineIdx[e.src]
		if !ok || e.elapsed == "" {
			continue
		}
		if out == nil {
			out = map[int]*tailEntry{}
		}
		out[i] = e
	}
	return out
}

// planMarker returns the marker of an item line for status.
func planMarker(status string) string {
	switch status {
	case "completed":
		return "[x]"
	case "in_progress":
		return "[>]"
	case "cancelled":
		return "[~]"
	default:
		return "[ ]"
	}
}

// split closes the full bubble with its last lines, and opens a new one. It
// returns true when the flush found a permanent edit error. Then the flush
// sent the line of the call alone, and the caller must stop. The lines of the running
// tails move into the new bubble. s.mu is held.
func (s *Status) split(ctx context.Context) bool {
	moved := s.detachTails()
	if s.msgID == 0 {
		// The flush holds a bubble that waits for its first send, so the
		// lines of the bubble must go into the send queue.
		s.closeBubble(ctx)
		s.reattach(moved)
		return false
	}
	s.splitting = true
	s.flush(ctx, true)
	s.splitting = false
	s.keepFailedEdit()
	s.openBubble()
	s.reattach(moved)
	return s.noEdit
}

// detachTails returns the plain line of each source with a running tail in the open
// bubble, in line order, and removes the line indexes. The closed bubble then keeps the
// plain lines. s.mu is held.
func (s *Status) detachTails() []movedLine {
	var out []movedLine
	for _, e := range s.tails {
		if i, ok := s.lineIdx[e.src]; ok && i < len(s.lines) {
			out = append(out, movedLine{src: e.src, idx: i, line: s.lines[i]})
		}
	}
	slices.SortFunc(out, func(a, b movedLine) int { return a.idx - b.idx })
	out = slices.CompactFunc(out, func(a, b movedLine) bool { return a.src == b.src })
	s.lineIdx = nil
	return out
}

// reattach adds the moved lines to the open bubble, so each tail shows under its line
// again. s.mu is held.
func (s *Status) reattach(moved []movedLine) {
	for _, m := range moved {
		s.lines = append(s.lines, m.line)
		s.setLineIdx(m.src, len(s.lines)-1)
	}
}

// Reset closes the open bubble, so the next tool line starts a new message
// below the streamed answer. The closed bubble gets its pending lines first.
// A bubble that waits for its first send goes into the send queue.
func (s *Status) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	ctx := context.Background()
	if s.flushCtx != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(s.flushCtx, flushTimeout)
		defer cancel()
	}
	s.closeBubble(ctx)
	s.lastLine, s.lastKey = "", groupKey{}
}

// Close closes the open bubble and sends the queue one time. It deletes all
// status messages when Cleanup and success are both true. Add does nothing
// after Close. The timer still tries the failed edits of closed bubbles, so
// the final counts can arrive later. A pace hold that comes closedHoldLimit
// or more after Close drops the edit or the queued message.
func (s *Status) Close(ctx context.Context, success bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	s.closedAt = s.now()
	// A tail after Close has no bubble to show in.
	s.tails = nil
	s.stopTail()
	cleanup := s.Cleanup && success
	if cleanup {
		// Do not send a message that the cleanup deletes next.
		s.dropDeletable()
		// The cleanup also deletes a sent open bubble, so it gets no last edit.
		s.editHeld = false
		s.openBubble()
	} else {
		s.closeBubble(ctx)
	}
	s.stopTimer()
	// After Close, sendQueue drops an entry on a network error or a 5xx. An entry
	// that waits for a flood wait stays, and the timer sends it later.
	if wait := s.sendQueue(ctx); wait > 0 {
		s.armTimer(wait)
	}
	if cleanup {
		// A deleted message needs no edit.
		s.waiting = nil
		for _, id := range s.ids {
			if err := s.C.DeleteMessage(ctx, s.ChatID, id); err != nil {
				s.logger().Info("telegram status delete failed", "err", err.Error())
			}
		}
	} else if len(s.waiting) > 0 {
		s.armTimer(s.editWait())
	}
}

// dropDeletable removes the queue entries that the cleanup deletes. The other
// entries keep their order. A bubble that waits for its first send loses its
// lines, because the cleanup deletes it too. s.mu is held.
func (s *Status) dropDeletable() {
	s.queue = slices.DeleteFunc(s.queue, func(e queuedSend) bool { return e.deletable })
	if s.msgID == 0 {
		s.lines, s.groups, s.lineIdx = nil, nil, nil
	}
}

// DropCleanupEntries drops the queued messages that the cleanup of a successful turn
// deletes, so they do not go out before the final answer.
func (s *Status) DropCleanupEntries(success bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Cleanup && success {
		s.dropDeletable()
	}
}

// Drain sends the queue, oldest first, and then a bubble that waits for its
// first send. Thus the tool lines before an answer message go out above it. It
// holds s.mu for one send at a time, so the timer and the setters can run
// between two sends. A send can wait inline for a short flood wait
// (maxInlineFloodWait) with s.mu held. Drain waits for a longer flood wait
// without s.mu. It returns when the queue is empty, when ctx ends, or after
// flushTimeout. The timer sends the entries that are left.
func (s *Status) Drain(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	deadline := s.now().Add(flushTimeout)
	for {
		s.mu.Lock()
		wait := s.sendQueueN(ctx, 1)
		more := wait == 0 && len(s.queue) > 0
		if more && (ctx.Err() != nil || !s.now().Before(deadline)) {
			// The timer sends the entries that are left.
			wait, more = s.interval(), false
		} else if wait == 0 && !more {
			wait = s.sendHeld(ctx)
		}
		if wait > 0 && !s.closed {
			s.armTimer(wait)
		}
		s.mu.Unlock()
		if more {
			continue
		}
		if wait <= 0 {
			return
		}
		left := deadline.Sub(s.now())
		if left <= 0 {
			return
		}
		t := time.NewTimer(min(wait, left))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// sendHeld sends a bubble that waits for its first send. It returns the wait
// before the next try during a flood wait, else 0. s.mu is held.
func (s *Status) sendHeld(ctx context.Context) time.Duration {
	if s.msgID != 0 || len(s.lines) == 0 || s.noEdit || s.closed {
		return 0
	}
	s.flush(ctx, true)
	if s.msgID == 0 {
		now := s.now()
		return max(s.floodUntil.Sub(now), s.holdUntil.Sub(now), 0)
	}
	return 0
}

// keepFailedEdit runs after the forced flush of a bubble that closes. When
// the edit failed for a short time or for a flood wait, it keeps the text
// for the timer. A permanent error set noEdit, and a send error left no
// message to edit. s.mu is held.
func (s *Status) keepFailedEdit() {
	text := s.textOf(s.lines)
	held := s.editHeld
	s.editHeld = false
	if s.msgID == 0 || s.noEdit || text == s.shown {
		return
	}
	// A held edit sent no request, so it is not a try.
	tries := 1
	if held {
		tries = 0
	}
	s.waiting = append(s.waiting, closedEdit{msgID: s.msgID, text: text, tries: tries})
}

func (s *Status) openBubble() {
	s.stopTimer()
	s.lines, s.msgID, s.shown, s.groups, s.lineIdx = nil, 0, "", nil, nil
	if len(s.waiting) > 0 || len(s.queue) > 0 {
		s.armTimer(s.editWait())
	}
}

// editClosed tries the waiting edits of closed bubbles, oldest first. It
// returns false when an edit must wait for the interval or for a flood wait.
// Then the timer runs again later. s.mu is held.
func (s *Status) editClosed(ctx context.Context) bool {
	for len(s.waiting) > 0 {
		if wait := s.editWait(); wait > 0 {
			s.armTimer(wait)
			return false
		}
		e := &s.waiting[0]
		now := s.now()
		_, err := interimClient(s.C).EditMessageText(ctx, EditMessageTextParams{ChatID: s.ChatID, MessageID: e.msgID, Text: e.text})
		// A pace hold sent no request, so it is not a try and sets no lastEdit.
		if hold, ok := isPaceHold(err); ok {
			if s.holdTooLate() {
				s.logger().Info("telegram status edit of a closed bubble held too long after close, drop it",
					"wait_s", hold.Seconds())
				s.waiting = s.waiting[1:]
				continue
			}
			s.logger().Debug("telegram status pace hold", "kind", "closed_edit", "wait_s", hold.Seconds())
			s.armTimer(hold)
			return false
		}
		e.tries++
		s.lastEdit = now
		if err != nil && !isNotModified(err) {
			wait, flood := floodWait(err)
			if flood {
				s.floodUntil = now.Add(max(wait, s.interval()))
			}
			switch {
			case !flood && !isTransient(err):
				// The message cannot be edited. Only this bubble keeps its
				// old text, and the open bubble is not affected.
				s.logger().Info("telegram status edit of a closed bubble failed, drop it", "err", err.Error())
			case e.tries >= maxClosedEditTries:
				s.logger().Info("telegram status edit of a closed bubble failed too many times, drop it",
					"err", err.Error(), "tries", e.tries)
			default:
				s.logger().Info("telegram status edit of a closed bubble failed, retry later", "err", err.Error())
				continue
			}
		}
		s.waiting = s.waiting[1:]
	}
	return true
}

// holdTooLate reports whether a pace hold comes closedHoldLimit or more after
// Close. Then the held edit or message must not wait again. s.mu is held.
func (s *Status) holdTooLate() bool {
	return s.closed && !s.now().Before(s.closedAt.Add(closedHoldLimit))
}

// stopIdleTimer stops the timer when no closed bubble waits for an edit and
// no new message waits in the send queue. s.mu is held.
func (s *Status) stopIdleTimer() {
	if len(s.waiting) == 0 && len(s.queue) == 0 {
		s.stopTimer()
	}
}

// editWait returns the time until the next edit can go out. s.mu is held.
func (s *Status) editWait() time.Duration {
	now := s.now()
	return max(s.lastEdit.Add(s.interval()).Sub(now), s.floodUntil.Sub(now))
}

// flush shows the open bubble text. Without force, an edit waits for the
// interval and for a flood wait, and a timer sends it later. s.mu is held.
func (s *Status) flush(ctx context.Context, force bool) {
	text := s.textOf(s.lines)
	// A bubble with no tool line has no text, so it never goes out.
	if text == "" || text == s.shown {
		s.stopIdleTimer()
		return
	}
	now := s.now()
	if s.msgID == 0 {
		// A new bubble must not go out above a message that waits in the queue.
		if len(s.queue) > 0 || now.Before(s.floodUntil) {
			s.armTimer(max(s.floodUntil.Sub(now), 0))
			return
		}
		m, err := s.send(ctx, text, false)
		if hold, ok := isPaceHold(err); ok {
			s.logger().Debug("telegram status pace hold", "kind", "send", "wait_s", hold.Seconds())
			s.holdUntil = now.Add(hold)
			s.armTimer(hold)
			return
		}
		if err != nil {
			s.logger().Info("telegram status send failed", "err", err.Error())
			if wait, ok := floodWait(err); ok {
				s.floodUntil = now.Add(max(wait, s.interval()))
				s.armTimer(s.floodUntil.Sub(now))
			}
			return
		}
		s.msgID, s.shown, s.lastEdit = m.MessageID, text, now
		s.ids = append(s.ids, m.MessageID)
		s.stopIdleTimer()
		return
	}
	if !force {
		// The waiting edits of closed bubbles go first. The timer sends
		// them, and then this edit.
		if wait := s.editWait(); wait > 0 || len(s.waiting) > 0 {
			s.armTimer(max(wait, 0))
			return
		}
	}
	_, err := interimClient(s.C).EditMessageText(ctx, EditMessageTextParams{ChatID: s.ChatID, MessageID: s.msgID, Text: text})
	if hold, ok := isPaceHold(err); ok {
		s.logger().Debug("telegram status pace hold", "kind", "edit", "wait_s", hold.Seconds())
		s.editHeld = force
		s.armTimer(hold)
		return
	}
	s.editHeld = false
	s.lastEdit = now
	switch {
	case err == nil || isNotModified(err):
		s.shown = text
		s.stopIdleTimer()
	case isTransient(err):
		// Keep the edits. The next line or the timer tries again.
		s.logger().Info("telegram status edit failed, retry later", "err", err.Error())
		s.armTimer(s.interval())
	default:
		if wait, ok := floodWait(err); ok {
			s.floodUntil = now.Add(max(wait, s.interval()))
			s.logger().Info("telegram status flood control, back off", "wait_s", wait.Seconds())
			s.armTimer(s.floodUntil.Sub(now))
			return
		}
		// A permanent error: the message cannot be edited. Send each new
		// line as its own message (Hermes).
		s.logger().Info("telegram status edit failed, send each line", "err", err.Error())
		s.noEdit = true
		s.stopIdleTimer()
		if line := s.noEditLine(); line != "" {
			s.sendLine(ctx, line)
		}
	}
}

// noEditLine returns the line to send when edits stop. In "all" mode it is
// the group line of the last call, so the count stays visible. The last line
// of the bubble can be an earlier group. During a split, the group line in the
// full bubble does not have the new call yet, so the line of the call goes
// out. A line that the bubble shows already is not sent again. s.mu is held.
func (s *Status) noEditLine() string {
	if s.mode() != "all" || s.splitting {
		return s.lastLine
	}
	g, ok := s.groups[s.lastKey]
	if !ok {
		return s.lastLine
	}
	line := s.lines[g.idx]
	for shown := range strings.SplitSeq(s.shown, "\n") {
		if shown == line {
			return ""
		}
	}
	return line
}

// sendLine sends line as its own message. The line goes through the send
// queue, so it does not go out above a message that waits. s.mu is held.
func (s *Status) sendLine(ctx context.Context, line string) {
	s.enqueue(ctx, line, false, true)
}

// enqueue puts a new message at the end of the send queue. The message goes
// out at once when no other message waits and no flood wait runs. s.mu is
// held.
func (s *Status) enqueue(ctx context.Context, text string, silent, deletable bool) {
	s.queue = append(s.queue, queuedSend{text: text, silent: silent, deletable: deletable})
	if len(s.queue) > 1 {
		// The timer runs for the head of the queue.
		return
	}
	if wait := s.sendQueue(ctx); wait > 0 {
		s.armTimer(wait)
	}
}

// sendQueue sends the waiting messages, oldest first. It returns 0 when the
// queue is empty, else the wait before the next try. s.mu is held.
func (s *Status) sendQueue(ctx context.Context) time.Duration {
	return s.sendQueueN(ctx, 0)
}

// sendQueueN is sendQueue that stops after n sent messages. n <= 0 means no
// limit. It returns 0 also when it stops at n. s.mu is held.
func (s *Status) sendQueueN(ctx context.Context, n int) time.Duration {
	sent := 0
	for len(s.queue) > 0 && (n <= 0 || sent < n) {
		now := s.now()
		if now.Before(s.floodUntil) {
			return s.floodUntil.Sub(now)
		}
		e := s.queue[0]
		m, err := s.send(ctx, e.text, e.silent)
		if hold, ok := isPaceHold(err); ok {
			if s.holdTooLate() {
				s.logger().Info("telegram status send held too long after close, drop it", "wait_s", hold.Seconds())
				s.queue = s.queue[1:]
				continue
			}
			// The entry stays at the head, and floodUntil does not change.
			s.logger().Debug("telegram status pace hold", "kind", "send", "wait_s", hold.Seconds())
			return hold
		}
		if err == nil {
			if e.deletable {
				s.ids = append(s.ids, m.MessageID)
			}
			s.queue = s.queue[1:]
			sent++
			continue
		}
		if wait, ok := floodWait(err); ok {
			// The entry stays at the head, also after Close.
			s.floodUntil = now.Add(max(wait, s.interval()))
			s.logger().Info("telegram status flood control, back off", "wait_s", wait.Seconds())
			return s.floodUntil.Sub(now)
		}
		var ae *APIError
		retry := !errors.As(err, &ae) || ae.Code >= 500
		// After Close, no new event can come, so a closed Status must not
		// try a failed send for ever.
		if retry && !s.closed {
			s.logger().Info("telegram status send failed, retry later", "err", err.Error())
			return s.interval()
		}
		s.logger().Info("telegram status send failed, drop it", "err", err.Error())
		s.queue = s.queue[1:]
	}
	return 0
}

// closeBubble closes the open bubble and opens a new one. A sent bubble gets
// its pending lines, but no forced edit during a flood wait. A bubble that
// waits for its first send goes into the send queue, so its lines stay.
// s.mu is held.
func (s *Status) closeBubble(ctx context.Context) {
	s.editHeld = false
	// The last text of the closed bubble has no time and no block.
	s.lineIdx = nil
	switch {
	case s.msgID != 0 && !s.noEdit:
		if !s.now().Before(s.floodUntil) {
			s.flush(ctx, true)
		}
		s.keepFailedEdit()
	case s.msgID == 0 && len(s.lines) > 0:
		s.enqueue(ctx, s.textOf(s.lines), false, true)
	}
	s.openBubble()
}

// send sends text as a new message. A silent message makes no sound.
func (s *Status) send(ctx context.Context, text string, silent bool) (Message, error) {
	p := SendMessageParams{ChatID: s.ChatID, Text: text, DisableNotification: silent}
	if id, ok := ThreadParam(s.ThreadID, false); ok {
		p.MessageThreadID = id
	}
	return queueClient(s.C).SendMessage(ctx, p)
}

// armTimer starts the timer for a later flush. The callback gets the
// generation of this timer. s.mu is held.
func (s *Status) armTimer(d time.Duration) {
	if s.timer != nil {
		return
	}
	s.timerGen++
	gen := s.timerGen
	f := func() { s.onTimer(gen) }
	if s.FlushTimer != nil {
		s.timer = s.FlushTimer(d, f)
		return
	}
	s.timer = time.AfterFunc(d, f).Stop
}

// onTimer sends the edits that waited for the interval or for a flood wait.
// gen is the generation of the timer that fired. A timer can fire while
// stopTimer stops it, and then its callback waits for s.mu. When gen is not
// the current generation, that timer was stopped, so the callback does
// nothing. It does not touch s.timer, which can be the handle of a newer
// timer.
func (s *Status) onTimer(gen uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if gen != s.timerGen {
		return
	}
	s.timer = nil
	if s.flushCtx == nil {
		return
	}
	ctx, cancel := context.WithTimeout(s.flushCtx, flushTimeout)
	defer cancel()
	// The queue goes first, so the new messages keep the order of the events. The
	// edits and the open bubble wait for the next timer.
	if wait := s.sendQueue(ctx); wait > 0 {
		s.armTimer(wait)
		return
	}
	// After Close, and after a permanent edit error, only the closed
	// bubbles get edits.
	if !s.editClosed(ctx) || s.closed || s.noEdit {
		return
	}
	s.flush(ctx, false)
}

// stopTimer stops the pending timer. It changes the generation, so a
// callback of that timer that fired already does nothing. s.mu is held.
func (s *Status) stopTimer() {
	if s.timer != nil {
		s.timer()
		s.timer = nil
		s.timerGen++
	}
}

// StartTail shows the elapsed time of a running terminal call of src after 10 s, and the
// last output lines from read under the newest line of src. A nil read shows the time
// only. The time and the lines update each TailEvery through the flush, so the edit pacing
// and the pace holds stay the same. stop removes both, and the line is the same as before.
// "off" mode and a message that cannot be edited show nothing.
func (s *Status) StartTail(ctx context.Context, src Source, read func() ([]byte, bool)) (stop func()) {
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
	e := &tailEntry{src: src, read: read, start: now, due: now.Add(tailFirst)}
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

// mode returns Mode, with "all" for an empty value.
func (s *Status) mode() string {
	if s.Mode == "" {
		return "all"
	}
	return s.Mode
}

func (s *Status) interval() time.Duration {
	if s.Interval <= 0 {
		return defaultStatusInterval
	}
	return s.Interval
}

func (s *Status) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

func (s *Status) logger() *slog.Logger {
	if s.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return s.Log
}

// floodError is a rate-limit reply with a wait that is too long to do inline.
type floodError struct{ RetryAfter time.Duration }

func (e *floodError) Error() string {
	return fmt.Sprintf("telegram flood control: retry after %s", e.RetryAfter)
}

// noWaitClient returns a copy of c for status and stream calls. On a
// rate-limit reply it waits once inline when the wait is 5 s or less. Else
// the call fails at once with a *floodError, so the caller can back off
// without a block (Hermes edit_message).
func noWaitClient(c *Client) *Client {
	cc := *c
	cc.inlineWaited = new(bool)
	return &cc
}

// floodWait reports whether err is a rate-limit error, and the wait.
func floodWait(err error) (time.Duration, bool) {
	var fe *floodError
	if errors.As(err, &fe) {
		return fe.RetryAfter, true
	}
	var ae *APIError
	if errors.As(err, &ae) && ae.Code == 429 {
		return time.Duration(ae.RetryAfter) * time.Second, true
	}
	return 0, false
}

// isNotModified reports whether err says that the new text equals the old
// text. That is not a failure.
func isNotModified(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && strings.Contains(strings.ToLower(ae.Description), "not modified")
}

// isTransient reports whether err is a network error and not a reply from
// Telegram. The next call can work.
func isTransient(err error) bool {
	var ae *APIError
	var fe *floodError
	var ph *paceHold
	return !errors.As(err, &ae) && !errors.As(err, &fe) && !errors.As(err, &ph)
}

// cutUTF16 cuts s to at most limit UTF-16 code units, at a rune border.
func cutUTF16(s string, limit int) string {
	if UTF16Len(s) <= limit {
		return s
	}
	return SplitUTF16(s, limit)[0]
}
