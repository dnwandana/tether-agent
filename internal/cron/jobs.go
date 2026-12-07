package cron

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/dnwandana/tether-agent/internal/db"
)

// ErrNotFound is the error for a job id that is not in cron_jobs.
var ErrNotFound = errors.New("cron: job not found. Use list to see the job ids")

// The values of Job.PauseReason. They tell why the scheduler disabled a job. "" is a job
// that the scheduler did not pause.
const (
	PauseFailures = "failures" // the fail streak reached cron.fail_streak_limit
	PauseSchedule = "schedule" // the stored schedule is not valid
)

// ErrDraftDeliver is the error for a draft-only job whose delivery target is not private.
//
//lint:ignore ST1005 the text is a fixed user message with a full sentence.
var ErrDraftDeliver = errors.New("A draft-only job delivers only to a private chat or local.")

// errBadSchedule is the error of MarkRun for a stored schedule that cannot be parsed. MarkRun
// then disables the job.
var errBadSchedule = errors.New("cron: the stored schedule is not valid")

// stoppedTwiceLine is the output line of a job that a second stop in a row used up. The
// gateway is in its shutdown and sends no alert, so the cronjob list shows the line.
const stoppedTwiceLine = "The job does not run again: two shutdowns in a row stopped it."

// RunOutputMaxRunes is the length limit of cron_runs.output, in runes.
const RunOutputMaxRunes = 4000

// ModelPin sets the provider and the model for the runs of one job.
type ModelPin struct {
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
}

// Origin is the chat and topic where a job was created. Delivery "origin" sends to it.
type Origin struct {
	Source     string `json:"source,omitempty"`
	ChatID     string `json:"chat_id,omitempty"`
	ThreadID   string `json:"thread_id,omitempty"`
	SessionKey string `json:"session_key,omitempty"`
}

// Job is one row of cron_jobs.
type Job struct {
	ID, Name, Schedule, Prompt, Script string
	NoAgent                            bool
	// Deliver is "", "origin", "local", or "telegram:<chat>[:<thread>]". "" means "origin".
	Deliver  string
	Skills   []string
	Model    *ModelPin
	Toolsets []string
	Workdir  string
	// RepeatLeft is the number of runs that remain. -1 means forever.
	RepeatLeft       int
	Enabled          bool
	Origin           Origin
	CreatedBySession string
	LastRun, NextRun time.Time
	LastStatus       RunStatus
	LastOutput       string
	// FailStreak is the number of runs in a row with status error.
	FailStreak int
	// DraftOnly is true for a job that can read and write drafts, but cannot send.
	DraftOnly bool
	// LastError is the redacted text of the last failure alert that went out. LastErrorKey is
	// its key. A failure with the same key sends no new alert.
	LastError, LastErrorKey string
	// PauseReason is "", PauseFailures, or PauseSchedule.
	PauseReason string
	// Watch is true for a job that wakes the model only when the script output changes.
	Watch bool
	// WatchHash and WatchOutput are the baseline of a watch job. "" means no baseline (NULL).
	WatchHash, WatchOutput string
	// Continuity is true for a job whose prompt gets the output of its last delivered run.
	Continuity bool
	// Effort is the reasoning effort of the runs. "" uses the config.
	Effort string
}

// JobPatch holds the fields that Update changes. A nil field stays the same.
type JobPatch struct {
	Name, Schedule, Prompt, Script *string
	NoAgent                        *bool
	Deliver                        *string
	// An empty slice clears the field (Hermes).
	Skills   *[]string
	Toolsets *[]string
	// A zero ModelPin clears the field.
	Model      *ModelPin
	Workdir    *string
	RepeatLeft *int
	Enabled    *bool
	// NextRun moves the next run. The cronjob tool uses it to make a job due now.
	NextRun           *time.Time
	DraftOnly         *bool
	Watch, Continuity *bool
	Effort            *string
}

// Store reads and writes cron_jobs. It does no I/O except the database and the workdir
// check, so a job that a chat process creates is visible to the gateway at its next tick.
type Store struct {
	DB *db.DB
	// Loc is the time zone of the schedules. Nil means UTC.
	Loc *time.Location
	// Now returns the current time. Nil means time.Now.
	Now func() time.Time
	// ValidToolset reports whether a toolset name is valid. Nil accepts all names.
	ValidToolset func(string) bool
	// RunHistory is cron.run_history: the runs that cron_runs keeps for each job. 0 keeps none.
	RunHistory int
	// FailStreakLimit is cron.fail_streak_limit: the failures in a row that pause a job. 0 is off.
	FailStreakLimit int
	// Redact removes secrets from the output of a run before cron_runs keeps it. The store
	// masks before it cuts, because a cut can split a secret that the redactor then misses.
	// Nil keeps the text as it is.
	Redact func(string) string
	// IsPrivate reports whether a target stays with the owner. Required. NewStore refuses a
	// nil value.
	IsPrivate func(ctx context.Context, t Target) bool
}

// StoreDeps holds the fields of a Store. The fields have the meaning that they have in Store.
// IsPrivate is required.
type StoreDeps struct {
	DB              *db.DB
	Loc             *time.Location
	Now             func() time.Time
	ValidToolset    func(string) bool
	RunHistory      int
	FailStreakLimit int
	Redact          func(string) string
	IsPrivate       func(ctx context.Context, t Target) bool
}

// NewStore builds a Store from d. It returns ErrIsPrivateRequired when d.IsPrivate is nil.
func NewStore(d StoreDeps) (*Store, error) {
	if d.IsPrivate == nil {
		return nil, ErrIsPrivateRequired
	}
	return &Store{DB: d.DB, Loc: d.Loc, Now: d.Now, ValidToolset: d.ValidToolset, RunHistory: d.RunHistory,
		FailStreakLimit: d.FailStreakLimit, Redact: d.Redact, IsPrivate: d.IsPrivate}, nil
}

// jobColumnList holds the columns of cron_jobs in the order of rowArgs and scan. The SELECT, the
// INSERT, and the UPDATE all come from it.
var jobColumnList = []string{"id", "name", "schedule", "prompt", "script", "no_agent", "deliver", "skills",
	"model", "toolsets", "workdir", "repeat_left", "enabled", "origin", "created_by_session", "last_run",
	"next_run", "last_status", "last_output", "fail_streak", "draft_only", "last_error", "last_error_key",
	"pause_reason", "watch", "watch_hash", "watch_output", "continuity", "effort"}

var (
	jobColumns   = strings.Join(jobColumnList, ", ")
	jobInsertSQL = "INSERT INTO cron_jobs(" + jobColumns + ", created_at) VALUES (" +
		strings.TrimSuffix(strings.Repeat("?, ", len(jobColumnList)+1), ", ") + ")"
)

var (
	telegramChatRE   = regexp.MustCompile(`^(-?\d+|@[A-Za-z0-9_]+)$`)
	telegramThreadRE = regexp.MustCompile(`^\d+$`)
)

func (s *Store) redact(text string) string {
	if s.Redact == nil {
		return text
	}
	return s.Redact(text)
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Store) loc() *time.Location {
	if s.Loc != nil {
		return s.Loc
	}
	return time.UTC
}

// Create validates j and stores it with a new id. It computes NextRun from the schedule.
// A RepeatLeft of 0 or less means the default: 1 for a one-shot job and -1 (forever) for
// other jobs.
func (s *Store) Create(ctx context.Context, j Job) (Job, error) {
	now := s.now()
	j = normalize(j)
	if err := s.validate(ctx, j); err != nil {
		return Job{}, err
	}
	sched, err := Parse(j.Schedule, now, s.loc())
	if err != nil {
		return Job{}, err
	}
	j.Schedule = sched.String()
	if j.RepeatLeft <= 0 {
		j.RepeatLeft = defaultRepeat(sched)
	}
	if j.Name == "" {
		j.Name = defaultName(j)
	}
	j.NextRun = sched.Next(now)
	j.LastRun, j.LastStatus, j.LastOutput = time.Time{}, StatusNone, ""
	j.FailStreak = 0
	j.LastError, j.LastErrorKey, j.PauseReason, j.WatchHash, j.WatchOutput = "", "", "", "", ""
	for range 5 {
		j.ID, err = newID()
		if err != nil {
			return Job{}, err
		}
		err = s.insert(ctx, j, now)
		if err == nil {
			return s.Get(ctx, j.ID)
		}
		if !strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return Job{}, fmt.Errorf("cron: create job: %w", err)
		}
	}
	return Job{}, fmt.Errorf("cron: create job: %w", err)
}

func (s *Store) insert(ctx context.Context, j Job, now time.Time) error {
	args, err := rowArgs(j)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, jobInsertSQL, append(args, now.UnixMilli())...)
	return err
}

// updateTries is the number of times that Update reads the job again when the draft target
// of the job changes between the check and the transaction.
const updateTries = 3

// errDraftTargetChanged tells Update that another writer changed the draft target of the job.
var errDraftTargetChanged = errors.New("cron: the delivery target of the job changed during the update")

// draftKey holds the fields of a job that checkDraftTarget reads.
type draftKey struct {
	draftOnly, noAgent bool
	deliver            string
	origin             Origin
}

func draftKeyOf(j Job) draftKey {
	return draftKey{draftOnly: j.DraftOnly, noAgent: j.NoAgent, deliver: j.Deliver, origin: j.Origin}
}

// Update applies patch to the job id and validates the result. A new schedule gives a new
// NextRun. A one-shot time in the past is refused.
//
// IsPrivate can query state.db, and state.db has one connection. Thus Update validates the
// patched job before the transaction starts. In the transaction, it validates again without
// the draft target check, and it starts again when the draft target changed after the check.
func (s *Store) Update(ctx context.Context, id string, patch JobPatch) (Job, error) {
	for range updateTries {
		checked, err := s.get(ctx, s.DB, id)
		if err != nil {
			return Job{}, err
		}
		applyPatch(&checked, patch)
		checked = normalize(checked)
		if err := s.validate(ctx, checked); err != nil {
			return Job{}, err
		}
		err = s.update(ctx, id, patch, draftKeyOf(checked))
		if errors.Is(err, errDraftTargetChanged) {
			continue
		}
		if err != nil {
			return Job{}, err
		}
		return s.Get(ctx, id)
	}
	return Job{}, fmt.Errorf("%w: job %s, try again", errDraftTargetChanged, id)
}

// update writes patch to the job id in one transaction. checked is the draft key of the job
// that Update validated before the transaction.
func (s *Store) update(ctx context.Context, id string, patch JobPatch, checked draftKey) error {
	now := s.now()
	return s.inTx(ctx, func(tx *sql.Tx) error {
		j, err := s.get(ctx, tx, id)
		if err != nil {
			return err
		}
		old := j
		applyPatch(&j, patch)
		j = normalize(j)
		if err := s.validateFields(j); err != nil {
			return err
		}
		if j.DraftOnly && draftKeyOf(j) != checked {
			return errDraftTargetChanged
		}
		if j.Schedule != old.Schedule {
			sched, err := Parse(j.Schedule, now, s.loc())
			if err != nil {
				return err
			}
			j.Schedule = sched.String()
			j.NextRun = sched.Next(now)
			oldSched, oerr := parse(old.Schedule, s.loc())
			if patch.RepeatLeft == nil && (oerr != nil || oldSched.OneShot() != sched.OneShot()) {
				j.RepeatLeft = defaultRepeat(sched)
			}
		}
		if taskChanged(old, j) {
			j.FailStreak = 0
			j.LastError, j.LastErrorKey, j.PauseReason = "", "", ""
		}
		// A new script, workdir, watch flag, or no_agent flag makes the old baseline wrong.
		if j.Script != old.Script || j.Workdir != old.Workdir || j.Watch != old.Watch || j.NoAgent != old.NoAgent {
			j.WatchHash, j.WatchOutput = "", ""
		}
		// An owner pause is not a pause of the scheduler.
		if patch.Enabled != nil && !*patch.Enabled {
			j.PauseReason = ""
		}
		if patch.RepeatLeft != nil && j.RepeatLeft <= 0 {
			j.RepeatLeft = -1
		}
		if j.Enabled && !old.Enabled {
			if err := s.prepareResume(&j, now); err != nil {
				return err
			}
		}
		if patch.NextRun != nil {
			j.NextRun = *patch.NextRun
		}
		// An owner who edits the job gets the full one rerun after a stop again.
		if j.LastStatus == StatusStopped {
			j.LastStatus = StatusNone
		}
		return s.write(ctx, tx, j)
	})
}

// Get returns the job id, or an error that wraps ErrNotFound.
func (s *Store) Get(ctx context.Context, id string) (Job, error) {
	return s.get(ctx, s.DB, id)
}

// List returns all jobs in the order of creation.
func (s *Store) List(ctx context.Context) ([]Job, error) {
	return s.query(ctx, `SELECT `+jobColumns+` FROM cron_jobs ORDER BY created_at, id`)
}

// SetEnabled pauses or resumes the job id. A resume moves a next run that is in the past to
// the first run after now. A one-shot job whose time is in the past cannot resume.
func (s *Store) SetEnabled(ctx context.Context, id string, on bool) error {
	now := s.now()
	return s.inTx(ctx, func(tx *sql.Tx) error {
		j, err := s.get(ctx, tx, id)
		if err != nil {
			return err
		}
		if on && !j.Enabled {
			if err := s.prepareResume(&j, now); err != nil {
				return err
			}
		}
		if !on {
			j.PauseReason = ""
		}
		j.Enabled = on
		return s.write(ctx, tx, j)
	})
}

// prepareResume makes a disabled job ready to run again.
func (s *Store) prepareResume(j *Job, now time.Time) error {
	sched, err := parse(j.Schedule, s.loc())
	if err != nil {
		return err
	}
	// A resume gives the full one rerun after a stop again.
	if j.LastStatus == StatusStopped {
		j.LastStatus = StatusNone
	}
	j.FailStreak = 0
	j.LastError, j.LastErrorKey, j.PauseReason = "", "", ""
	if j.RepeatLeft == 0 {
		j.RepeatLeft = defaultRepeat(sched)
	}
	if j.NextRun.IsZero() || j.NextRun.Before(now) {
		j.NextRun = sched.Next(now)
	}
	if j.NextRun.IsZero() {
		return fmt.Errorf("cron: job %s cannot resume: its one-shot time %s is in the past. Update the schedule first",
			j.ID, sched.String())
	}
	return nil
}

// Remove deletes the job id and its runs. When the job exists, it also deletes the runs of
// jobs that do not exist.
func (s *Store) Remove(ctx context.Context, id string) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM cron_runs WHERE job_id=?`, id); err != nil {
			return fmt.Errorf("cron: remove job %s: %w", id, err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM held_sends WHERE job_id=?`, id); err != nil {
			return fmt.Errorf("cron: remove job %s: %w", id, err)
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM cron_jobs WHERE id=?`, id)
		if err != nil {
			return fmt.Errorf("cron: remove job %s: %w", id, err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM cron_runs WHERE job_id NOT IN (SELECT id FROM cron_jobs)`); err != nil {
			return fmt.Errorf("cron: remove job %s: %w", id, err)
		}
		return nil
	})
}

// Due returns the enabled jobs with NextRun at or before now, in NextRun order.
func (s *Store) Due(ctx context.Context, now time.Time) ([]Job, error) {
	return s.query(ctx, `SELECT `+jobColumns+` FROM cron_jobs
		WHERE enabled=1 AND next_run IS NOT NULL AND next_run<=? ORDER BY next_run, id`, now.UnixMilli())
}

func newID() (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("cron: make job id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}
