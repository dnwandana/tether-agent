// Package limitwait plans the wait for work that stopped at a provider limit. It does no I/O
// and it reads no clock. The caller gives each time.
package limitwait

import "time"

const (
	// Slack is the time after a known reset before the next start.
	Slack = time.Minute
	// MaxLate is the longest wait with no known reset. A start that is later than its plan by
	// more than this time is too old to run with no question.
	MaxLate = 24 * time.Hour
	// MaxContinues is the number of continuations with no message of the owner.
	MaxContinues = 3
	// StoppedKeep is the time that a stopped wait stays.
	StoppedKeep = 30 * 24 * time.Hour
)

// busyFirst is the first step of a busy limit, which usually ends soon.
const busyFirst = 2 * time.Minute

// Input holds the facts that Plan uses. A zero ResetAt means that the reset is not known.
type Input struct {
	// ResetAt is the reset time of the limit, Since is the start of the wait, and Now is the
	// current time.
	ResetAt, Since, Now time.Time
	// Busy marks a limit of a busy provider. A known reset wins over it.
	Busy bool
	// Tries is the number of tries in a row.
	Tries int
	// Max is the longest permitted wait. A value of 0 or less means no wait.
	Max time.Duration
}

// Plan returns the time of the next start. ok is false, and next is zero, when the wait is
// off or when the next start is after the end of the wait.
func Plan(in Input) (next time.Time, ok bool) {
	if in.Max <= 0 {
		return time.Time{}, false
	}
	var end time.Time
	if !in.ResetAt.IsZero() {
		end = in.Since.Add(in.Max)
		next = in.ResetAt.Add(Slack)
		// The step after a try stops a reset that is always a short time ahead from many
		// calls.
		earliest := in.Now
		if in.Tries > 0 {
			earliest = in.Now.Add(step(in.Tries - 1))
		}
		if next.Before(earliest) {
			next = earliest
		}
	} else {
		end = End(in.Since, in.Max)
		switch {
		case !in.Busy:
			next = in.Now.Add(step(in.Tries))
		case in.Tries <= 0:
			next = in.Now.Add(busyFirst)
		default:
			next = in.Now.Add(step(in.Tries - 1))
		}
	}
	if next.After(end) {
		return time.Time{}, false
	}
	return next, true
}

// step returns the wait of step n, where 0 is the first step.
func step(n int) time.Duration {
	switch {
	case n <= 0:
		return 15 * time.Minute
	case n == 1:
		return 30 * time.Minute
	}
	return time.Hour
}

// End returns the end of a wait with no known reset. The end is since plus the smaller of
// MaxLate and max.
func End(since time.Time, max time.Duration) time.Time {
	return since.Add(min(MaxLate, max))
}

// ResetText formats a reset time in the zone of now. It adds the day when the date differs.
func ResetText(at, now time.Time) string {
	at = at.In(now.Location())
	ay, am, ad := at.Date()
	ny, nm, nd := now.Date()
	if ay == ny && am == nm && ad == nd {
		return at.Format("15:04 MST")
	}
	return at.Format("Mon 2 Jan 15:04 MST")
}
