package telegram

import (
	"context"
	"log/slog"
	"strings"
	"time"
)

// stripCursor removes the cursor from the open message. It is best effort.
func (s *Streamer) stripCursor(ctx context.Context) {
	pc, ok := s.savePreview("")
	if !ok {
		return
	}
	err := stripTry(ctx, s.C, s.ChatID, pc, s.logger())
	s.noteFlood(err)
	if err == nil {
		s.lastSent = pc.plain
	}
}

// previewClean is a preview message that still needs a clean after a stream
// failure. plain is the preview text without the cursor. mdv2 is the final
// MarkdownV2 text, or empty.
type previewClean struct {
	msgID int
	plain string
	mdv2  string
}

// stripTry makes one strip edit of the preview. It sends the MarkdownV2 text
// first when there is one, and the plain text when Telegram rejects it. It
// reads no Streamer field, so a timer goroutine can call it. It returns nil
// on success or on "not modified", else the error of the last edit.
func stripTry(ctx context.Context, c *Client, chatID int64, pc previewClean, log *slog.Logger) error {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	// One client for both edits, so a try waits inline at most once.
	nc := noWaitClient(c)
	p := EditMessageTextParams{ChatID: chatID, MessageID: pc.msgID}
	steps := []editStep{{pc.plain, "", "strip_cursor_plain"}}
	if pc.mdv2 != "" {
		steps = []editStep{{pc.mdv2, "MarkdownV2", "strip_cursor"}, steps[0]}
	}
	return editMDV2(ctx, func() *Client { return nc }, p, steps, log)
}

// startStripRetry starts a chain of timers that remove the cursor from the
// preview after a flood failure. The first try runs after wait. The chain
// gets copies of the values that it needs and reads no Streamer field, so it
// does not need s.mu. A turn cancel does not stop it. s.mu is held.
func (s *Streamer) startStripRetry(pc previewClean, wait time.Duration) {
	c, chatID, log, now := s.C, s.ChatID, s.logger(), s.Now
	runCtx := s.runCtx
	if runCtx == nil {
		runCtx = context.Background()
	}
	afterFunc := s.AfterFunc
	if afterFunc == nil {
		afterFunc = func(d time.Duration, f func()) { time.AfterFunc(d, f) }
	}
	clock := func() time.Time {
		if now == nil {
			return time.Now()
		}
		return now()
	}
	deadline := clock().Add(maxStripWait)
	var schedule func(try int, wait time.Duration, last error)
	schedule = func(try int, wait time.Duration, last error) {
		if clock().Add(wait).After(deadline) {
			stripStopped(log, "max wait", last)
			return
		}
		log.Info("telegram cursor strip failed, retry later", "retry_after_s", wait.Seconds(), "try", try)
		afterFunc(wait, func() {
			ctx, cancel := context.WithTimeout(runCtx, flushTimeout)
			defer cancel()
			err := stripTry(ctx, c, chatID, pc, log)
			if err == nil {
				return
			}
			d, ok := stripWait(err)
			switch {
			case !ok:
				stripStopped(log, "error", err)
			case try >= maxStripTries:
				stripStopped(log, "max tries", err)
			default:
				schedule(try+1, d+stripRetryPad, err)
			}
		})
	}
	schedule(1, wait, nil)
}

// stripStopped records that no more tries remove the cursor. err is the last
// error, or nil.
func stripStopped(log *slog.Logger, reason string, err error) {
	if err == nil {
		log.Info("telegram cursor strip stopped", "reason", reason)
		return
	}
	log.Info("telegram cursor strip stopped", "reason", reason, "err", err.Error())
}

// savePreview copies the open preview before a send, because a send moves
// s.msgID and s.lastSent to the new message. ok is true when the preview
// shows the cursor or when mdv2 is set. s.mu is held.
func (s *Streamer) savePreview(mdv2 string) (previewClean, bool) {
	cursor := s.Cfg.Cursor
	hasCursor := cursor != "" && strings.HasSuffix(s.lastSent, cursor)
	pc := previewClean{msgID: s.msgID, plain: s.lastSent, mdv2: mdv2}
	if hasCursor {
		pc.plain = strings.TrimSuffix(s.lastSent, cursor)
	}
	ok := s.msgID != 0 && strings.TrimSpace(pc.plain) != "" && (hasCursor || mdv2 != "")
	return pc, ok
}

// cleanPreview removes the cursor from a saved preview at finish. Under flood
// control, or on a flood error, a timer chain tries again later, so the
// method never waits. s.mu is held.
func (s *Streamer) cleanPreview(ctx context.Context, pc previewClean) {
	if now := s.now(); now.Before(s.floodUntil) {
		s.startStripRetry(pc, s.floodUntil.Sub(now)+stripRetryPad)
		return
	}
	// A flood of another call of the chat also starts the timer chain, so
	// the strip does not wait for the flood end with s.mu held.
	if now, end := s.now(), s.C.Pace.FloodEnd(s.ChatID); now.Before(end) {
		s.startStripRetry(pc, end.Sub(now))
		return
	}
	err := stripTry(ctx, s.C, s.ChatID, pc, s.logger())
	s.noteFlood(err)
	if err == nil {
		if s.msgID == pc.msgID {
			s.lastSent = pc.plain
		}
		return
	}
	if d, ok := stripWait(err); ok {
		s.startStripRetry(pc, d+stripRetryPad)
		return
	}
	stripStopped(s.logger(), "error", err)
}

// stripWait reports whether a strip try can try again later, and the wait.
// A pace wait that is longer than the context of one try gives a *paceHold
// and not a flood error.
func stripWait(err error) (time.Duration, bool) {
	if d, ok := floodWait(err); ok {
		return d, true
	}
	return isPaceHold(err)
}

// deleteStale deletes a preview that the full final text replaced. It uses
// noWaitClient, because the chat is under flood control and s.C can wait for
// a long time. s.mu is held.
func (s *Streamer) deleteStale(ctx context.Context, msgID int) error {
	err := noWaitClient(s.C).DeleteMessage(ctx, s.ChatID, msgID)
	s.noteFlood(err)
	if err != nil {
		s.logger().Info("telegram preview delete failed", "err", err.Error())
	}
	return err
}
