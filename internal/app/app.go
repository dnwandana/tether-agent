// Package app is the composition root. It loads the config, opens the log and the
// database, builds the providers, registers the tools, and gives the channels their parts.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dnwandana/tether-agent/internal/acp"
	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/brief"
	"github.com/dnwandana/tether-agent/internal/browser"
	"github.com/dnwandana/tether-agent/internal/checkpoint"
	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/cron"
	"github.com/dnwandana/tether-agent/internal/dashboard"
	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/mcp"
	"github.com/dnwandana/tether-agent/internal/memory"
	"github.com/dnwandana/tether-agent/internal/obs"
	"github.com/dnwandana/tether-agent/internal/pricing"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/telegram"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// dataDirs are the folders that New creates in the data dir.
var dataDirs = []string{
	"cache/spill", "cache/media", "cache/screenshots", "logs", "memory", "skills", "scripts", "exports",
}

// CLISink writes the live output of a CLI turn. Tool lines are dim ANSI text.
type CLISink = gateway.CLISink

// Options sets how New starts the app.
type Options struct {
	// DataDir is the data folder. It is required.
	DataDir string
	// ConfigPath is the config file. Empty uses <DataDir>/config.yaml.
	ConfigPath string
	// LogStderr sends the logs to LogWriter instead of <DataDir>/logs/tether.log.
	LogStderr bool
	// LogLevel replaces log.level of the config when it is not empty.
	LogLevel string
	// LogWriter receives the logs with LogStderr. Nil uses os.Stderr.
	LogWriter io.Writer
	// LogRing keeps the last redacted log lines for the log viewer of the dashboard. Nil
	// keeps no lines. Only the gateway role sets it.
	LogRing *obs.Ring
	// Role selects the parts of the process. RoleGateway builds the cron scheduler, the
	// background delegation batches, and /restart.
	Role Role
	// TelegramBaseURL replaces the Bot API root. Empty uses the real Bot API. Tests set it.
	TelegramBaseURL string
	// Version is the version of the binary. The coding agents get it in clientInfo. Empty uses "dev".
	Version string
	// ProviderSleep replaces the wait of the provider chain before a retry. Nil uses the
	// real timer. Tests set it.
	ProviderSleep func(ctx context.Context, d time.Duration) error
}

// Role selects the parts of the process.
type Role int

const (
	// RoleChat is the role of the CLI chat.
	RoleChat Role = iota
	// RoleGateway is the role of the gateway process.
	RoleGateway
)

// App holds the shared parts of one process.
type App struct {
	Cfg     *config.Config
	DataDir string
	// cfgPath is the config file that New loaded. The dashboard shows and backs up this file.
	cfgPath string
	// version is Options.Version. The dashboard shows it.
	version  string
	DB       *db.DB
	Store    *sessions.Store
	Agent    *agent.Agent
	Registry *tools.Registry
	Log      *slog.Logger
	Redactor *security.Redactor
	// DotEnv holds the .env values. It loads the file again when its size or mtime changes.
	DotEnv *security.DotEnvStore
	// Handles holds the handles of the credentials that terminal results printed. The agent and
	// the terminal tool share it.
	Handles *security.Handles
	// HTTP is the shared client of the model cache, the price sources, and the media tools.
	// It has no timeout, because a media endpoint can need more time.
	HTTP *http.Client
	// provHTTP is the client of the provider adapters. Its transport stops a call that gets
	// no response headers in provider.HeaderTimeout.
	provHTTP *http.Client
	// Models keeps the model lists for /model. It makes no call until the first
	// /model <entry>.
	Models *provider.ModelCache
	// WebClient is the guarded client of the web tools.
	WebClient *http.Client
	// Set holds the adapters, the shared Health, and the default chain.
	Set *provider.Set
	// Prov is the default chain. Providers holds every provider entry by name, with
	// "primary" set to the default chain.
	Prov      provider.Provider
	Providers map[string]provider.Provider
	Prices    *pricing.Service
	Memory    *memory.Store
	// Learn holds the memory history, the notices, the held writes, the skill log, and the curator.
	Learn  *LearnParts
	Skills *tools.SkillCatalog
	Cron   *cron.Store
	// Browser is the Chrome manager. It starts Chrome on the first browser call.
	Browser *browser.Manager
	// Media builds the media tools. The speech-to-text of Telegram voice notes uses it too.
	Media *tools.MediaSet
	// WorkDir is the working folder of the tools: the folder where the process started.
	WorkDir string
	// Gate is the approval gate of the terminal tool.
	Gate *security.Gate
	// CLIAsk is the approval prompt and the clarify prompt of the CLI channel.
	CLIAsk *gateway.CLIAsk
	// MCP starts the MCP servers on demand.
	MCP     *mcp.Manager
	mcpStop context.CancelFunc
	// mcpWait blocks until the idle reaper of MCP returns.
	mcpWait func()
	// ACP runs the coding agents of acp_delegate. It is nil when acp.enabled is false or
	// no agent is enabled.
	ACP *acp.Manager
	// closeACP closes the coding agent sessions of a Tether session for good. It is nil
	// with no ACP manager. Tests replace it.
	closeACP func(sessionID string)
	acpStop  context.CancelFunc
	// acpWait blocks until the idle reaper of ACP returns.
	acpWait func()
	// Sched is the cron scheduler. It is nil outside the gateway role.
	Sched *cron.Scheduler
	// titles caches the chat and topic names of Telegram. AddTelegram sets it in the gateway role.
	titles *telegram.ChatTitles
	// heldCards posts the owner cards of held sends. AddTelegram sets it.
	heldCards *telegram.HeldCards
	// Telegram is the Telegram channel. AddTelegram sets it in the gateway role.
	Telegram *telegram.Channel
	// ownerSend replaces the owner send of sendOwnerText in tests. Nil uses a.Telegram.SendOwnerReply.
	ownerSend func(ctx context.Context, text string) error
	// skillScan runs the scans of the local skills. Close stops it before it closes the DB,
	// because a scan writes to the DB.
	skillScan background
	// disk is the state of the low disk notice. Close stops its job before it closes the DB.
	disk diskState
	// Dashboard is the dashboard channel. AddDashboard sets it in the gateway role.
	Dashboard *dashboard.Channel
	// Doctor runs the in-process doctor for /doctor. cmd/tether sets it in the gateway role,
	// before the first call of Gateway, so Deps copies it. Nil turns /doctor off.
	Doctor func(ctx context.Context) ([]gateway.DoctorCheck, time.Time, bool)
	// Delegator runs the children of delegate_task.
	Delegator *agent.Delegator
	// Batches runs the background delegation batches. It is nil outside the gateway role,
	// because only the gateway router can deliver the results as a new turn.
	Batches *agent.Batches
	// Goals keeps the standing goal of each session and runs the step after each turn.
	Goals *goals.Manager
	// Procs records the background processes of the terminal tool. A process exit wakes a
	// goal that waits on it.
	Procs *tools.ProcRegistry
	// Checkpoints is the checkpoint manager of /rollback. It is nil when checkpoints are off.
	Checkpoints *checkpoint.Manager
	// ck holds the prune throttle of the checkpoint store.
	ck checkpointState
	// tickTasks are the named tasks of the scheduler tick. newScheduler fills it when nil.
	tickTasks []tickTask
	// snap is the state of the weekly copy of state.db.
	snap snapshotState

	telegramBaseURL string
	// getMeWait waits between two getMe tries at start. Nil uses a real timer. Tests set it.
	getMeWait func(ctx context.Context, d time.Duration) error
	// terminal is the registered terminal tool. The goal gates run through it.
	terminal *tools.TerminalTool
	// recordUsage records the usage of a model call outside a turn in an aux session. An
	// error logs a warning and never fails the call.
	recordUsage provider.RecordUsage
	// role is Options.Role.
	role Role
	// cliWaker is the goal waker of the CLI that AttachCLI attached. It stays nil in the
	// gateway role.
	cliWaker atomic.Pointer[gateway.GoalWaker]

	logFile io.Closer
	gwOnce  sync.Once
	gw      *gateway.Gateway
	// states holds the tool state of each session, so the state stays the same across turns.
	statesMu sync.Mutex
	states   map[string]*tools.SessionState
	// clock gives the time of the session retention. Nil uses time.Now. Tests set it.
	clock func() time.Time
	// restarts carries the stop request of /restart to the gateway loop.
	restarts chan StopRequest
	// stopping is true after the first stop request.
	stopping atomic.Bool
}

// New builds the app. It loads .env and the config, opens the log and the database,
// builds the providers, registers the tools, and creates the folders of dataDirs. It
// starts no Chrome. It starts an MCP server only in two cases: the server has no tool
// list cache, or its always_on is true. New lists the tools of the first type and then
// stops it. It keeps the second type running.
func New(ctx context.Context, opts Options) (_ *App, err error) {
	if opts.DataDir == "" {
		return nil, errors.New("app: the data folder is not set")
	}
	dir := opts.DataDir
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("app: cannot make the data folder %s: %w", dir, err)
	}
	a := &App{DataDir: dir, states: map[string]*tools.SessionState{}, telegramBaseURL: opts.TelegramBaseURL,
		restarts: make(chan StopRequest, 1), version: opts.Version, role: opts.Role}
	defer func() {
		if err != nil {
			a.Close()
		}
	}()
	b := &builder{a: a, opts: opts}
	for _, step := range []func(context.Context) error{
		b.loadConfig, b.makeDirs, b.logs, b.skillsAndPaths, b.openDB, b.providers, b.gate,
		b.memoryAndSkills, b.checkToolsets, b.cronStore, b.gatewayParts, b.cronCommands, b.tools, b.agent, b.delegation,
		b.goalsAndCheckpoints,
	} {
		if err := step(ctx); err != nil {
			return nil, err
		}
	}
	return a, nil
}

// goalDeps returns the deps of the goal manager. Only the gateway role runs background
// batches, so the chat role counts no batch.
func (a *App) goalDeps() goals.Deps {
	d := goals.Deps{
		Store: &goals.Store{
			DB:             a.DB,
			GateTimeoutS:   a.Cfg.Goals.GateTimeoutS,
			GateMaxRetries: a.Cfg.Goals.GateMaxRetries,
		},
		// A goal retry waits as long as the chain skips an entry after a short failure. A used-up
		// quota gets no retry: the goal waits for the reset.
		RetryDelay: time.Duration(a.Cfg.Provider.FailureSkipS) * time.Second,
		LimitWaitMax: func() time.Duration {
			return time.Duration(a.Cfg.Agent.LimitWaitMaxS) * time.Second
		},
		Sessions:    a.Store,
		Cfg:         func() config.GoalsConfig { return a.Cfg.Goals },
		ProviderFor: a.Agent.ProviderFor,
		ChainFor:    func(entry string) provider.Provider { return a.Set.ChainFor(entry, "") },
		Meta:        a.Agent.Meta,
		Procs:       a.Procs,
		Exec:        a.goalExec,
		TodoOpen:    a.todoOpen,
		Alive:       goals.PIDAlive,
		Now:         time.Now,
		Log:         a.Log,
		Redact:      a.Redactor.Redact,
		Changed: func(sessionID, status string) {
			a.publishDashboard("goal.state", map[string]string{"session_id": sessionID, "status": status})
		},

		InGateway:       a.Gate.InGateway,
		SudoPasswordSet: a.Gate.SudoPasswordSet,
		Workdir:         a.WorkDir,
	}
	if a.role == RoleGateway {
		d.RunningBatches = a.Batches.Running
	}
	return d
}

// goalExec runs a gate command of the goal of sess through the terminal tool. The gate gets
// the folder of the process and the child environment with no .env secrets.
func (a *App) goalExec(ctx context.Context, sess *sessions.Session, command string, timeout time.Duration) (string, int, error) {
	return a.terminal.Exec(ctx, a.NewEnv(sess, sess.Source), command, "", timeout)
}

// wakeGoal checks the barrier of the goal of sessionID after an event, for example a
// process exit or a batch result. The gateway role uses the waker of the gateway. The chat
// role uses the waker of the attached CLI, and does nothing when no CLI is attached.
func (a *App) wakeGoal(ctx context.Context, sessionID string) {
	if a.role == RoleGateway {
		a.Gateway().GoalWaker().Wake(ctx, sessionID)
		return
	}
	if w := a.cliWaker.Load(); w != nil {
		w.Wake(ctx, sessionID)
	}
}

// AttachCLI keeps the goal waker of c, so that an event wakes a goal of the CLI. The app does
// not build the CLI.
func (a *App) AttachCLI(c *gateway.CLI) {
	a.cliWaker.Store(c.GoalWaker())
}

// newScheduler builds the cron scheduler of the gateway role. AddTelegram sets
// the send function and the home channel of its deliverer.
func (a *App) newScheduler() (*cron.Scheduler, error) {
	cfg := a.Cfg
	var guard security.SendGuarder
	if a.Gate != nil {
		guard = a.Gate.Guard
	}
	deliver, err := cron.NewDeliverer(cron.DeliverDeps{Redact: a.Redactor.Redact, Log: a.Log,
		IsPrivate: a.isPrivateTarget, Scan: a.deliveryScan(), Guard: guard,
		Held: &cron.HeldStore{DB: a.DB}, Hold: a.holdDelivery, Note: a.sendCronNote,
		TargetInfo: a.cronTargetInfo, LogDecision: a.logDeliveryDecision})
	if err != nil {
		return nil, err
	}
	if a.tickTasks == nil {
		a.tickTasks = a.newTickTasks()
	}
	s := &cron.Scheduler{
		Sweep: a.tick,
		Store: a.Cron,
		Runner: &cron.Runner{
			Store:      a.Store,
			ScriptsDir: filepath.Join(a.DataDir, "scripts"),
			Turn:       a.cronTurn,
			Skills:     a.Skills.Load,
			SkillRead:  a.skillRead("cron"),
			Env:        security.ChildEnv(os.Environ(), a.DotEnv.Snapshot(), cfg.Terminal.EnvPassthrough),
			SpillDir:   filepath.Join(a.DataDir, "cache", "spill"),
			Log:        a.Log,
			Jobs:       a.Cron,
			Cost:       a.cronCost,
			Script: cron.ScriptLimits{
				Timeout:         time.Duration(cfg.Cron.ScriptTimeoutS) * time.Second,
				OutputMaxChars:  cfg.Cron.ScriptOutputMaxChars,
				StderrTailLines: cfg.Cron.ScriptStderrTailLines,
			},
			AgentTimeout: time.Duration(cfg.Cron.AgentTimeoutS) * time.Second,
			LimitText: func(err error) (string, bool) {
				return agent.LimitReply(err, time.Now(), false)
			},
		},
		LimitWaitMax: time.Duration(cfg.Agent.LimitWaitMaxS) * time.Second,
		EscapeName:   gateway.EscapeMarkdown,
		Tick:         time.Duration(cfg.Cron.TickS) * time.Second,
		GraceMin:     time.Duration(cfg.Cron.GraceMinS) * time.Second,
		GraceMax:     time.Duration(cfg.Cron.GraceMaxS) * time.Second,
		Deliver:      deliver,
		MaxParallel:  cfg.Cron.MaxParallelJobs,
		Missed:       cfg.Cron.MissedRuns,
		Log:          a.Log,
		RunEnd: func(jobID string, status cron.RunStatus) {
			a.publishDashboard("job.run", map[string]string{"job_id": jobID, "status": string(status)})
		},
	}
	if cfg.Cron.QuietHours != "" {
		if w, err := config.ParseWindow(cfg.Cron.QuietHours); err != nil {
			a.Log.Warn("cron: cannot read cron.quiet_hours; cron sends keep the sound", "err", err.Error())
		} else {
			s.Quiet = w.Contains
		}
	}
	if cfg.Cron.BriefAt != "" {
		if m, err := config.ParseClock(cfg.Cron.BriefAt); err != nil {
			a.Log.Warn("cron: cannot read cron.brief_at; no daily status", "err", err.Error())
		} else {
			s.BriefAt = m
			s.Brief = a.briefText
		}
	}
	return s, nil
}

// publishDashboard sends an event to the open dashboard pages. It reads a.Dashboard at call
// time, so it does nothing in the chat role, when the dashboard is off, or before
// AddDashboard. The hub drops an event after it closes.
func (a *App) publishDashboard(name string, data any) {
	if d := a.Dashboard; d != nil {
		d.Hub().Publish(dashboard.Event{Name: name, Data: data})
	}
}

// cronCost returns the cost of a cron run: the sum of the priced calls of each session of the
// run, with its hidden child sessions (obs.UsageReport). It returns nil when no call has a price.
func (a *App) cronCost(ctx context.Context, sessionIDs []string) (*float64, error) {
	var sum float64
	priced := false
	for _, id := range sessionIDs {
		rows, _, err := obs.UsageReport(ctx, a.DB, time.Time{}, id)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if r.CostKnown {
				sum, priced = sum+r.CostUSD, true
			}
		}
	}
	if !priced {
		return nil, nil
	}
	return &sum, nil
}

// briefText returns the status text of /brief and of the daily send, with the secrets masked.
// empty is true when nothing needs the owner.
func (a *App) briefText(ctx context.Context) (text string, empty bool, err error) {
	st, err := brief.Build(ctx, brief.Deps{Jobs: a.Cron, Held: &cron.HeldStore{DB: a.DB},
		Goals: &goals.Store{DB: a.DB}, Sessions: a.Store, DB: a.DB}, a.Cfg.Cron.RunHistory == 0, time.Now())
	if err != nil {
		return "", false, err
	}
	// Redact before the format: the Markdown escape turns "_" into "\_", so a mask can miss.
	for i := range st.Lines {
		st.Lines[i].Name = a.Redactor.Redact(st.Lines[i].Name)
		st.Lines[i].Detail = a.Redactor.Redact(st.Lines[i].Detail)
	}
	text, empty = gateway.FormatBrief(st)
	return text, empty, nil
}

// cronTurn runs the agent turn of a cron job. The kind "cron" makes the gate apply
// approvals.cron_mode. Env.Ask stays nil, so no user gets a question.
func (a *App) cronTurn(ctx context.Context, t cron.CronTurn) (cron.TurnOutput, error) {
	env := a.NewEnv(t.Session, "cron")
	env.Kind = "cron"
	env.JobName, env.JobPurpose, env.DraftOnly = t.JobName, t.JobPurpose, t.DraftOnly
	// Only the log row gets the scope of the origin chat. A cron run follows cron_mode, not the mode of that topic.
	env.LogScope = a.cronLogScope(ctx, t.Session)
	if t.Workdir != "" {
		env.WorkDir = t.Workdir
	}
	// Each run has a new session, so free its per-session state after the turn.
	defer a.ForgetSession(t.Session.ID)
	res, err := a.Agent.RunTurn(ctx, agent.Turn{
		Session:  t.Session,
		UserText: t.Text,
		Toolsets: tools.Resolve(a.Cfg.Toolsets["cron"], t.Toolsets, nil),
		// The default toolsets.cron is [all], so remove acp_delegate. The tool also refuses a cron run.
		RemoveTools: cronRemoved(t),
		Env:         env,
		Outside:     t.Outside,
		Force:       t.Force,
	})
	// RunTurn marks t.Outside at its start, so the facts hold those sources.
	facts := tools.Outside(env)
	sources := slices.Clone(facts.Sources)
	slices.Sort(sources)
	var handles []string
	if a.Agent.Handles != nil {
		// Read the values before the deferred ForgetSession frees them.
		handles = a.Agent.Handles.Values(t.Session.ID)
	}
	return cron.TurnOutput{Final: res.Final, Sources: sources, Hosts: facts.Hosts,
		ToolCounts: facts.ToolCounts, Handles: handles}, err
}

// cronRemoved returns the tools that the turn of a cron run hides: the tools that the run
// removes, acp_delegate, and, for a draft-only run, each built-in tool that the draft-only rule
// does not allow.
func cronRemoved(t cron.CronTurn) []string {
	removed := append(slices.Clone(t.RemoveTools), "acp_delegate")
	if t.DraftOnly {
		removed = append(removed, tools.DraftOnlyHidden()...)
	}
	return removed
}

// openLog opens the rotating log file, or LogWriter with LogStderr.
func (a *App) openLog(opts Options) error {
	var w io.Writer = opts.LogWriter
	if w == nil {
		w = os.Stderr
	}
	if !opts.LogStderr {
		rw, err := obs.NewRotatingWriter(filepath.Join(a.DataDir, "logs", "tether.log"), a.Cfg.Log.MaxSizeMB, a.Cfg.Log.MaxFiles)
		if err != nil {
			return err
		}
		a.logFile = rw
		w = rw
	}
	level := a.Cfg.Log.Level
	if opts.LogLevel != "" {
		level = opts.LogLevel
	}
	if opts.LogRing != nil {
		a.Log = obs.NewLoggerRing(w, level, a.Redactor, opts.LogRing)
	} else {
		a.Log = obs.NewLogger(w, level, a.Redactor)
	}
	return nil
}

// tightenDataModes removes the group and other bits from the data folder and from the
// state.db files. A folder that MkdirAll made before with 0755 keeps its mode, and the
// database holds every message. A chmod error is a warning, because some file systems
// have no Unix modes.
func (a *App) tightenDataModes(dir string) {
	if fi, err := os.Stat(dir); err == nil && fi.Mode().Perm()&0o077 != 0 {
		old := fmt.Sprintf("%04o", fi.Mode().Perm())
		if err := os.Chmod(dir, 0o700); err != nil {
			a.Log.Warn("data folder: cannot change the mode to 0700; run chmod 700 on the folder", "dir", dir, "old_mode", old, "err", err.Error())
		} else {
			a.Log.Warn("data folder: mode changed to 0700", "dir", dir, "old_mode", old)
		}
	}
	a.tightenDBModes(dir, true)
}

// tightenDBModes removes the group and other bits from the state.db files. It runs
// before and after db.Open, because SQLite creates the files with the umask mode at the
// first start. A file that SQLite made in this run is not a user mistake, so the second
// call (report is false) logs no mode change. It checks only the known names and walks no folder.
func (a *App) tightenDBModes(dir string, report bool) {
	for _, name := range []string{"state.db", "state.db-wal", "state.db-shm"} {
		path := filepath.Join(dir, name)
		fi, err := os.Stat(path)
		if err != nil || fi.Mode().Perm()&0o077 == 0 {
			continue
		}
		old := fmt.Sprintf("%04o", fi.Mode().Perm())
		if err := os.Chmod(path, 0o600); err != nil {
			a.Log.Warn("database file: cannot change the mode to 0600; run chmod 600 on the file", "file", path, "old_mode", old, "err", err.Error())
		} else if report {
			a.Log.Warn("database file: mode changed to 0600", "file", path, "old_mode", old)
		}
	}
}

// modesNoticeOnce reports true one time, when one of the keys of the modes notices is not set.
// The CLI then shows its line. When an owner chat exists on Telegram, only the key of the CLI
// line is set, so that the gateway still sends its notice. With no owner chat, the line is the
// only notice, so the two keys of the gateway are set too. A read error counts as a set key, so
// a broken state.db does not print the line at each start.
func (a *App) modesNoticeOnce(ctx context.Context) bool {
	if _, shown, err := a.DB.KVGet(ctx, cliModesKey); err != nil || shown {
		return false
	}
	missing := false
	for _, key := range []string{defaultModesKey, autoModeKey} {
		_, ok, err := a.DB.KVGet(ctx, key)
		if err == nil && !ok {
			missing = true
		}
	}
	if !missing {
		return false
	}
	keys := []string{cliModesKey}
	if !a.hasOwnerChat(ctx) {
		keys = append(keys, defaultModesKey, autoModeKey)
	}
	for _, key := range keys {
		if err := a.DB.KVSet(ctx, key, "1"); err != nil {
			a.Log.Warn("modes notice: cannot set the key", "err", err.Error())
		}
	}
	return true
}

// hasOwnerChat reports whether the gateway can send a notice to the owner on Telegram. It makes
// a channel for the rule only, because the chat role has no Telegram channel.
func (a *App) hasOwnerChat(ctx context.Context) bool {
	if !a.Cfg.Telegram.Enabled {
		return false
	}
	ch := &telegram.Channel{DB: a.DB, Cfg: a.Cfg.Telegram, Pair: &telegram.Pairing{DB: a.DB}, Log: a.Log}
	_, ok := ch.HomeOwnerChat(ctx)
	return ok
}

// Deps returns the parts that the channels and the slash commands use.
func (a *App) Deps() *gateway.Deps {
	d := &gateway.Deps{
		Cfg:        a.Cfg,
		Store:      a.Store,
		Agent:      a.Agent,
		Providers:  a.Providers,
		Models:     a.Models,
		Log:        a.Log,
		NewEnv:     a.NewEnv,
		NewTurnEnv: a.NewTurnEnv,
		CLIAsk:     a.CLIAsk,
		// /new and /reset start a review of the session that they replace, and
		// then free the state of that session.
		BeforeNew: a.beforeNew,
		// /delete frees the state of the session that it removes.
		AfterDelete: a.afterDelete,
		// /stop, /new, and /reset cancel the background delegation children of the key.
		CancelKey: a.cancelKey,
		Goals:     a.Goals,
		// The skill commands read the skill folders at the start of a turn, never in New.
		Skills: a.Skills.Load,
		// The skill commands show the status of each env name of a skill.
		EnvStatus:       func(names []string) []string { return envStatus(a.Cfg, a.DotEnv, names) },
		ModeOf:          a.Gate.ModeOf,
		ModesNoticeOnce: a.modesNoticeOnce,
		SecurityGate:    a.Gate,
		// A raw error in the reply of a failed turn goes through the redactor of the process.
		Redact: a.Redactor.Redact,
	}
	// Only the gateway role has a doctor. In the chat role the hook stays nil, so /doctor
	// replies at once. The hook reads a.Doctor at call time, so the order of the setup calls
	// does not matter.
	if a.role == RoleGateway {
		d.Doctor = func(ctx context.Context) ([]gateway.DoctorCheck, time.Time, bool) {
			if a.Doctor == nil {
				return nil, time.Time{}, false
			}
			return a.Doctor(ctx)
		}
	}
	// The hook reads a.Telegram at call time. A resumed turn with no sender gets the owner
	// flag of its session from the current allowlists. With no channel, the owner holds it.
	d.OwnerOf = func(sess *sessions.Session) (bool, bool) {
		if a.Telegram == nil {
			return true, false
		}
		pair := a.Telegram.Pair
		return telegram.OwnerOf(a.Cfg.Telegram, func(uid string) bool {
			return pair != nil && pair.IsApproved(context.Background(), "telegram", uid)
		})(sess)
	}
	// A notice with no turn goes to the channel of its session, with the buttons when
	// the channel has them. sendNotice reads a.Telegram and a.Dashboard at call time.
	d.SendNotice = a.sendNotice
	d.Learn = a.learnDeps()
	d.SkillRead = a.skillRead("command")
	if a.Checkpoints != nil {
		d.Checkpoints = a.Checkpoints
	}
	d.TasksRunning = a.tasksRunning
	d.BackgroundProcs = func() []tools.ProcInfo { return a.Procs.All() }
	return d
}

// beforeNew starts the review of the session that /new or /reset replaces. The review
// takes the prompt and the tool context of the session before the call returns, so the
// state of the session can go after it.
func (a *App) beforeNew(ctx context.Context, old *sessions.Session) {
	// A read-only topic starts no review, also after a restart.
	if a.Gate.ModeOf(ctx, gateway.ModeScope(old)) == security.ModeReadOnly {
		ctx = agent.WithNoReview(ctx)
	}
	a.Agent.ReviewBeforeNew(ctx, old)
	a.ForgetSession(old.ID)
	// Close returns at once, so the reply to /new does not wait.
	if a.closeACP != nil {
		a.closeACP(old.ID)
	}
}

// afterDelete frees the state of a deleted session and closes its coding agent sessions.
// ForgetSession does not close them, because it also runs after each cron run and for each
// pruned session.
func (a *App) afterDelete(sessionID string) {
	a.ForgetSession(sessionID)
	if a.closeACP != nil {
		a.closeACP(sessionID)
	}
}

// ForgetSession frees the state that the process keeps for a session: the session state of
// its tool context, the owner steers, the "This session" answers of the approval gate, the frozen
// system prompt, and the review data. Call it when a session ends: after /new, /reset, /delete, and a cron run.
func (a *App) ForgetSession(sessionID string) {
	a.statesMu.Lock()
	delete(a.states, sessionID)
	a.statesMu.Unlock()
	if a.Handles != nil {
		a.Handles.Forget(sessionID)
	}
	// The steers go before the gate state. Else a check between the two steps can keep the
	// higher number of a steer in a new gate state.
	a.Gateway().ForgetOwnerSteers(sessionID)
	if a.Gate != nil {
		a.Gate.ResetSession(sessionID)
	}
	if a.Agent != nil && a.Agent.Prompts != nil {
		a.Agent.Prompts.Forget(sessionID)
	}
	if a.Agent != nil {
		// The review data keeps the frozen prompt, the schemas, and the notice function.
		a.Agent.Reviews.Forget(sessionID)
	}
}

// cancelKey cancels the background delegation children of key.
func (a *App) cancelKey(key string) {
	if a.Batches != nil {
		a.Batches.CancelKey(key)
	}
}

// Gateway returns the gateway router of the process. Each call returns the same router.
// The channels are added by the gateway role.
func (a *App) Gateway() *gateway.Gateway {
	a.gwOnce.Do(func() {
		a.gw = &gateway.Gateway{Deps: a.Deps(), Channels: map[string]gateway.Channel{}, Log: a.Log}
	})
	return a.gw
}

// checkpointEndWait is the maximum time that Close waits for the "after" snapshots of the
// last turns. One snapshot has a budget of 30 s.
const checkpointEndWait = 30 * time.Second

// Close stops Chrome, the MCP servers, and the coding agents, and closes the database and the log file.
func (a *App) Close() error {
	var errs []error
	// A turn returns before its "after" snapshot ends, so an exit now can stop the snapshot
	// half done.
	if a.Agent != nil && !a.Agent.WaitCheckpointEnds(checkpointEndWait) && a.Log != nil {
		a.Log.Warn("checkpoints: an after snapshot did not end before the stop")
	}
	if a.mcpStop != nil {
		a.mcpStop()
		a.mcpStop = nil
	}
	// The reaper must return before the servers close.
	if a.mcpWait != nil {
		a.mcpWait()
		a.mcpWait = nil
	}
	// The ACP reaper must return before the adapters stop. StopAll keeps the
	// acp_sessions rows, so the next call resumes the context.
	if a.acpStop != nil {
		a.acpStop()
		a.acpStop = nil
	}
	if a.acpWait != nil {
		a.acpWait()
		a.acpWait = nil
	}
	// a.ACP stays set: the gateway can read it at the same time, through codingTasks. A
	// second StopAll does nothing, and Busy is empty after StopAll.
	if a.ACP != nil {
		a.ACP.StopAll()
	}
	if a.MCP != nil {
		a.MCP.Close()
		a.MCP = nil
	}
	if a.Browser != nil {
		a.Browser.Close()
		a.Browser = nil
	}
	a.skillScan.stop()
	a.disk.job.stop()
	if a.DB != nil {
		errs = append(errs, a.DB.Close())
		a.DB = nil
	}
	if a.logFile != nil {
		errs = append(errs, a.logFile.Close())
		a.logFile = nil
	}
	return errors.Join(errs...)
}

// approvalWait returns the time that the approval gate waits for an answer. It uses the
// same default as security.Gate when timeoutS is zero or less.
func approvalWait(timeoutS int) time.Duration {
	if timeoutS <= 0 {
		return security.DefaultApprovalTimeout
	}
	return time.Duration(timeoutS) * time.Second
}

// NewRedactor returns a redactor that masks the .env values and the values of the secret
// variables in the process environment with the Mask form. The setup wizard uses it,
// because its names are not .env names.
func NewRedactor(dotenv map[string]string) *security.Redactor {
	return security.NewRedactor(security.KnownSecretValues(dotenv, os.Environ()))
}

// NewNamedRedactor returns a redactor that replaces each .env value, and the value of each
// secret variable in the process environment, with the label «NAME».
func NewNamedRedactor(dotenv map[string]string) *security.Redactor {
	environ := os.Environ()
	pairs := security.KnownSecretPairs(dotenv, environ)
	r := security.NewNamedRedactor(pairs)
	// A process value that differs from the .env value of the same name is not in pairs.
	for v, name := range security.KnownSecretNames(dotenv, environ) {
		if pairs[name] != v {
			r.Add(name, v)
		}
	}
	return r
}

// newProviderClient returns the client of the provider adapters. Its transport is a clone of
// http.DefaultTransport with the header timeout, so a server that never sends headers does
// not block a turn. The clone makes no network call. It refuses a redirect to another host or
// from https to http, so the API key stays on the host of the entry.
func newProviderClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = provider.HeaderTimeout
	return &http.Client{Transport: tr, CheckRedirect: provider.CheckRedirect}
}

// newKeyClient returns the client of the model list calls and the media endpoints. These calls
// send the API key of an entry, so the client refuses a redirect to another host or from https
// to http. It has no header timeout, because each caller sets its own time limit.
func newKeyClient() *http.Client {
	return &http.Client{CheckRedirect: provider.CheckRedirect}
}
