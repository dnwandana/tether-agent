package goals

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// MaxBarrierWait is the default for WaitEnv.MaxBarrier. It is the longest time that a pid or a
// process barrier holds a goal. A process that never exits must not park the goal for ever.
const MaxBarrierWait = 30 * time.Minute

// MaxWaitSeconds is the longest seconds wait of a goal. A rate-limit wait can be some hours,
// and no seconds wait of a goal is longer than one day. A limit wait can be longer.
const MaxWaitSeconds = 24 * 60 * 60

// WaitEnv gives IsWaiting the live facts that a barrier depends on.
type WaitEnv struct {
	// Alive reports if a pid runs. Nil uses PIDAlive.
	Alive func(pid int) bool
	// Proc finds a process in the registry of the session. Nil finds none.
	Proc func(pid int) (tools.ProcInfo, bool)
	// Batches counts the delegate batches that run. Nil counts 0.
	Batches func() int
	// Now is the clock. The zero value uses time.Now.
	Now time.Time
	// MaxBarrier is the longest time that a pid or a process barrier holds a goal. 0 means
	// MaxBarrierWait.
	MaxBarrier time.Duration
}

// BarrierLimit returns the longest time that a pid or a process barrier holds a goal.
func (env WaitEnv) BarrierLimit() time.Duration {
	if env.MaxBarrier <= 0 {
		return MaxBarrierWait
	}
	return env.MaxBarrier
}

func (env WaitEnv) alive(pid int) bool {
	if env.Alive == nil {
		return PIDAlive(pid)
	}
	return env.Alive(pid)
}

func (env WaitEnv) batches() int {
	if env.Batches == nil {
		return 0
	}
	return env.Batches()
}

// procWaiting reports if the process of a session barrier still runs. A pid
// outside the registry, for example after a restart, uses the alive check.
func (env WaitEnv) procWaiting(id string) bool {
	pid, err := strconv.Atoi(strings.TrimSpace(id))
	if err != nil || pid <= 0 {
		return false
	}
	if env.Proc != nil {
		if p, ok := env.Proc(pid); ok {
			return !p.Exited
		}
	}
	return env.alive(pid)
}

// secsOf returns t as Unix seconds. The state keeps its times in this form,
// like Hermes.
func secsOf(t time.Time) float64 { return float64(t.UnixNano()) / 1e9 }

// park replaces the barrier with a new one. It sets the reason and the start
// time, and the caller sets the barrier field. The new barrier ends a limit wait.
func (st *State) park(reason string, now time.Time) {
	st.ClearWait()
	st.ClearLimit()
	if r := strings.TrimSpace(reason); r != "" {
		st.WaitingReason = &r
	}
	st.WaitingSince = secsOf(now)
}

// WaitOnPID parks the goal until pid exits. The caller checks the pid.
func (st *State) WaitOnPID(pid int, reason string, now time.Time) {
	st.park(reason, now)
	st.WaitingOnPID = &pid
}

// WaitOnSession parks the goal until the background process id exits. The
// caller checks the id.
func (st *State) WaitOnSession(id, reason string, now time.Time) {
	st.park(reason, now)
	st.WaitingOnSession = &id
}

// WaitFor parks the goal for seconds. A delegations count above 0 also lifts
// the barrier when fewer batches than that count run. It stores at most MaxWaitSeconds and
// returns the seconds that it stored.
func (st *State) WaitFor(seconds float64, delegations int, reason string, now time.Time) float64 {
	st.park(reason, now)
	seconds = min(seconds, MaxWaitSeconds)
	st.WaitingUntil = secsOf(now) + seconds
	st.WaitingOnDelegations = max(0, delegations)
	return seconds
}

// WaitForLimit parks the goal until next because of the limit l. It keeps the start of a limit
// wait that exists, and it does not change LimitTries, LimitOutside, or LimitUser.
func (st *State) WaitForLimit(l provider.Limit, next, now time.Time) {
	st.ClearWait()
	reason := limitwait.PauseReason(l.Entry)
	if l.Busy {
		reason = l.Entry + " refuses more calls now"
	}
	st.WaitingReason = &reason
	st.WaitingSince = secsOf(now)
	st.WaitingUntil = secsOf(next)
	st.LimitEntry = l.Entry
	st.LimitBusy = l.Busy
	st.LimitReset = 0
	if !l.ResetAt.IsZero() {
		st.LimitReset = secsOf(l.ResetAt)
	}
	if st.LimitSince == 0 {
		st.LimitSince = secsOf(now)
	}
}

// LimitWaiting reports if the barrier of the goal is a limit wait.
func (st *State) LimitWaiting() bool { return st.LimitEntry != "" && st.WaitingUntil != 0 }

// SecondsDeadline returns the end of a seconds wait in Unix seconds, or 0 with no such wait.
// It is at most MaxWaitSeconds after the start of the wait, so a wait that an older version
// stored with a later end also ends there. A limit wait can last for days, so it has no such
// maximum.
func (st *State) SecondsDeadline() float64 {
	if st.WaitingUntil == 0 || st.LimitEntry != "" {
		return st.WaitingUntil
	}
	return min(st.WaitingUntil, st.WaitingSince+MaxWaitSeconds)
}

// IsWaiting reports if a barrier still holds the goal. It clears a barrier
// that lifted. A pid or a process barrier ends after env.BarrierLimit().
func (st *State) IsWaiting(env WaitEnv) bool {
	now := env.Now
	if now.IsZero() {
		now = time.Now()
	}
	nowS := secsOf(now)
	var still bool
	switch {
	case st.WaitingOnSession != nil:
		still = env.procWaiting(*st.WaitingOnSession)
	case st.WaitingOnPID != nil:
		still = env.alive(*st.WaitingOnPID)
	case st.WaitingUntil != 0:
		still = nowS < st.SecondsDeadline()
		// A wait for running batches lifts when one batch returns.
		if still && st.WaitingOnDelegations > 0 && env.batches() < st.WaitingOnDelegations {
			still = false
		}
	default:
		return false
	}
	// A pid or a process that never exits must not park the goal for ever.
	if still && st.WaitingSince != 0 && st.WaitingUntil == 0 && nowS-st.WaitingSince > env.BarrierLimit().Seconds() {
		still = false
	}
	if !still {
		st.ClearWait()
	}
	return still
}

// WaitTarget returns the barrier in a short form: "session X", "pid N",
// "ENTRY until TIME" for a limit wait, or "Ns remaining". It returns "" when no barrier is set.
func (st *State) WaitTarget(now time.Time) string {
	switch {
	case st.WaitingOnSession != nil:
		return "session " + *st.WaitingOnSession
	case st.WaitingOnPID != nil:
		return fmt.Sprintf("pid %d", *st.WaitingOnPID)
	case st.LimitWaiting():
		until := time.UnixMilli(int64(st.WaitingUntil * 1000))
		return st.LimitEntry + " until " + limitwait.ResetText(until, now)
	case st.WaitingUntil != 0:
		return fmt.Sprintf("%ds remaining", max(0, int(st.SecondsDeadline()-secsOf(now))))
	}
	return ""
}

// PIDAlive reports if pid runs. It refuses a pid of 0 or less, because
// signal 0 to such a pid goes to a process group. EPERM means that the
// process exists, so it counts as alive.
func PIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
