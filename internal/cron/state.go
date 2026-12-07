package cron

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
)

// StateOf returns the state of the job j: done, paused, failing, watch, ok, or
// pending.
func StateOf(j Job) JobState {
	switch {
	case !j.Enabled && j.RepeatLeft == 0:
		return StateDone
	case !j.Enabled:
		return StatePaused
	case j.FailStreak > 0:
		return StateFailing
	case j.Watch:
		return StateWatch
	case j.LastStatus == StatusOK:
		return StateOK
	}
	return StatePending
}
