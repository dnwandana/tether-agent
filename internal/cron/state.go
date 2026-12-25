package cron

import "time"

// RunStatus is the status of one run, and the last status of a job. The values go to the
// database and to the dashboard as they are.
type RunStatus string

// The values of RunStatus.
const (
	StatusNone           RunStatus = ""
	StatusOK             RunStatus = "ok"
	StatusError          RunStatus = "error"
	StatusDeliveryFailed RunStatus = "delivery_failed"
	// StatusStopped is the LastStatus of a run that a shutdown stopped before the run ended.
	StatusStopped RunStatus = "stopped"
	// StatusWaiting is the LastStatus of a job that waits for the reset of a usage limit.
	StatusWaiting RunStatus = "waiting"
)

// JobState is the state of a job. Telegram /jobs and the dashboard show a glyph for each state.
type JobState string

// The values of JobState.
const (
	StateDone    JobState = "done"
	StatePaused  JobState = "paused"
	StateFailing JobState = "failing"
	StateWatch   JobState = "watch"
	StateOK      JobState = "ok"
	StatePending JobState = "pending"
	// StateWaiting is an enabled job that waits for the reset of a usage limit.
	StateWaiting JobState = "waiting"
)

// StateOf returns the state of the job j: done, paused, waiting, failing, watch, ok, or
// pending.
func StateOf(j Job) JobState {
	switch {
	case !j.Enabled && j.RepeatLeft == 0:
		return StateDone
	case !j.Enabled:
		return StatePaused
	case j.LastStatus == StatusWaiting:
		return StateWaiting
	case j.FailStreak > 0:
		return StateFailing
	case j.Watch:
		return StateWatch
	case j.LastStatus == StatusOK:
		return StateOK
	}
	return StatePending
}

// clearLimit removes the limit wait of the job j. The status waiting becomes no status.
func clearLimit(j *Job) {
	j.LimitSince, j.LimitTries, j.LimitUsedTools, j.LimitReset = time.Time{}, 0, false, time.Time{}
	if j.LastStatus == StatusWaiting {
		j.LastStatus = StatusNone
	}
}
