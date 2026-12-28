package goals

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// The kinds of the goal line that a continuation turn shows.
const (
	// LineContinue is a continuation after a judge verdict or a failed gate.
	LineContinue = "continue"
	// LineLifted is a continuation after a barrier lifted.
	LineLifted = "lifted"
	// LineRetry is a continuation after a failed turn.
	LineRetry = "retry"
	// LineLimit is a continuation after a limit wait.
	LineLimit = "limit"
)

// RetryDelay is the wait before the one retry after a failed or empty turn. It is the
// fallback when Deps.RetryDelay is 0. It matches the default skip time of a failed provider
// entry in provider.Health. With the limit wait on, a used-up quota gets no retry turn,
// because the goal waits for the reset.
const RetryDelay = 60 * time.Second

// Continuation is the next turn of a goal. The caller queues Text as a system turn and drops
// it when the goal of SessionID is not active with Epoch.
type Continuation struct {
	SessionID string
	Text      string
	Epoch     int64
	LineKind  string
	Reason    string
	// ShortReason is the text that a group gets in place of Reason, or "".
	ShortReason string
	Used        int
	Max         int
	// Outside holds the outside facts of the goal. The turn starts with them.
	// Limit marks a continuation after a limit wait. User is the owner of the turn that
	// stopped, and it is empty when not known.
	Limit   bool
	Outside tools.OutsideFacts
	User    string
}

// ForGroup returns the continuation for a group. When ShortReason is set, it takes the place
// of Reason.
func (c Continuation) ForGroup() Continuation {
	if c.ShortReason != "" {
		c.Reason = c.ShortReason
	}
	return c
}

// StatusLine returns the plain-text goal line of the continuation turn.
func (c Continuation) StatusLine() string {
	switch c.LineKind {
	case LineLifted:
		return "▶ Goal barrier lifted — resuming."
	case LineLimit:
		return limitwait.LineAvailable
	case LineRetry:
		return fmt.Sprintf("↻ Goal %d/%d: retry after a failed turn.", c.Used, c.Max)
	}
	return fmt.Sprintf("↻ Goal %d/%d: %s", c.Used, c.Max, c.Reason)
}

// The notice kinds of the goal step. NoticeParseFail and NoticeTransportFail are in judge.go.
const (
	// NoticeDone tells that the judge found the goal done.
	NoticeDone = "done"
	// NoticeBlocked tells that the judge found the goal not achievable.
	NoticeBlocked = "blocked"
	// NoticeBudget tells that the goal used all its turns.
	NoticeBudget = "budget"
	// NoticeBudgetGate tells that a gate failed on the last turn of the budget.
	NoticeBudgetGate = "budget_gate"
	// NoticeParkedJudge tells that the judge parked the goal on a barrier.
	NoticeParkedJudge = "parked_judge"
	// NoticeStillParked tells that a barrier still holds the goal after a turn.
	NoticeStillParked = "still_parked"
	// NoticeGateFailed tells that a gate failed and the goal continues.
	NoticeGateFailed = "gate_failed"
	// NoticeGateExhausted tells that a gate failed more times than its retries.
	NoticeGateExhausted = "gate_exhausted"
	// NoticeGateRefused tells that a gate command failed the check before its run.
	NoticeGateRefused = "gate_refused"
	// NoticeTurnFailed tells that a goal turn failed.
	NoticeTurnFailed = "turn_failed"
	// NoticeRestartPause tells that a restart paused the goal.
	NoticeRestartPause = "restart_pause"
	// NoticeLoopPause tells that the turn loop guard paused the goal.
	NoticeLoopPause = "loop_pause"
	// NoticeParkedLimit tells that the goal waits for a provider limit.
	NoticeParkedLimit = "parked_limit"
	// NoticeLimitPause tells that a limit paused the goal, because the goal cannot wait for it.
	NoticeLimitPause = "limit_pause"
	// NoticeNoCredit tells that an account with no credit paused the goal.
	NoticeNoCredit = "no_credit"
)

// Notice is one goal event for the owner. The gateway formats it. Only the fields of its
// Kind are set.
type Notice struct {
	Kind       string
	Reason     string
	Used       int
	Max        int
	Count      int
	Target     string
	Command    string
	Attempt    int
	MaxRetries int
	ExitCode   int
	Err        string
	// ShortErr is the text that a group gets in place of Err, or "".
	ShortErr    string
	Down        time.Duration
	StopButtons bool
	Limit       limitwait.Info
}

// ForGroup returns the notice for a group. When ShortErr is set, it takes the place of Err.
func (n Notice) ForGroup() Notice {
	if n.ShortErr != "" {
		n.Err = n.ShortErr
	}
	return n
}

// TurnOutcome is the end of one turn, the input of the after-turn step.
type TurnOutcome struct {
	Key     string
	Session *sessions.Session
	Final   string
	Err     error
	// Streamed reports that the turn got a good stream event before its end.
	Streamed bool
	// Outside holds the outside facts of the turn.
	Outside tools.OutsideFacts
	// User is the ID of the owner of the turn, or "" when not known.
	User string
}

// StepResult is the output of the after-turn step. Ran is false when the session has no
// active goal.
type StepResult struct {
	Ran          bool
	Continuation *Continuation
	Notices      []Notice
	Parked       bool
	RetryAfter   time.Duration
	// LimitPark reports that the goal waits for a provider limit.
	LimitPark bool
}

// stepRun is the slow part of one step: the gate runs and the judge call. The step computes
// it once, so a write conflict never runs a gate or the judge a second time.
type stepRun struct {
	gates        GateOutcome
	gateRuns     []Gate
	verdict      Verdict
	pidAlive     bool
	batches      int
	judgeSession string
	// outside and user are the outside facts and the owner of the turn.
	outside tools.OutsideFacts
	user    string
}

// AfterTurn runs the goal step after one turn of out.Key: the parked check, the limit
// check, the failure check, the gates, the judge, and the write. The outside facts of the turn
// go into the goal first, so a step that ends early or is cancelled keeps them. A barrier of a
// limit wait does not stop a turn that answered. It returns the continuation and the notices. The
// caller queues the continuation and sends the notices.
func (m *Manager) AfterTurn(ctx context.Context, out TurnOutcome) StepResult {
	if out.Session == nil || (out.Session.Kind != "" && out.Session.Kind != "chat") {
		return StepResult{} // a cron session and a delegate_task child have no goal
	}
	sid := out.Session.ID
	m.KeepOutside(ctx, sid, out.Outside)
	st, rev, err := m.d.Store.Get(ctx, sid)
	if err != nil {
		m.logger().Warn("goals: cannot read the goal for the after-turn step", "session", sid, "err", err.Error())
		return StepResult{}
	}
	m.remember(sid, st, rev)
	if rev == 0 || st.Status != StatusActive {
		return StepResult{}
	}
	now := m.now()
	env := m.WaitEnv(out.Key)
	env.Now = now
	// A barrier that holds uses no turn and no judge call. IsWaiting clears a lifted
	// barrier, and the write below saves the clear.
	held := st.IsWaiting(env)
	limited := st.LimitEntry != ""
	if held && !limited {
		target := st.WaitTarget(now)
		reason := target
		if st.WaitingReason != nil {
			reason = *st.WaitingReason
		}
		return StepResult{Ran: true, Parked: true, Notices: []Notice{{Kind: NoticeStillParked, Target: target, Reason: reason}}}
	}
	wait := m.limitWaitMax() > 0
	if wait {
		if l, ok := provider.LimitOf(out.Err); ok {
			return m.writeLimit(ctx, sid, st, rev, out, l, env, now)
		}
		if entry, ok := provider.NoCreditOf(out.Err); ok {
			return m.writeStep(ctx, sid, st, rev, func(s *State, _ bool) StepResult {
				s.LastOutside = joinOutside(s.LastOutside, out.Outside)
				s.SetStatus(StatusPaused, "the account of "+entry+" has no credit")
				return StepResult{Ran: true, Notices: []Notice{{Kind: NoticeNoCredit,
					Limit: limitwait.Info{Entry: entry, Now: now}, StopButtons: true}}}
			})
		}
	}
	failed := out.Err != nil || strings.TrimSpace(out.Final) == ""
	if held && failed {
		return StepResult{Ran: true, Parked: true} // the limit wait stays
	}
	// A try after a limit wait that did not reach the provider is one more try of that wait.
	if wait && limited && !held && !out.Streamed {
		switch provider.ErrorClass(out.Err) {
		case provider.ClassRetry, provider.ClassBusy, provider.ClassTimeout:
			return m.writeLimit(ctx, sid, st, rev, out, provider.Limit{Entry: st.LimitEntry, Busy: st.LimitBusy}, env, now)
		}
	}
	// A failed or empty turn skips the judge and does not count. The first one asks for
	// one retry. The second one in a row pauses the goal.
	if failed {
		errText, short := "the turn gave no answer", ""
		if out.Err != nil {
			errText, short = m.redact(out.Err.Error()), shortText(out.Err, "", "the turn failed")
		}
		return m.writeStep(ctx, sid, st, rev, func(s *State, _ bool) StepResult {
			s.LastOutside = joinOutside(s.LastOutside, out.Outside)
			return applyFailedTurn(s, errText, short, m.retryDelay())
		})
	}
	run := m.runChecks(ctx, out, cloneState(st), env, now)
	return m.writeStep(ctx, sid, st, rev, func(s *State, again bool) StepResult {
		return m.applyRun(s, sid, run, env, now, again)
	})
}

// writeLimit writes the step of a turn that stopped at the limit l.
func (m *Manager) writeLimit(ctx context.Context, sid string, st State, rev int64, out TurnOutcome,
	l provider.Limit, env WaitEnv, now time.Time) StepResult {
	return m.writeStep(ctx, sid, st, rev, func(s *State, _ bool) StepResult {
		held := s.IsWaiting(env)
		if held && s.LimitEntry == "" {
			return StepResult{Ran: true, Parked: true} // the owner parked the goal during the step
		}
		return m.applyLimit(s, out, l, held, now)
	})
}

// applyLimit records the turn out in s. held reports that the limit wait of s still holds.
// A turn that streamed did some work, so it counts in the budget and starts a new wait.
func (m *Manager) applyLimit(s *State, out TurnOutcome, l provider.Limit, held bool, now time.Time) StepResult {
	s.LimitOutside = joinOutside(s.LimitOutside, out.Outside)
	s.LastOutside = joinOutside(s.LastOutside, out.Outside)
	if out.User != "" {
		s.LimitUser = out.User
	}
	fresh := false
	switch {
	case out.Streamed:
		s.TurnsUsed++
		s.LastTurnAt = secsOf(now)
		s.LimitSince, s.LimitReset, s.LimitTries = secsOf(now), 0, 0
		fresh = true
		if s.TurnsUsed >= s.MaxTurns {
			s.SetStatus(StatusPaused, fmt.Sprintf("turn budget exhausted (%d/%d)", s.TurnsUsed, s.MaxTurns))
			return StepResult{Ran: true, Notices: []Notice{{Kind: NoticeBudget, Used: s.TurnsUsed, Max: s.MaxTurns, StopButtons: true}}}
		}
	case s.LimitSince == 0:
		s.LimitTries = 0
		fresh = true
	case held:
		// A message during the wait is not a try.
		if l.ResetAt.IsZero() {
			return StepResult{Ran: true, Parked: true, LimitPark: true}
		}
	default:
		s.LimitTries++
	}
	return m.parkAtLimit(s, l, fresh, now)
}

// parkAtLimit parks s until the next start that limitwait plans, or pauses the goal when it
// cannot wait. fresh marks a new wait, which the owner must see.
func (m *Manager) parkAtLimit(s *State, l provider.Limit, fresh bool, now time.Time) StepResult {
	if s.LimitSince == 0 {
		s.LimitSince = secsOf(now)
	}
	oldReset := s.LimitReset
	// The time with no known reset starts at a known reset that passed. Else a long wait
	// would end at its first try.
	if !fresh && l.ResetAt.IsZero() && oldReset != 0 && oldReset <= secsOf(now) {
		s.LimitSince = max(s.LimitSince, oldReset)
	}
	since := time.UnixMilli(int64(s.LimitSince * 1000))
	maxWait := m.limitWaitMax()
	next, ok := limitwait.Plan(limitwait.Input{ResetAt: l.ResetAt, Since: since, Now: now, Busy: l.Busy,
		Tries: s.LimitTries, Max: maxWait})
	info := limitwait.Info{Entry: l.Entry, Busy: l.Busy, FreeModel: l.FreeModel, ResetAt: l.ResetAt, Next: next,
		End: limitwait.End(since, maxWait), Now: now}
	if !ok {
		s.SetStatus(StatusPaused, limitwait.PauseReason(l.Entry))
		return StepResult{Ran: true, Notices: []Notice{{Kind: NoticeLimitPause, Limit: info, StopButtons: true}}}
	}
	s.WaitForLimit(l, next, now)
	res := StepResult{Ran: true, Parked: true, LimitPark: true}
	// The owner saw the old reset time, so a later start needs a new notice.
	later := oldReset != 0 && !next.Before(time.UnixMilli(int64(oldReset*1000)).Add(limitwait.Slack+time.Minute))
	if fresh || later {
		res.Notices = []Notice{{Kind: NoticeParkedLimit, Limit: info}}
	}
	return res
}

// maxOutsideHosts is the number of hosts that joinOutside keeps. The set of a turn has the
// same limit.
const maxOutsideHosts = 20

// errKeepsOutside makes Update write nothing, because the goal takes no new outside facts.
var errKeepsOutside = errors.New("goals: the goal takes no new outside facts")

// KeepOutside adds the outside facts f of a turn to the active or paused goal of the session.
// It changes no other field. It writes nothing when the turn read no outside content, or when
// the goal already has the sources and the hosts. A failure is logged. A /stop cancels ctx, so
// the write does not use its cancel.
func (m *Manager) KeepOutside(ctx context.Context, sessionID string, f tools.OutsideFacts) {
	if len(f.Sources) == 0 && len(f.Hosts) == 0 {
		return
	}
	_, err := m.Update(context.WithoutCancel(ctx), sessionID, func(st *State, exists bool) error {
		if !exists || (st.Status != StatusActive && st.Status != StatusPaused) {
			return errKeepsOutside
		}
		old := st.LastOutside
		st.LastOutside = joinOutside(old, f)
		if old != nil && slices.Equal(old.Sources, st.LastOutside.Sources) && slices.Equal(old.Hosts, st.LastOutside.Hosts) {
			return errKeepsOutside
		}
		return nil
	})
	if err != nil && !errors.Is(err, errKeepsOutside) {
		m.logger().Warn("goals: cannot save the outside facts of the turn", "session", sessionID, "err", err.Error())
	}
}

// joinOutside returns the union of old and add with the larger count of each tool. A
// continuation turn already holds the old facts, so a sum would count them two times. The
// hosts of old stay, and new hosts come in up to maxOutsideHosts. Empty facts keep old.
func joinOutside(old *tools.OutsideFacts, add tools.OutsideFacts) *tools.OutsideFacts {
	if len(add.Sources) == 0 && len(add.Hosts) == 0 && len(add.ToolCounts) == 0 {
		return old
	}
	var out tools.OutsideFacts
	if old != nil {
		out = *old
	}
	out.Sources = slices.Concat(out.Sources, add.Sources)
	slices.Sort(out.Sources)
	out.Sources = slices.Compact(out.Sources)
	out.Hosts = slices.Clone(out.Hosts)
	for _, h := range add.Hosts {
		if len(out.Hosts) < maxOutsideHosts && !slices.Contains(out.Hosts, h) {
			out.Hosts = append(out.Hosts, h)
		}
	}
	slices.Sort(out.Hosts)
	if len(out.ToolCounts)+len(add.ToolCounts) > 0 {
		counts := make(map[string]int, len(out.ToolCounts)+len(add.ToolCounts))
		maps.Copy(counts, out.ToolCounts)
		for name, n := range add.ToolCounts {
			counts[name] = max(counts[name], n)
		}
		out.ToolCounts = counts
	}
	return &out
}

// shortText returns a text of err for a group: prefix and the short cause, or fallback when the
// cause is not known. It has no URL and no part of a provider body.
func shortText(err error, prefix, fallback string) string {
	cause := provider.ShortCause(err)
	if cause == "error" {
		return fallback
	}
	return prefix + cause
}

// redact returns s with no secrets. With no redactor, it returns s.
func (m *Manager) redact(s string) string {
	if m.d.Redact == nil {
		return s
	}
	return m.d.Redact(s)
}

// applyFailedTurn counts one failed or empty turn in s. errText is the full text of the failure,
// and short is the text for a group, or "".
func applyFailedTurn(s *State, errText, short string, delay time.Duration) StepResult {
	s.ConsecutiveTurnFailures++
	if s.ConsecutiveTurnFailures >= 2 {
		s.SetStatus(StatusPaused, "the last turn failed: "+errText)
		if short != "" {
			s.ShortReason = "the last turn failed: " + short
		}
		return StepResult{Ran: true, Notices: []Notice{{Kind: NoticeTurnFailed, Err: errText, ShortErr: short, StopButtons: true}}}
	}
	return StepResult{Ran: true, RetryAfter: delay}
}

// limitWaitMax returns the longest limit wait, or 0 when the wait is off.
func (m *Manager) limitWaitMax() time.Duration {
	if m.d.LimitWaitMax == nil {
		return 0
	}
	return m.d.LimitWaitMax()
}

// retryDelay returns the wait before the retry of a failed turn.
func (m *Manager) retryDelay() time.Duration {
	if m.d.RetryDelay <= 0 {
		return RetryDelay
	}
	return m.d.RetryDelay
}

// cloneState copies the lists of st, so that a change to the copy does not change st.
func cloneState(st State) State {
	st.Subgoals = slices.Clone(st.Subgoals)
	st.Gates = slices.Clone(st.Gates)
	return st
}

// execFor binds the gate runner of the deps to sess.
func (m *Manager) execFor(sess *sessions.Session) ExecFunc {
	return func(ctx context.Context, command string, timeout time.Duration) (string, int, error) {
		if m.d.Exec == nil {
			return "", -1, errors.New("goals: no command runner is set for the gates")
		}
		return m.d.Exec(ctx, sess, command, timeout)
	}
}

// runChecks runs the gates and, when they pass, the judge on work, a copy of the goal row.
func (m *Manager) runChecks(ctx context.Context, out TurnOutcome, work State, env WaitEnv, now time.Time) stepRun {
	sid := out.Session.ID
	work.TurnsUsed++
	run := stepRun{outside: out.Outside, user: out.User}
	if len(work.Gates) > 0 {
		run.gates = runGates(ctx, &work, m.execFor(out.Session), func(c string) GateCheck {
			return CheckGateCommand(c, m.d.InGateway, m.d.SudoPasswordSet, m.d.Workdir)
		}, m.gateRunLimits())
		run.gateRuns = work.Gates
		if run.gates.Failed {
			return run // a failed gate skips the judge
		}
	}
	if m.d.RunningBatches != nil {
		run.batches = m.d.RunningBatches(out.Key)
	}
	in := JudgeInput{
		Goal:        work.Goal,
		Contract:    work.Contract,
		Subgoals:    work.Subgoals,
		Response:    out.Final,
		Delegations: run.batches,
		Now:         now,
	}
	if m.d.Procs != nil {
		for _, p := range m.d.Procs.Running(sid) {
			tail := m.redact(m.d.Procs.Tail(p.PID, 480))
			in.Processes = append(in.Processes, ProcLine{
				PID:     p.PID,
				Command: p.Command,
				Running: now.Sub(p.StartedAt),
				Tail:    tail,
			})
		}
	}
	if m.d.TodoOpen != nil {
		in.TodoBlock = m.d.TodoOpen(ctx, sid)
	}
	run.verdict = m.Judge(out.Session, &work).Evaluate(ctx, m.JudgeProvider(out.Session), in)
	run.judgeSession = work.JudgeSessionID
	if v := run.verdict; v.Kind == VerdictWait && v.WaitPID > 0 && v.WaitSession == "" {
		run.pidAlive = env.alive(v.WaitPID)
	}
	return run
}

// writeStep writes the result of apply with a compare-and-set on the revision rev of the
// first read. After a conflict, a row that is still active with the same epoch gets apply
// once more. A row with a new status or a new epoch wins, and the step drops its result.
func (m *Manager) writeStep(ctx context.Context, sid string, st State, rev int64, apply func(st *State, again bool) StepResult) StepResult {
	epoch := st.Epoch
	for attempt := range 2 {
		res := apply(&st, attempt > 0)
		newRev, err := m.d.Store.Put(ctx, sid, st, rev)
		if err == nil {
			m.remember(sid, st, newRev)
			m.changed(sid, st.Status)
			return res
		}
		if !errors.Is(err, ErrConflict) {
			m.logger().Warn("goals: cannot save the after-turn step", "session", sid, "err", err.Error())
			return StepResult{Ran: true}
		}
		// A command changed the goal during the step. A pause, a clear, a resume, and a new
		// goal change the status or the epoch, and they win.
		cur, curRev, err := m.d.Store.Get(ctx, sid)
		if err != nil {
			m.logger().Warn("goals: cannot read the goal after a conflict", "session", sid, "err", err.Error())
			return StepResult{Ran: true}
		}
		m.remember(sid, cur, curRev)
		if curRev == 0 || cur.Status != StatusActive || cur.Epoch != epoch {
			return StepResult{Ran: true}
		}
		st, rev = cur, curRev
	}
	return StepResult{Ran: true}
}

// applyRun applies the gates and the verdict of run to the row s. The verdict order is the
// Hermes order: wait, blocked, done, the failure counters, the budget, and continue. A judge
// call that stopped at a limit gives no verdict, so the goal waits.
func (m *Manager) applyRun(s *State, sid string, run stepRun, env WaitEnv, now time.Time, again bool) StepResult {
	s.TurnsUsed++
	s.LastTurnAt = secsOf(now)
	s.ConsecutiveTurnFailures = 0 // the turn gave an answer
	s.LastOutside = joinOutside(s.LastOutside, run.outside)
	for i := range min(len(s.Gates), len(run.gateRuns)) {
		if s.Gates[i].Command == run.gateRuns[i].Command {
			s.Gates[i].Attempts = run.gateRuns[i].Attempts
			s.Gates[i].LastExitCode = run.gateRuns[i].LastExitCode
			s.Gates[i].LastOutputTail = run.gateRuns[i].LastOutputTail
		}
	}
	// The turn answered, so the barrier of a limit wait ends. The check below must not read
	// it as a park of the owner.
	if s.LimitEntry != "" {
		s.ClearWait()
	}
	if again && s.IsWaiting(env) {
		return StepResult{Ran: true, Parked: true} // the owner parked the goal during the step
	}
	budgetReason := func() string { return fmt.Sprintf("turn budget exhausted (%d/%d)", s.TurnsUsed, s.MaxTurns) }

	if run.gates.Failed {
		s.ClearLimit()
		f := run.gates.Failure
		switch {
		case run.gates.Refused:
			s.SetStatus(StatusPaused, run.gates.Reason)
			return StepResult{Ran: true, Notices: []Notice{{Kind: NoticeGateRefused, Command: f.Command,
				Reason: run.gates.Reason, StopButtons: true}}}
		case run.gates.Exhausted:
			s.SetStatus(StatusPaused, fmt.Sprintf("quality gate exhausted %d retries: $ %s", f.Attempt-1, f.Command))
			return StepResult{Ran: true, Notices: []Notice{{Kind: NoticeGateExhausted, Command: f.Command,
				MaxRetries: f.MaxRetries, ExitCode: f.ExitCode, StopButtons: true}}}
		case s.TurnsUsed >= s.MaxTurns:
			s.SetStatus(StatusPaused, budgetReason())
			return StepResult{Ran: true, Notices: []Notice{{Kind: NoticeBudgetGate, Used: s.TurnsUsed, Max: s.MaxTurns, StopButtons: true}}}
		}
		return StepResult{
			Ran: true,
			Continuation: &Continuation{SessionID: sid, Text: ContinuationPrompt(*s, &f), Epoch: s.Epoch, LineKind: LineContinue,
				Reason: fmt.Sprintf("gate failed (exit %d): $ %s", f.ExitCode, f.Command), Used: s.TurnsUsed, Max: s.MaxTurns,
				Outside: s.TurnOutside()},
			Notices: []Notice{{Kind: NoticeGateFailed, Used: s.TurnsUsed, Max: s.MaxTurns, Command: f.Command,
				Attempt: f.Attempt, MaxRetries: f.MaxRetries, ExitCode: f.ExitCode}},
		}
	}

	v := run.verdict
	// This path keeps LimitSince and LimitTries, so the longest wait counts from the first
	// limit. The failure counters and the last verdict do not change.
	if l, ok := provider.LimitOf(v.LimitErr); ok && m.limitWaitMax() > 0 {
		if s.JudgeSessionID == "" {
			s.JudgeSessionID = run.judgeSession
		}
		if s.TurnsUsed >= s.MaxTurns {
			s.SetStatus(StatusPaused, budgetReason())
			return StepResult{Ran: true, Notices: []Notice{{Kind: NoticeBudget, Used: s.TurnsUsed, Max: s.MaxTurns, StopButtons: true}}}
		}
		s.LimitOutside = joinOutside(s.LimitOutside, run.outside)
		if run.user != "" {
			s.LimitUser = run.user
		}
		return m.parkAtLimit(s, l, s.LimitSince == 0, now)
	}
	s.ClearLimit()
	// The reason of a failed call has the error, so it gets no secrets and a short text.
	short := ""
	if v.Err != nil {
		v.Reason = m.redact(v.Reason)
		short = shortText(v.Err, "judge error: ", "the judge call failed")
	}
	kindCopy, reasonCopy := v.Kind, v.Reason
	s.LastVerdict, s.LastReason, s.ShortReason = &kindCopy, &reasonCopy, short
	if s.JudgeSessionID == "" {
		s.JudgeSessionID = run.judgeSession
	}
	cfg := m.cfg()
	kind := applyCounters(s, v, cfg.JudgeMaxParseFailures, cfg.JudgeMaxTransportFailures)

	if v.Kind == VerdictWait {
		target := ""
		switch {
		case v.WaitSession != "":
			s.WaitOnSession(v.WaitSession, v.Reason, now)
			target = "session " + v.WaitSession
		case v.WaitPID > 0 && run.pidAlive:
			s.WaitOnPID(v.WaitPID, v.Reason, now)
			target = fmt.Sprintf("pid %d", v.WaitPID)
		case v.WaitPID <= 0 && v.WaitSeconds > 0:
			stored := s.WaitFor(v.WaitSeconds, run.batches, v.Reason, now)
			target = fmt.Sprintf("%ds", int(stored))
		}
		if target != "" {
			return StepResult{Ran: true, Parked: true, Notices: []Notice{{Kind: NoticeParkedJudge, Target: target, Reason: v.Reason}}}
		}
		// A wait on a pid that does not run goes on like continue.
	}

	switch {
	case v.Kind == VerdictBlocked:
		s.SetStatus(StatusPaused, "judged unachievable: "+v.Reason)
		return StepResult{Ran: true, Notices: []Notice{{Kind: NoticeBlocked, Reason: v.Reason, StopButtons: true}}}
	case v.Kind == VerdictDone:
		s.SetStatus(StatusDone, "")
		return StepResult{Ran: true, Notices: []Notice{{Kind: NoticeDone, Reason: v.Reason}}}
	case kind == NoticeTransportFail:
		s.SetStatus(StatusPaused, fmt.Sprintf("the judge call failed %d times", s.ConsecutiveTransportFailures))
		return StepResult{Ran: true, Notices: []Notice{{Kind: kind, Count: s.ConsecutiveTransportFailures, StopButtons: true}}}
	case kind == NoticeParseFail:
		s.SetStatus(StatusPaused, fmt.Sprintf("the judge reply could not be parsed %d times", s.ConsecutiveParseFailures))
		return StepResult{Ran: true, Notices: []Notice{{Kind: kind, Count: s.ConsecutiveParseFailures, StopButtons: true}}}
	case s.TurnsUsed >= s.MaxTurns:
		s.SetStatus(StatusPaused, budgetReason())
		return StepResult{Ran: true, Notices: []Notice{{Kind: NoticeBudget, Used: s.TurnsUsed, Max: s.MaxTurns, StopButtons: true}}}
	}
	return StepResult{Ran: true, Continuation: &Continuation{SessionID: sid, Text: ContinuationPrompt(*s, nil), Epoch: s.Epoch,
		LineKind: LineContinue, Reason: v.Reason, ShortReason: short, Used: s.TurnsUsed, Max: s.MaxTurns, Outside: s.TurnOutside()}}
}
