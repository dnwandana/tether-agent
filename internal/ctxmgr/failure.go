package ctxmgr

import (
	"errors"
	"fmt"
	"time"

	"github.com/dnwandana/tether-agent/internal/provider"
)

// The causes of a failed compaction that a result of the summary call does not give.
const (
	causeTimeout summaryCause = "the summary call took too long"
	causeSave    summaryCause = "the summary could not be saved"
)

// failState is the failure state of one session. It is in memory only, so a restart clears it.
type failState struct {
	times int       // the failed compactions in a row
	last  time.Time // the end of the last failed compaction
}

// waitAfter returns the time from failure number n in a row to the next automatic try.
func waitAfter(n int) time.Duration {
	switch n {
	case 1:
		return time.Minute
	case 2:
		return 5 * time.Minute
	}
	return 15 * time.Minute
}

// failureWait returns waitAfter(n), but at most 1 minute when size is over 85% of window. Tool
// results can fill the rest of the window in 15 minutes. A window of 0 or less is not known.
func failureWait(n, size, window int) time.Duration {
	if window > 0 && size > window*85/100 {
		return time.Minute
	}
	return waitAfter(n)
}

// FailedError is the error of a failed compaction that the user must know about.
type FailedError struct {
	Times int           // the failed compactions in a row
	Wait  time.Duration // the time until the next automatic try
	Cause error         // the full cause. It can hold a part of a remote body, so show CauseText.
}

// Error returns the text for the log, with the full cause.
func (e *FailedError) Error() string {
	times := "1 time"
	if e.Times != 1 {
		times = fmt.Sprintf("%d times", e.Times)
	}
	return fmt.Sprintf("%v %s in a row; the conversation continues without compaction: %v", ErrCompactionFailed, times, e.Cause)
}

// Is reports whether target is ErrCompactionFailed.
func (e *FailedError) Is(target error) bool { return target == ErrCompactionFailed }

// Unwrap returns the cause.
func (e *FailedError) Unwrap() error { return e.Cause }

// CauseText returns the short cause for the user: the fixed text of a summaryCause, else
// provider.ShortCause.
func (e *FailedError) CauseText() string {
	if c, ok := errors.AsType[summaryCause](e.Cause); ok {
		return string(c)
	}
	return provider.ShortCause(e.Cause)
}

// now returns the time of the failure state.
func (c *Compactor) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// waiting reports whether the wait after the last failure of the session still runs. size is the
// size of the view.
func (c *Compactor) waiting(sessionID string, size, window int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.failures[sessionID]
	return ok && c.now().Sub(st.last) < failureWait(st.times, size, window)
}

// fail counts one failure of the session and starts a new wait. It returns a *FailedError at
// each multiple of context.compact_max_failures (maxFailures when the key is 0), and at each
// failure when force is true. Else it returns nil.
//
// A limit (provider.LimitOf) is not a fault of the compaction, so it changes no state. fail then
// returns nil, or with force a *FailedError with the earlier failures and no wait.
func (c *Compactor) fail(sessionID string, cause error, size, window int, force bool) error {
	if l, ok := provider.LimitOf(cause); ok {
		c.mu.Lock()
		times := c.failures[sessionID].times
		c.mu.Unlock()
		c.logger().Info("compaction stopped at a provider limit", "session", sessionID, "entry", l.Entry)
		if !force {
			return nil
		}
		return &FailedError{Times: times, Cause: cause}
	}
	c.mu.Lock()
	if c.failures == nil {
		c.failures = map[string]failState{}
	}
	n := c.failures[sessionID].times + 1
	c.failures[sessionID] = failState{times: n, last: c.now()}
	c.mu.Unlock()
	wait := failureWait(n, size, window)
	c.logger().Warn("compaction failed; the turn continues without compaction", "session", sessionID, "failures", n, "wait", wait, "err", cause.Error())
	if !force && n%c.failureLimit() != 0 {
		return nil
	}
	return &FailedError{Times: n, Wait: wait, Cause: cause}
}
