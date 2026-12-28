// Package goals holds the /goal loop of Tether Agent: the goal state, its store, the
// parsers, the prompts, the judge, the wait barriers, the gates, and the after-turn step.
// It is a port of hermes_cli/goals.py and hermes_cli/goal_command.py. It does not import
// gateway, agent, or app. app gives it the provider, cost, batch, exec, and todo functions.
package goals

import (
	"strings"
	"time"

	"github.com/dnwandana/tether-agent/internal/tools"
)

// nowFunc gives the time of a pause. Tests replace it.
var nowFunc = time.Now

// The values of State.Status, as in Hermes.
const (
	StatusActive  = "active"
	StatusPaused  = "paused"
	StatusDone    = "done"
	StatusCleared = "cleared"
)

// The paused reasons that the gateway sets when the session of a goal changes or the chat
// ends. The status text leaves out these pauses.
const (
	ReasonSessionChanged = "the session changed"
	ReasonChatEnded      = "the chat ended"
)

// Contract is the completion contract of a goal, the Hermes GoalContract. Each field is
// free text, and a blank field is not set.
type Contract struct {
	Outcome      string `json:"outcome"`
	Verification string `json:"verification"`
	Constraints  string `json:"constraints"`
	Boundaries   string `json:"boundaries"`
	StopWhen     string `json:"stop_when"`
}

// Empty reports whether each field is blank, like Hermes GoalContract.is_empty.
func (c Contract) Empty() bool {
	for _, f := range []string{c.Outcome, c.Verification, c.Constraints, c.Boundaries, c.StopWhen} {
		if strings.TrimSpace(f) != "" {
			return false
		}
	}
	return true
}

// Gate is a shell command that must exit 0 before the judge runs, the Hermes GoalGate.
type Gate struct {
	// Command is the shell command of the gate.
	Command string `json:"command"`
	// TimeoutSeconds is the time limit of one run.
	TimeoutSeconds int `json:"timeout_seconds"`
	// MaxRetries is the number of failed runs before the goal pauses.
	MaxRetries int `json:"max_retries"`
	// Attempts counts the failed runs.
	Attempts int `json:"attempts"`
	// LastExitCode is the exit code of the last run, or nil before the first run.
	LastExitCode *int `json:"last_exit_code"`
	// LastOutputTail is the end of the output of the last run.
	LastOutputTail string `json:"last_output_tail"`
}

// State is the goal of one session, the Hermes GoalState. Its JSON keeps the Hermes shape,
// so the times are Unix seconds as float64.
type State struct {
	// Goal is the goal text.
	Goal string `json:"goal"`
	// Status is StatusActive, StatusPaused, StatusDone, or StatusCleared.
	Status string `json:"status"`
	// TurnsUsed counts the continuation turns since the start or the last resume.
	TurnsUsed int `json:"turns_used"`
	// MaxTurns is the turn budget.
	MaxTurns int `json:"max_turns"`
	// CreatedAt is the time when the goal was set.
	CreatedAt float64 `json:"created_at"`
	// LastTurnAt is the time of the last judged turn.
	LastTurnAt float64 `json:"last_turn_at"`
	// LastVerdict is the last verdict of the judge, or nil.
	LastVerdict *string `json:"last_verdict"`
	// LastReason is the reason of the last verdict, or nil.
	LastReason *string `json:"last_reason"`
	// PausedReason is the reason of a pause, or nil.
	PausedReason *string `json:"paused_reason"`
	// ShortReason is the text that a group gets in place of a reason with a raw error, or "".
	// Hermes does not have this field.
	ShortReason string `json:"short_reason,omitempty"`
	// PausedAt is the time of the pause, or 0. Hermes does not have this field.
	PausedAt float64 `json:"paused_at,omitempty"`
	// ConsecutiveParseFailures counts the judge replies in a row that did not parse.
	ConsecutiveParseFailures int `json:"consecutive_parse_failures"`
	// ConsecutiveTransportFailures counts the judge API errors in a row.
	ConsecutiveTransportFailures int `json:"consecutive_transport_failures"`
	// Subgoals are the extra criteria that the user added.
	Subgoals []string `json:"subgoals"`
	// WaitingOnPID is the process of a pid barrier, or nil.
	WaitingOnPID *int `json:"waiting_on_pid"`
	// WaitingOnSession is the process session of a process barrier, or nil.
	WaitingOnSession *string `json:"waiting_on_session"`
	// WaitingUntil is the end time of a time barrier, or 0.
	WaitingUntil float64 `json:"waiting_until"`
	// WaitingOnDelegations is the number of delegation batches to wait for, or 0.
	WaitingOnDelegations int `json:"waiting_on_delegations"`
	// WaitingReason is the reason of the barrier, or nil.
	WaitingReason *string `json:"waiting_reason"`
	// WaitingSince is the start time of the barrier, or 0.
	WaitingSince float64 `json:"waiting_since"`
	// Contract is the completion contract.
	Contract Contract `json:"contract"`
	// Gates are the commands that must pass before the judge runs.
	Gates []Gate `json:"gates"`
	// Epoch counts the status changes, so a stale timer or a stale turn can see that the goal
	// changed. Hermes does not have this field.
	Epoch int64 `json:"epoch"`
	// JudgeSessionID is the hidden goal_judge session that logs the judge calls. Hermes does
	// not have this field.
	JudgeSessionID string `json:"judge_session_id"`
	// ConsecutiveTurnFailures counts the failed or empty turns in a row. Hermes does not have
	// this field.
	ConsecutiveTurnFailures int `json:"consecutive_turn_failures"`
	// LimitEntry is the provider entry whose limit the goal waits for, or "". Hermes does not
	// have this field.
	LimitEntry string `json:"limit_entry,omitempty"`
	// LimitBusy reports that the entry is busy and its quota is not used up. Hermes does not
	// have this field.
	LimitBusy bool `json:"limit_busy,omitempty"`
	// LimitReset is the time when the limit resets, or 0 when it is not known. Hermes does not
	// have this field.
	LimitReset float64 `json:"limit_reset,omitempty"`
	// LimitSince is the start time of the limit wait, or 0. Hermes does not have this field.
	LimitSince float64 `json:"limit_since,omitempty"`
	// LimitTries counts the tries after the limit. Hermes does not have this field.
	LimitTries int `json:"limit_tries,omitempty"`
	// LimitOutside holds the outside facts of the turn that stopped, or nil. Hermes does not
	// have this field.
	LimitOutside *tools.OutsideFacts `json:"limit_outside,omitempty"`
	// LimitUser is the ID of the owner whose turn stopped, or "" when not known. A shared topic
	// stores no user in its session, so the owner check at the wake reads it here. Hermes does
	// not have this field.
	LimitUser string `json:"limit_user,omitempty"`
	// LastOutside holds the outside facts of all turns of the session since the goal was set,
	// or nil when no turn read outside content. The session history still has the content of
	// an earlier turn, so a turn adds its facts and never removes one. A continuation turn
	// starts with them. Hermes does not have this field.
	LastOutside *tools.OutsideFacts `json:"last_outside,omitempty"`
}

// TurnOutside returns the outside facts that the next continuation turn starts with. A row of
// an older version can have the facts of a limit wait only in LimitOutside. A goal with no
// stored facts gives the zero value.
func (st State) TurnOutside() tools.OutsideFacts {
	all := st.LastOutside
	if st.LimitOutside != nil {
		all = joinOutside(all, *st.LimitOutside)
	}
	if all == nil {
		return tools.OutsideFacts{}
	}
	return *all
}

// SetStatus sets the status and adds 1 to Epoch. A pause keeps reason as PausedReason, and an
// empty reason gives nil. Each other status clears PausedReason. A pause also sets PausedAt, and each other status
// clears it. Each status also clears the limit fields and ShortReason.
func (st *State) SetStatus(status, reason string) {
	st.ClearLimit()
	st.Status = status
	st.PausedReason = nil
	st.ShortReason = ""
	st.PausedAt = 0
	if status == StatusPaused {
		st.PausedAt = float64(nowFunc().UnixMilli()) / 1000
		if reason != "" {
			st.PausedReason = &reason
		}
	}
	st.Epoch++
}

// ForGroup returns the state for a reply in a group. When ShortReason is set, it takes the
// place of LastReason, and of PausedReason when the goal has one. st does not change.
func (st State) ForGroup() State {
	if st.ShortReason == "" {
		return st
	}
	short := st.ShortReason
	st.LastReason = &short
	if st.PausedReason != nil {
		st.PausedReason = &short
	}
	return st
}

// Resume makes the goal active again with a new turn budget and no barrier. The judge
// counters stay, like Hermes.
func (st *State) Resume() {
	st.SetStatus(StatusActive, "")
	st.TurnsUsed = 0
	st.ClearWait()
	st.ConsecutiveTurnFailures = 0
}

// ClearWait removes the barrier: it sets the six wait fields to their zero values. It keeps
// the limit fields, because it also runs at a wake, and the goal turn after the wake must know
// that it follows a limit wait.
func (st *State) ClearWait() {
	st.WaitingOnPID = nil
	st.WaitingOnSession = nil
	st.WaitingUntil = 0
	st.WaitingOnDelegations = 0
	st.WaitingReason = nil
	st.WaitingSince = 0
}

// ClearLimit sets the seven limit fields to their zero values. The outside facts of the wait
// go to LastOutside.
func (st *State) ClearLimit() {
	if st.LimitOutside != nil {
		st.LastOutside = joinOutside(st.LastOutside, *st.LimitOutside)
	}
	st.LimitEntry = ""
	st.LimitBusy = false
	st.LimitReset = 0
	st.LimitSince = 0
	st.LimitTries = 0
	st.LimitOutside = nil
	st.LimitUser = ""
}
