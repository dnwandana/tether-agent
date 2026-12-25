package cron

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/dnwandana/tether-agent/internal/textutil"
)

// RunRecord is the result of one run that the store writes.
type RunRecord struct {
	Status      RunStatus // the run status: ok | error | stopped
	LastStatus  RunStatus // the cron_jobs.last_status value: Status, or delivery_failed
	Delivery    string    // sent | silent | none | local | failed
	DeliveryErr string
	Output      string // the run text (o.Text), before redaction
	SessionID   string
	RanAt       time.Time
	FinishedAt  time.Time
	Pause       bool // the scheduler decided to pause the job
	Streak      int  // with Pause: the N of the pause line, written as fail_streak
	// Skipped is true for a run that did not wake the model. MarkRun then moves only last_run
	// and next_run, and writes no cron_runs row.
	Skipped bool
	// Manual is true for a run that the owner started with Run now.
	Manual bool
	// ErrKey is the key of the error of a failed run. Two failures with the same key are a repeat.
	ErrKey string
	// AlertSent is true when the failure alert of the run went out (delivery sent or local).
	// Only then does MarkRun write last_error and last_error_key.
	AlertSent bool
	// WatchHash and WatchOutput are the script output of a watch run: the SHA-256 of the raw
	// stdout, and the stdout cut at WatchOutputMaxRunes. MarkRun can save them as the baseline.
	WatchHash, WatchOutput string
	// RunScript and RunWorkdir are the script and the workdir that the run used. MarkRun saves
	// the baseline only when the job row still has the same values.
	RunScript, RunWorkdir string
	// CostUSD is the cost of the run. Nil means no priced call. CostMedian is the median of the
	// job when CostFlag is true.
	CostUSD, CostMedian *float64
	// CostFlag is true when the run cost more than 3 times the median of the job.
	CostFlag bool
	// PauseReason, when set (PauseScript or PauseOwner), makes MarkRun disable the job with this
	// reason and write PauseText(PauseReason) into last_error. FailStreak and RepeatLeft stay.
	PauseReason string
	// ScriptHash is the hash of the script that the run used. MarkRun stores it only when the
	// row has no hash and the job script is still RunScript.
	ScriptHash string
}

// ErrRunNotFound is the error for a run id that is not in cron_runs for the job.
var ErrRunNotFound = errors.New("cron: run not found. Use action='runs' with the job_id to see the run ids")

// ErrNoWait is the error of MarkWaiting for a job that is disabled or has a new schedule.
var ErrNoWait = errors.New("cron: the job cannot wait")

// WaitMark is the plan of a wait for a usage limit.
type WaitMark struct {
	// Next is the time of the next try. Since is the start of the wait, or the later reset where
	// the time with no known reset starts. Reset is the known reset time, or the zero time.
	Next, Since, Reset time.Time
	// Tries is the number of tries in a row.
	Tries int
	// UsedTools is true when the run used tools.
	UsedTools bool
	// Schedule is the schedule that the run had.
	Schedule string
}

// Run is one row of cron_runs.
type Run struct {
	ID                             int64
	JobID                          string
	StartedAt, FinishedAt          time.Time
	Status, Delivery               string
	Output, DeliveryErr, SessionID string
	// CostUSD and CostMedian are nil when the column is NULL.
	CostUSD, CostMedian *float64
	CostFlag            bool
}

const runColumns = "id, job_id, started_at, finished_at, status, delivery, output, delivery_error, session_id, cost_usd, cost_median, cost_flag"

func (s *Store) scanRun(r scanner) (Run, error) {
	var run Run
	var started, finished int64
	var cost, median sql.NullFloat64
	var flag int
	if err := r.Scan(&run.ID, &run.JobID, &started, &finished, &run.Status, &run.Delivery,
		&run.Output, &run.DeliveryErr, &run.SessionID, &cost, &median, &flag); err != nil {
		return Run{}, err
	}
	if cost.Valid {
		run.CostUSD = &cost.Float64
	}
	if median.Valid {
		run.CostMedian = &median.Float64
	}
	run.CostFlag = flag != 0
	run.StartedAt = time.UnixMilli(started).In(s.loc())
	run.FinishedAt = time.UnixMilli(finished).In(s.loc())
	return run, nil
}

// Runs returns limit runs of the job id after the newest offset runs, newest first.
func (s *Store) Runs(ctx context.Context, jobID string, limit, offset int) ([]Run, error) {
	return s.queryRuns(ctx, jobID, `SELECT `+runColumns+` FROM cron_runs WHERE job_id=?
		ORDER BY id DESC LIMIT ? OFFSET ?`, jobID, limit, offset)
}

// CountedRuns returns the n newest runs of the job that are not a wait for a usage limit, newest
// first. The "k/7 ok" counters use it.
func (s *Store) CountedRuns(ctx context.Context, jobID string, n int) ([]Run, error) {
	return s.queryRuns(ctx, jobID, `SELECT `+runColumns+` FROM cron_runs WHERE job_id=? AND status<>?
		ORDER BY id DESC LIMIT ?`, jobID, StatusWaiting, n)
}

// queryRuns reads the runs that query selects. jobID names the job in the errors.
func (s *Store) queryRuns(ctx context.Context, jobID, query string, args ...any) ([]Run, error) {
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("cron: read runs of job %s: %w", jobID, err)
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		run, err := s.scanRun(rows)
		if err != nil {
			return nil, fmt.Errorf("cron: read runs of job %s: %w", jobID, err)
		}
		out = append(out, run)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("cron: read runs of job %s: %w", jobID, err)
	}
	return out, nil
}

// Run returns the run id of the job jobID, or an error that wraps ErrRunNotFound.
func (s *Store) Run(ctx context.Context, jobID string, id int64) (Run, error) {
	run, err := s.scanRun(s.DB.QueryRowContext(ctx, `SELECT `+runColumns+` FROM cron_runs
		WHERE job_id=? AND id=?`, jobID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Run{}, fmt.Errorf("%w: job %s, run %d", ErrRunNotFound, jobID, id)
	}
	if err != nil {
		return Run{}, fmt.Errorf("cron: read runs of job %s: %w", jobID, err)
	}
	return run, nil
}

// MarkRun records the run rec. It computes NextRun from the schedule, but never earlier
// than now. It decrements RepeatLeft, and it disables the job when RepeatLeft reaches 0 or
// when the schedule has no further run. It updates FailStreak from rec.Status: an error adds
// 1, and ok sets 0. With rec.Pause, it disables the job after the repeat step and writes
// rec.Streak as the count. In the same transaction, it adds a cron_runs row and deletes the
// rows of the job above RunHistory. When the stored schedule cannot be parsed, MarkRun
// disables the job, writes the cause as the last output, and returns an error that wraps
// errBadSchedule and sets PauseReason to PauseSchedule.
//
// A rec with Skipped changes only last_run, next_run, and enabled (when the schedule ends). It
// writes no cron_runs row. An error with AlertSent writes last_error and last_error_key. An error
// with no alert keeps them, and an ok run that is not skipped clears them. With rec.Pause, MarkRun
// sets PauseReason to PauseFailures.
//
// With rec.PauseReason, MarkRun disables the job with that reason and changes no FailStreak and
// no RepeatLeft. With rec.ScriptHash, it stores the hash when the row has none and the job
// script is rec.RunScript.
//
// MarkRun ends a limit wait of the job, for each rec.
func (s *Store) MarkRun(ctx context.Context, id string, rec RunRecord) error {
	return s.markRun(ctx, id, rec, false)
}

// MarkStopped records a run that a shutdown stopped before it ended. It always writes
// StatusStopped as the status and DeliveryNone as the delivery, and it never pauses the job.
// A recurring job with more repeats left moves to its next run, and RepeatLeft stays the
// same. A one-shot job, or a job on its last repeat, stays due now, so it runs again after
// the restart. A stopped run that follows a stopped run counts as a run: the job is used up,
// and the output gets a line that tells why. The fail streak does not change.
//
// MarkStopped ends a limit wait only when the job moves to its next run or is used up. A job
// that stays due keeps the wait.
func (s *Store) MarkStopped(ctx context.Context, id string, rec RunRecord) error {
	rec.Status, rec.LastStatus, rec.Delivery, rec.Pause = StatusStopped, StatusStopped, DeliveryNone, false
	return s.markRun(ctx, id, rec, true)
}

// MarkWaiting records a run that stopped at a usage limit. In one transaction, it reads the
// job again and writes these fields:
//
//   - next_run: w.Next
//   - last_run: rec.RanAt
//   - last_status: waiting
//   - limit_since: w.Since
//   - limit_reset: w.Reset
//   - limit_tries: w.Tries
//   - limit_used_tools: true when it was true before or w.UsedTools is true
//   - script_sha256: rec.ScriptHash, by the rule of MarkRun
//
// It changes no fail streak, repeat count, last error, or watch baseline. first is true for
// the stop that starts the wait. Only then does MarkWaiting save rec.Output and add a
// cron_runs row. It writes nothing and returns ErrNoWait when the job is disabled or its
// schedule is not w.Schedule. For a deleted job, the error wraps ErrNotFound.
func (s *Store) MarkWaiting(ctx context.Context, id string, rec RunRecord, w WaitMark) (first bool, err error) {
	rec.Status, rec.LastStatus = StatusWaiting, StatusWaiting
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		j, err := s.get(ctx, tx, id)
		if err != nil {
			return err
		}
		if !j.Enabled || j.Schedule != w.Schedule {
			return ErrNoWait
		}
		if rec.ScriptHash != "" && j.ScriptSHA256 == "" && j.Script == rec.RunScript {
			j.ScriptSHA256 = rec.ScriptHash
		}
		first = j.LimitSince.IsZero()
		j.NextRun, j.LastRun, j.LastStatus = w.Next, rec.RanAt, StatusWaiting
		j.LimitSince, j.LimitReset, j.LimitTries = w.Since, w.Reset, w.Tries
		j.LimitUsedTools = j.LimitUsedTools || w.UsedTools
		if !first {
			return s.write(ctx, tx, j)
		}
		j.LastOutput = rec.Output
		return s.record(ctx, tx, j, rec)
	})
	if err != nil {
		return false, err
	}
	return first, nil
}

func (s *Store) markRun(ctx context.Context, id string, rec RunRecord, stopped bool) error {
	now := s.now()
	var bad error
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		j, err := s.get(ctx, tx, id)
		if err != nil {
			return err
		}
		prev := j.LastStatus
		if !stopped {
			clearLimit(&j)
		}
		if newBaseline(j, rec) {
			j.WatchHash, j.WatchOutput = rec.WatchHash, rec.WatchOutput
		}
		if rec.ScriptHash != "" && j.ScriptSHA256 == "" && j.Script == rec.RunScript {
			j.ScriptSHA256 = rec.ScriptHash
		}
		j.LastRun = rec.RanAt
		if rec.PauseReason != "" {
			// A pause for the script or the owner changes no fail streak and no repeat count.
			if !rec.Skipped {
				j.LastStatus, j.LastOutput = rec.LastStatus, rec.Output
			}
			j.Enabled, j.NextRun = false, time.Time{}
			j.PauseReason, j.LastError = rec.PauseReason, PauseText(rec.PauseReason)
			return s.record(ctx, tx, j, rec)
		}
		if !rec.Skipped { // a skipped run keeps the output, the failure state, and (after a run) the status
			j.LastStatus, j.LastOutput = rec.LastStatus, rec.Output
			switch rec.Status { // the count uses only the run status
			case StatusError:
				j.FailStreak++
				if rec.AlertSent {
					j.LastError = textutil.TruncateMark(s.redact(rec.Output), RunOutputMaxRunes)
					j.LastErrorKey = rec.ErrKey
				}
			case StatusOK:
				j.FailStreak = 0
				j.LastError, j.LastErrorKey = "", ""
			}
		}
		sched, err := parse(j.Schedule, s.loc())
		if err != nil {
			// The job has no next run. Disable it, so it does not run on each tick.
			bad = fmt.Errorf("%w: job %s, schedule %q: %v", errBadSchedule, id, j.Schedule, err)
			j.Enabled, j.NextRun, j.LastStatus = false, time.Time{}, StatusError
			j.PauseReason = PauseSchedule
			j.LastOutput = fmt.Sprintf("⚠ Cron job %s is paused: its stored schedule %q is not valid. "+
				"Update the schedule, then resume the job.", j.Name, j.Schedule)
			return s.record(ctx, tx, j, rec)
		}
		next := sched.Next(rec.RanAt)
		if !next.IsZero() && !next.After(now) {
			next = sched.Next(now)
		}
		j.NextRun = next
		if rec.Skipped {
			if prev == StatusStopped {
				// The script ran to its end, so the skip ends the chain of stops in a row.
				j.LastStatus = rec.LastStatus
			}
			if next.IsZero() { // the schedule has no further run
				j.Enabled, j.NextRun = false, time.Time{}
			}
			return s.record(ctx, tx, j, rec)
		}
		if stopped {
			if !next.IsZero() && j.RepeatLeft != 1 {
				// A recurring job with repeats left moves to its next run. The stop does not count.
				clearLimit(&j)
				return s.record(ctx, tx, j, rec)
			}
			if prev != StatusStopped {
				// The first stop keeps the job due now, so it runs again after the restart.
				j.NextRun = now
				return s.record(ctx, tx, j, rec)
			}
			// A second stop in a row counts as the run, so a job that restarts the gateway
			// cannot run with no end.
			clearLimit(&j)
		}
		// A watch job counts only the delivered model runs (a one-time watch is a wait). A stopped
		// run here is the second stop in a row, which counts for each job.
		counts := !j.Watch || stopped || (deliveredModelRun(rec) && !rec.Manual)
		if counts && j.RepeatLeft > 0 {
			j.RepeatLeft--
		}
		if j.RepeatLeft == 0 || next.IsZero() {
			j.Enabled = false
			j.NextRun = time.Time{}
			if stopped {
				j.LastOutput = rec.Output + "\n" + stoppedTwiceLine
			}
		}
		if rec.Pause {
			j.Enabled, j.NextRun, j.FailStreak = false, time.Time{}, rec.Streak
			j.PauseReason = PauseFailures
		}
		return s.record(ctx, tx, j, rec)
	})
	if err != nil {
		return err
	}
	return bad
}

// deliveredModelRun reports whether rec woke the model, ended ok, and was delivered. Only
// such a run moves the baseline of a watch job and counts toward its repeat.
func deliveredModelRun(rec RunRecord) bool {
	if rec.Skipped || rec.Status != StatusOK {
		return false
	}
	switch rec.Delivery {
	case DeliverySent, DeliveryLocal, DeliverySilent:
		return true
	}
	return false
}

// newBaseline reports whether rec gives the watch job j a new baseline. A failed, held,
// or manual run keeps the old baseline, so the next run sees the change again. An edit of
// the script or the workdir during the run also keeps it.
func newBaseline(j Job, rec RunRecord) bool {
	if !j.Watch || rec.Manual || rec.WatchHash == "" || j.Script != rec.RunScript || j.Workdir != rec.RunWorkdir {
		return false
	}
	if rec.Skipped {
		return j.WatchHash == "" // the baseline run
	}
	return deliveredModelRun(rec)
}

// record writes the job row, adds the cron_runs row of the run, and deletes the rows of the
// job above RunHistory. With RunHistory 0, it deletes all rows of the job.
func (s *Store) record(ctx context.Context, tx *sql.Tx, j Job, rec RunRecord) error {
	if rec.Skipped { // a skipped run is not part of the run history
		return s.write(ctx, tx, j)
	}
	if err := s.write(ctx, tx, j); err != nil {
		return err
	}
	keep := max(s.RunHistory, 0) // SQLite reads a negative LIMIT as no limit
	if keep > 0 {
		res, err := tx.ExecContext(ctx, `INSERT INTO cron_runs(job_id, started_at, finished_at, status,
			delivery, output, delivery_error, session_id, cost_usd, cost_median, cost_flag)
			VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			j.ID, rec.RanAt.UnixMilli(), rec.FinishedAt.UnixMilli(), rec.Status, rec.Delivery,
			textutil.TruncateMark(s.redact(j.LastOutput), RunOutputMaxRunes), rec.DeliveryErr, rec.SessionID,
			floatOrNil(rec.CostUSD), floatOrNil(rec.CostMedian), boolInt(rec.CostFlag))
		if err != nil {
			return fmt.Errorf("cron: record run of job %s: %w", j.ID, err)
		}
		if rec.Delivery == DeliveryHeld {
			if err := s.linkHeld(ctx, tx, j.ID, res); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM cron_runs WHERE job_id=? AND id NOT IN
		(SELECT id FROM cron_runs WHERE job_id=? ORDER BY id DESC LIMIT ?)`, j.ID, j.ID, keep); err != nil {
		return fmt.Errorf("cron: record run of job %s: %w", j.ID, err)
	}
	return nil
}

// linkHeld writes the id of the new run row res into the hold rows of the job. A job never
// runs two times at once, so each hold row without a run id is of this run.
//
// The hold row and its card exist before the run row. A fast tap can claim the row first, and
// then no row gets the run id, and no tap or sweep can change the run row later. The store
// cannot know if the tap sent or dropped the text, so the run row gets DeliveryNone, not
// DeliveryHeld.
func (s *Store) linkHeld(ctx context.Context, tx *sql.Tx, jobID string, res sql.Result) error {
	runID, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("cron: record run of job %s: %w", jobID, err)
	}
	link, err := tx.ExecContext(ctx, `UPDATE held_sends SET run_id = ? WHERE job_id = ? AND kind = 'hold' AND run_id IS NULL`,
		runID, jobID)
	if err != nil {
		return fmt.Errorf("cron: link held send of job %s: %w", jobID, err)
	}
	n, err := link.RowsAffected()
	if err != nil {
		return fmt.Errorf("cron: link held send of job %s: %w", jobID, err)
	}
	if n > 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE cron_runs SET delivery = ? WHERE id = ?`, DeliveryNone, runID); err != nil {
		return fmt.Errorf("cron: record run of job %s: %w", jobID, err)
	}
	return nil
}

// UpdateRunDelivery sets the delivery of the cron_runs row runID. A tap and the sweep of a
// held send call it. A row that the history limit deleted is no error.
func (s *Store) UpdateRunDelivery(ctx context.Context, runID int64, delivery string) error {
	if runID == 0 {
		return nil
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE cron_runs SET delivery=? WHERE id=?`, delivery, runID); err != nil {
		return fmt.Errorf("cron: update delivery of run %d: %w", runID, err)
	}
	return nil
}

// FlaggedRun is a run that cost more than 3 times the median of its job.
type FlaggedRun struct {
	JobID, JobName      string
	At                  time.Time
	CostUSD, CostMedian float64
}

// RunsOK counts the runs that started at or after since. The ok value counts only the runs
// with status ok. An empty jobID counts the runs of all jobs. A run with the status waiting
// does not count.
func (s *Store) RunsOK(ctx context.Context, jobID string, since time.Time) (ok, total int, err error) {
	q := `SELECT COUNT(*), COALESCE(SUM(status='ok'),0) FROM cron_runs WHERE started_at>=? AND status!='waiting'`
	args := []any{since.UnixMilli()}
	if jobID != "" {
		q += ` AND job_id=?`
		args = append(args, jobID)
	}
	if err := s.DB.QueryRowContext(ctx, q, args...).Scan(&total, &ok); err != nil {
		return 0, 0, fmt.Errorf("cron: count runs of job %q: %w", jobID, err)
	}
	return ok, total, nil
}

// LastDelivered returns the newest run that is ok and was sent or kept local.
func (s *Store) LastDelivered(ctx context.Context, jobID string) (Run, bool, error) {
	r, err := s.scanRun(s.DB.QueryRowContext(ctx, `SELECT `+runColumns+` FROM cron_runs
		WHERE job_id=? AND status='ok' AND delivery IN ('sent','local') ORDER BY id DESC LIMIT 1`, jobID))
	if errors.Is(err, sql.ErrNoRows) {
		return Run{}, false, nil
	}
	if err != nil {
		return Run{}, false, fmt.Errorf("cron: read last delivered run of job %s: %w", jobID, err)
	}
	return r, true, nil
}

// PricedCosts returns the costs of the n newest runs that have a price, newest first. A run
// with the status waiting does not count, because a stopped run makes the median too low.
func (s *Store) PricedCosts(ctx context.Context, jobID string, n int) ([]float64, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT cost_usd FROM cron_runs
		WHERE job_id=? AND cost_usd IS NOT NULL AND status!='waiting' ORDER BY id DESC LIMIT ?`, jobID, n)
	if err != nil {
		return nil, fmt.Errorf("cron: read priced costs of job %s: %w", jobID, err)
	}
	defer rows.Close()
	var out []float64
	for rows.Next() {
		var v float64
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("cron: read priced costs of job %s: %w", jobID, err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("cron: read priced costs of job %s: %w", jobID, err)
	}
	return out, nil
}

// FlaggedRuns returns the costly runs that started at or after since, newest first.
func (s *Store) FlaggedRuns(ctx context.Context, since time.Time) ([]FlaggedRun, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT r.job_id, j.name, r.started_at,
		COALESCE(r.cost_usd,0), COALESCE(r.cost_median,0)
		FROM cron_runs r JOIN cron_jobs j ON j.id=r.job_id
		WHERE r.cost_flag=1 AND r.started_at>=? ORDER BY r.started_at DESC, r.id DESC`, since.UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("cron: read flagged runs: %w", err)
	}
	defer rows.Close()
	var out []FlaggedRun
	for rows.Next() {
		var f FlaggedRun
		var ms int64
		if err := rows.Scan(&f.JobID, &f.JobName, &ms, &f.CostUSD, &f.CostMedian); err != nil {
			return nil, fmt.Errorf("cron: read flagged runs: %w", err)
		}
		f.At = time.UnixMilli(ms).In(s.loc())
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("cron: read flagged runs: %w", err)
	}
	return out, nil
}

// RunsTotal counts the kept cron_runs rows of the job jobID. The Jobs page pages Runs with it.
func (s *Store) RunsTotal(ctx context.Context, jobID string) (int, error) {
	var n int
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM cron_runs WHERE job_id=?`, jobID).Scan(&n); err != nil {
		return 0, fmt.Errorf("cron: count runs of job %s: %w", jobID, err)
	}
	return n, nil
}
