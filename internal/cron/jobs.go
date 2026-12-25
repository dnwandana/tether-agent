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
	PauseScript   = "script"   // the script file changed after the owner approved it
	PauseOwner    = "owner"    // the user who made the job is no longer an owner
)

// PauseText returns the text for a pause reason that needs an owner action. It returns "" for
// each other value, so each reader can show its general text.
func PauseText(reason string) string {
	switch reason {
	case PauseScript:
		return "Paused: its script changed after you approved it."
	case PauseOwner:
		return "Paused: the user who made it is no longer an owner."
	}
	return ""
}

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
	// UserID is the Telegram user who made the job. Kept is true when the owner kept the job of a
	// user who is no longer an owner. Both are columns. The tag json:"-" keeps them out of the
	// JSON, because an older binary writes the JSON again from its own struct and drops a new field.
	UserID string `json:"-"`
	Kept   bool   `json:"-"`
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
	// PauseReason is "", PauseFailures, PauseSchedule, PauseScript, or PauseOwner.
	PauseReason string
	// ScriptSHA256 is the lower-case hex SHA-256 of the script file that the owner approved.
	// "" means no hash.
	ScriptSHA256 string
	// Watch is true for a job that wakes the model only when the script output changes.
	Watch bool
	// WatchHash and WatchOutput are the baseline of a watch job. "" means no baseline (NULL).
	WatchHash, WatchOutput string
	// Continuity is true for a job whose prompt gets the output of its last delivered run.
	Continuity bool
	// Effort is the reasoning effort of the runs. "" uses the config.
	Effort string
	// LimitSince is the start of the wait for a usage limit. The zero time means no wait.
	// LimitTries is the number of tries in a row, and LimitUsedTools is true when a run of the
	// wait used tools.
	LimitSince     time.Time
	LimitTries     int
	LimitUsedTools bool
	// LimitReset is the reset time that the wait knows. The zero time means not known.
	LimitReset time.Time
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
	// ScriptSHA256 replaces the stored script hash. A nil value keeps it.
	ScriptSHA256 *string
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
	// ScriptsDir is the folder of the job scripts. Resume reads it to compute a script hash.
	ScriptsDir string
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
	ScriptsDir      string
}

// NewStore builds a Store from d. It returns ErrIsPrivateRequired when d.IsPrivate is nil.
func NewStore(d StoreDeps) (*Store, error) {
	if d.IsPrivate == nil {
		return nil, ErrIsPrivateRequired
	}
	return &Store{DB: d.DB, Loc: d.Loc, Now: d.Now, ValidToolset: d.ValidToolset, RunHistory: d.RunHistory,
		FailStreakLimit: d.FailStreakLimit, Redact: d.Redact, IsPrivate: d.IsPrivate, ScriptsDir: d.ScriptsDir}, nil
}

// jobColumnList holds the columns of cron_jobs in the order of rowArgs and scan. The SELECT, the
// INSERT, and the UPDATE all come from it.
var jobColumnList = []string{"id", "name", "schedule", "prompt", "script", "no_agent", "deliver", "skills",
	"model", "toolsets", "workdir", "repeat_left", "enabled", "origin", "created_by_session", "last_run",
	"next_run", "last_status", "last_output", "fail_streak", "draft_only", "last_error", "last_error_key",
	"pause_reason", "watch", "watch_hash", "watch_output", "continuity", "effort", "script_sha256", "origin_user_id", "origin_kept",
	"limit_since", "limit_tries", "limit_used_tools", "limit_reset"}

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
	j, sched, err := s.checkCreate(ctx, j, now)
	if err != nil {
		return Job{}, err
	}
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
	clearLimit(&j)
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

// CheckCreate returns the error that Create returns for j, and it writes nothing. A caller
// uses it to refuse a bad job before it asks the owner about the job.
func (s *Store) CheckCreate(ctx context.Context, j Job) error {
	_, _, err := s.checkCreate(ctx, j, s.now())
	return err
}

// checkCreate validates j for Create. It returns the normalized job, with the normalized
// schedule text, and the parsed schedule.
func (s *Store) checkCreate(ctx context.Context, j Job, now time.Time) (Job, Schedule, error) {
	j = normalize(j)
	if err := s.validate(ctx, j); err != nil {
		return Job{}, nil, err
	}
	sched, err := Parse(j.Schedule, now, s.loc())
	if err != nil {
		return Job{}, nil, err
	}
	j.Schedule = sched.String()
	return j, sched, nil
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
// A pause, a resume, a new schedule, and a new model end a limit wait. A new name, a new
// target, and a new NextRun keep it.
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

// CheckUpdate returns the error that Update returns for patch, and it writes nothing. A caller
// uses it to refuse a bad change before it asks the owner about the change.
func (s *Store) CheckUpdate(ctx context.Context, id string, patch JobPatch) error {
	old, err := s.get(ctx, s.DB, id)
	if err != nil {
		return err
	}
	j, err := s.patched(old, patch, s.now())
	if err != nil {
		return err
	}
	return s.validate(ctx, j)
}

// update writes patch to the job id in one transaction. checked is the draft key of the job
// that Update validated before the transaction.
func (s *Store) update(ctx context.Context, id string, patch JobPatch, checked draftKey) error {
	now := s.now()
	return s.inTx(ctx, func(tx *sql.Tx) error {
		old, err := s.get(ctx, tx, id)
		if err != nil {
			return err
		}
		j, err := s.patched(old, patch, now)
		if err != nil {
			return err
		}
		if j.DraftOnly && draftKeyOf(j) != checked {
			return errDraftTargetChanged
		}
		return s.write(ctx, tx, j)
	})
}

// patched returns the job old with patch applied, in the form that update writes. It runs the
// checks of validateFields, but not the draft target check, so it does no database query.
func (s *Store) patched(old Job, patch JobPatch, now time.Time) (Job, error) {
	j := old
	applyPatch(&j, patch)
	j = normalize(j)
	if err := s.validateFields(j); err != nil {
		return Job{}, err
	}
	if j.Schedule != old.Schedule {
		sched, err := Parse(j.Schedule, now, s.loc())
		if err != nil {
			return Job{}, err
		}
		j.Schedule = sched.String()
		j.NextRun = sched.Next(now)
		oldSched, oerr := parse(old.Schedule, s.loc())
		if patch.RepeatLeft == nil && (oerr != nil || oldSched.OneShot() != sched.OneShot()) {
			j.RepeatLeft = defaultRepeat(sched)
		}
		clearLimit(&j)
	}
	// A new model can have no limit, so the job does not wait for the old reset.
	pinOf := func(m *ModelPin) ModelPin {
		if m == nil {
			return ModelPin{}
		}
		return *m
	}
	if !j.LimitSince.IsZero() && pinOf(j.Model) != pinOf(old.Model) {
		if err := s.endWait(&j, now); err != nil {
			return Job{}, err
		}
	}
	if !j.Enabled {
		if err := s.pauseWait(&j, now); err != nil {
			return Job{}, err
		}
	}
	if j.Enabled && !old.Enabled && ownerResumeOnly(old.PauseReason) {
		return Job{}, errResumeOnly(old.ID)
	}
	if taskChanged(old, j) {
		j.FailStreak = 0
		// A task change ends a pause that the scheduler can lift. A pause for the script or
		// for the owner ends only through a resume by the owner, also when the change
		// removes the script.
		if !ownerResumeOnly(old.PauseReason) {
			j.LastError, j.LastErrorKey, j.PauseReason = "", "", ""
		}
	}
	// A new script, workdir, watch flag, or no_agent flag makes the old baseline wrong.
	if j.Script != old.Script || j.Workdir != old.Workdir || j.Watch != old.Watch || j.NoAgent != old.NoAgent {
		j.WatchHash, j.WatchOutput = "", ""
	}
	// An owner pause is not a pause of the scheduler.
	if patch.Enabled != nil && !*patch.Enabled && !ownerResumeOnly(old.PauseReason) {
		j.PauseReason = ""
	}
	if patch.RepeatLeft != nil && j.RepeatLeft <= 0 {
		j.RepeatLeft = -1
	}
	if j.Enabled && !old.Enabled {
		if err := s.prepareResume(&j, now); err != nil {
			return Job{}, err
		}
	}
	if patch.NextRun != nil {
		j.NextRun = *patch.NextRun
	}
	// An owner who edits the job gets the full one rerun after a stop again.
	if j.LastStatus == StatusStopped {
		j.LastStatus = StatusNone
	}
	return j, nil
}

// endWait removes the limit wait of the job j and moves the job to its next slot after now. A
// one-shot job with no slot left becomes due now.
func (s *Store) endWait(j *Job, now time.Time) error {
	sched, err := parse(j.Schedule, s.loc())
	if err != nil {
		return err
	}
	clearLimit(j)
	j.NextRun = sched.Next(now)
	if j.NextRun.IsZero() {
		j.NextRun = now
	}
	return nil
}

// pauseWait removes the limit wait of the job j, which pauses. A recurring job moves to its
// next slot after now, so a resume does not keep the old reset time. A one-shot job keeps its
// next run, because a one-shot job with a past time cannot resume.
func (s *Store) pauseWait(j *Job, now time.Time) error {
	waited := !j.LimitSince.IsZero()
	clearLimit(j)
	if !waited {
		return nil
	}
	sched, err := parse(j.Schedule, s.loc())
	if err != nil {
		return err
	}
	if next := sched.Next(now); !sched.OneShot() && !next.IsZero() {
		j.NextRun = next
	}
	return nil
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
// the first run after now. A one-shot job whose time is in the past cannot resume. A pause and
// a resume end a limit wait.
func (s *Store) SetEnabled(ctx context.Context, id string, on bool) error {
	now := s.now()
	return s.inTx(ctx, func(tx *sql.Tx) error {
		j, err := s.get(ctx, tx, id)
		if err != nil {
			return err
		}
		if on && !j.Enabled {
			if ownerResumeOnly(j.PauseReason) {
				return errResumeOnly(id)
			}
			if err := s.prepareResume(&j, now); err != nil {
				return err
			}
		}
		if !on && !ownerResumeOnly(j.PauseReason) {
			j.PauseReason = ""
		}
		j.Enabled = on
		if !on {
			if err := s.pauseWait(&j, now); err != nil {
				return err
			}
		}
		return s.write(ctx, tx, j)
	})
}

// ownerResumeOnly reports whether reason is a pause that only Resume clears.
func ownerResumeOnly(reason string) bool {
	return reason == PauseScript || reason == PauseOwner
}

// errResumeOnly is the error for an enable of a job that only Resume starts again.
func errResumeOnly(id string) error {
	return fmt.Errorf("cron: job %s is paused for its script or its owner. Only a resume by the owner starts it again", id)
}

// Resume enables the job id after a pause. For the reason script, it stores scriptHash as the
// approved hash. An empty scriptHash makes Resume compute the hash of the present script file
// before the transaction. A job with no script needs no hash. For the reason owner, it sets
// Origin.Kept. For each other reason, it changes no hash and no keep mark. Then it enables the
// job as SetEnabled(true) does. Only an owner path calls Resume.
func (s *Store) Resume(ctx context.Context, id, scriptHash string) (Job, error) {
	j, err := s.get(ctx, s.DB, id)
	if err != nil {
		return Job{}, err
	}
	if j.PauseReason == PauseScript && scriptHash == "" && j.Script != "" {
		path, err := ResolveScript(j.Script, s.ScriptsDir)
		if err != nil {
			return Job{}, err
		}
		if scriptHash, err = HashScript(path); err != nil {
			return Job{}, err
		}
	}
	return s.resume(ctx, id, nil, scriptHash)
}

// ResumeIfReason enables the job id only when its pause reason in the transaction is reason,
// the reason that the caller saw. Else it returns an error and changes nothing. So the reason
// cannot change between the check of the caller and the resume. For the reason script, it
// stores scriptHash, the hash of the file that the owner approved. It never computes a hash, so
// an empty scriptHash with the reason script is an error. The cronjob tool, a model call, uses
// it. It does not pass the reason owner, because only the owner keeps such a job.
func (s *Store) ResumeIfReason(ctx context.Context, id, reason, scriptHash string) (Job, error) {
	if reason == PauseScript && scriptHash == "" {
		return Job{}, fmt.Errorf("cron: job %s is paused for its script, and the resume has no approved script hash. "+
			"Approve the script, then resume the job", id)
	}
	return s.resume(ctx, id, &reason, scriptHash)
}

// errResumeChanged is the error for a job whose pause reason changed while it resumed.
func errResumeChanged(id string) error {
	return fmt.Errorf("cron: job %s changed while it resumed. Try again", id)
}

// resume enables the job id in one transaction. A non-nil want is the pause reason that the
// job must have. scriptHash is the approved hash for the reason script.
func (s *Store) resume(ctx context.Context, id string, want *string, scriptHash string) (Job, error) {
	now := s.now()
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		j, err := s.get(ctx, tx, id)
		if err != nil {
			return err
		}
		if want != nil && j.PauseReason != *want {
			return errResumeChanged(id)
		}
		switch j.PauseReason {
		case PauseScript:
			if j.Script == "" {
				break
			}
			if scriptHash == "" {
				return errResumeChanged(id)
			}
			j.ScriptSHA256 = scriptHash
		case PauseOwner:
			j.Origin.Kept = true
		}
		if !j.Enabled {
			if err := s.prepareResume(&j, now); err != nil {
				return err
			}
		}
		j.Enabled = true
		return s.write(ctx, tx, j)
	})
	if err != nil {
		return Job{}, err
	}
	return s.Get(ctx, id)
}

// CheckResume returns the error that a resume of the job id returns for its schedule, and it
// writes nothing. A caller uses it to refuse a resume before it asks the owner about the script.
func (s *Store) CheckResume(ctx context.Context, id string) error {
	j, err := s.get(ctx, s.DB, id)
	if err != nil {
		return err
	}
	if j.Enabled {
		return nil
	}
	return s.prepareResume(&j, s.now())
}

// prepareResume makes a disabled job ready to run again.
func (s *Store) prepareResume(j *Job, now time.Time) error {
	sched, err := parse(j.Schedule, s.loc())
	if err != nil {
		return err
	}
	clearLimit(j)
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
