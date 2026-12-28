package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/cron"
	"github.com/dnwandana/tether-agent/internal/ctxmgr"
	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/memory"
	"github.com/dnwandana/tether-agent/internal/pricing"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/skills"
	"github.com/dnwandana/tether-agent/internal/telegram"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// builder holds the locals that two or more build steps of New share.
type builder struct {
	a    *App
	opts Options
	// dotenv holds the values of <data dir>/.env.
	dotenv map[string]string
	// skillsDir is <data dir>/skills.
	skillsDir string
	// home is the home folder of the user. It can be empty.
	home string
	// mcpServers holds the names of the MCP servers of the config.
	mcpServers []string
}

// loadConfig needs a.DataDir and opts.ConfigPath. It sets b.dotenv, a.cfgPath, and a.Cfg.
func (b *builder) loadConfig(_ context.Context) (err error) {
	a := b.a
	if b.dotenv, err = security.LoadDotEnv(filepath.Join(a.DataDir, ".env")); err != nil {
		return err
	}
	cfgPath := b.opts.ConfigPath
	if cfgPath == "" {
		cfgPath = filepath.Join(a.DataDir, "config.yaml")
	}
	a.cfgPath = cfgPath
	if a.Cfg, err = config.Load(cfgPath, security.EnvLookup(b.dotenv)); err != nil {
		return err
	}
	if err := CheckConfig(a.Cfg); err != nil {
		return err
	}
	return nil
}

// makeDirs needs a.DataDir. It makes the folders of dataDirs.
func (b *builder) makeDirs(_ context.Context) error {
	for _, d := range dataDirs {
		if err := os.MkdirAll(filepath.Join(b.a.DataDir, d), 0o700); err != nil {
			return fmt.Errorf("app: cannot make the folder %s: %w", d, err)
		}
	}
	return nil
}

// logs needs b.dotenv, a.Cfg, and opts. It sets b.home, the security policy, a.Redactor,
// a.DotEnv, a.Log (through a.openLog), the data modes, and a.WorkDir.
func (b *builder) logs(_ context.Context) (err error) {
	a, dir := b.a, b.a.DataDir
	b.home, _ = os.UserHomeDir()
	// Set the policy before the redactor. KnownSecretPairs reads the bound names, so a bound
	// name that only the process env holds is masked. Use one call with all 3 fields, because
	// SetPolicy replaces the whole policy.
	security.SetPolicy(security.Policy{
		HumanOnly:      a.Cfg.Approvals.HumanOnly,
		ProtectedPaths: security.ProtectedPaths(dir, b.home),
		BoundSecrets:   boundNames(a.Cfg),
	})
	a.Redactor = NewNamedRedactor(b.dotenv)
	a.DotEnv = security.NewDotEnvStore(filepath.Join(dir, ".env"), b.dotenv, a.Redactor.Add)
	if err := a.openLog(b.opts); err != nil {
		return err
	}
	a.tightenDataModes(dir)
	if a.WorkDir, err = os.Getwd(); err != nil {
		a.WorkDir = dir
	}
	return nil
}

// skillsAndPaths needs a.Log. It sets b.skillsDir and the bootstrap skills.
func (b *builder) skillsAndPaths(_ context.Context) error {
	a, dir := b.a, b.a.DataDir
	b.skillsDir = filepath.Join(dir, "skills")
	if copied, err := skills.CopyMissing(b.skillsDir); err != nil {
		a.Log.Warn("bootstrap skills not copied", "dir", b.skillsDir, "err", err.Error())
	} else if len(copied) > 0 {
		a.Log.Info("bootstrap skills copied", "names", copied)
	}
	return nil
}

// openDB needs a.Log and a.Redactor. It sets a.DB, the DB modes, and a.Store.
func (b *builder) openDB(_ context.Context) (err error) {
	a, dir := b.a, b.a.DataDir
	if a.DB, err = db.Open(filepath.Join(dir, "state.db")); err != nil {
		return err
	}
	if w := a.DB.SnapshotWarning; w != "" {
		a.Log.Warn("db: the state.db snapshot before the migration failed", "warning", w)
	}
	a.tightenDBModes(dir, false)
	a.Store = sessions.New(a.DB)
	a.Store.Redactor = a.Redactor
	return nil
}

// providers needs a.Cfg, a.Log, a.Store, and opts.ProviderSleep. It sets a.HTTP, a.Models,
// a.provHTTP, a.Set, a.Prov, a.Providers, and a.recordUsage.
func (b *builder) providers(_ context.Context) (err error) {
	a := b.a
	a.HTTP = &http.Client{}
	a.Models = provider.NewModelCache(newKeyClient())
	a.Models.TTL = time.Duration(a.Cfg.Provider.ModelCacheTTLS) * time.Second
	a.Models.ListTimeout = time.Duration(a.Cfg.Provider.ModelListTimeoutS) * time.Second
	a.provHTTP = newProviderClient()
	if a.Set, err = provider.FromConfig(a.Cfg, a.provHTTP, a.Log); err != nil {
		return err
	}
	if b.opts.ProviderSleep != nil {
		a.Set.Health.Sleep = b.opts.ProviderSleep
	}
	a.Prov, a.Providers = a.Set.Default, a.Set.All
	for _, name := range slices.Sorted(maps.Keys(a.Cfg.Providers)) {
		if reason := a.Cfg.Providers[name].Unusable; reason != "" {
			a.Log.Warn("provider entry is not usable", "name", name, "reason", reason)
		}
	}
	aux := &sessions.AuxLog{
		Store: a.Store,
		// a.Agent is nil here, so the closure reads it at call time.
		Meta: func(p provider.Provider, o provider.Result) sessions.MessageMeta { return a.Agent.Meta(p, o) },
	}
	a.recordUsage = func(ctx context.Context, sessionID, task string, p provider.Provider, o provider.Result) {
		if err := aux.Record(ctx, sessionID, task, p, o); err != nil {
			a.Log.Warn("usage: cannot record the usage of the side call", "task", task, "session", sessionID, "err", err.Error())
		}
	}
	return nil
}

// gate needs a.Prov (Judge.Prov copies it), a.recordUsage, b.dotenv, and a.DB. It sets a.Gate,
// a.CLIAsk, and the commands /approvals, /mode, and /secrets. AutoCheck uses a.Prov and
// a.recordUsage. OwnerWords reads a.Learn and a.Gateway() at call time.
func (b *builder) gate(ctx context.Context) error {
	a := b.a
	a.Gate = security.NewGate(a.Cfg.Approvals, a.DB)
	a.Gate.SudoPasswordSet = b.dotenv["SUDO_PASSWORD"] != "" || os.Getenv("SUDO_PASSWORD") != ""
	// The judge runs only in smart mode.
	a.Gate.Judge = security.ProviderJudge{
		Prov:    a.Prov,
		Record:  a.recordUsage,
		Timeout: time.Duration(a.Cfg.Approvals.SmartTimeoutS) * time.Second,
	}
	// The check of an auto chat uses the default provider chain and the time limit of the
	// judge. It makes no call at start.
	a.Gate.AutoCheck = security.ProviderAutoChecker{
		Prov:    a.Prov,
		Record:  a.recordUsage,
		Timeout: time.Duration(a.Cfg.Approvals.SmartTimeoutS) * time.Second,
	}
	// The function reads a.Learn and the gateway at call time, because the gate is built
	// before them.
	a.Gate.OwnerWords = joinOwnerWords(
		func(ctx context.Context, root string) ([]string, int64, error) {
			return a.Learn.Owners.Words(ctx, root)
		},
		func(sessionID string) ([]string, int64) { return a.Gateway().OwnerSteers(sessionID) },
	)
	// model_guard runs only for an unattended send after outside content.
	a.Gate.Guard = a.sendGuard()
	a.Gate.SmartScriptMaxChars = a.Cfg.Approvals.SmartScriptMaxChars
	a.Gate.Log = a.Log
	// The hook reads a.Telegram at call time, because the gate is built before the channel.
	// With no channel, the hook gives false, so the scope of a private chat starts guarded.
	a.Gate.OwnerPrivateChat = func(ctx context.Context, chatID int64) bool {
		return a.Telegram != nil && a.Telegram.IsOwnerPrivateChat(ctx, chatID)
	}
	a.Gate.Redactor = a.Redactor
	if n, err := a.Gate.RemovedAlwaysCount(ctx); err != nil {
		a.Log.Warn("approvals: cannot read the count of the removed Always answers", "err", err.Error())
	} else if n > 0 {
		a.Log.Info("approvals: the update removed the old Always answers; the gate asks again once for each command", "count", n)
	}
	a.Gate.ScriptsDir = filepath.Join(a.DataDir, "scripts")
	// The command reads and removes the Always answers of the gate of this process.
	gateway.Register(gateway.ApprovalsCommand(a.Gate))
	gateway.Register(gateway.ModeCommand(a.Gate))
	gateway.Register(gateway.SecretsCommand(a.secretsDeps()))
	// CLI.Run attaches the prompt to the REPL input. With no CLI, a question gets no answer.
	a.CLIAsk = &gateway.CLIAsk{Save: a.SaveSecret}
	return nil
}

// memoryAndSkills needs a.HTTP, a.DB, and b.skillsDir. It sets a.Prices, a.Memory, a.Learn,
// and a.Skills.
func (b *builder) memoryAndSkills(_ context.Context) (err error) {
	a, dir := b.a, b.a.DataDir
	a.Prices = pricing.NewService(a.Cfg, filepath.Join(dir, "cache"), a.HTTP, a.DB, a.Log)
	if a.Memory, err = memory.Open(filepath.Join(dir, "memory"), a.Cfg.Memory.MemoryCharLimit, a.Cfg.Memory.UserCharLimit, a.Cfg.Memory.RulesCharLimit); err != nil {
		return err
	}
	a.Learn = a.newLearn(b.skillsDir)
	a.Memory.History = a.Learn.History
	a.Memory.Threat = memoryThreatText
	a.Memory.EntryMaxChars = a.Cfg.Memory.EntryMaxChars
	a.Memory.LockWait = time.Duration(a.Cfg.Memory.LockWaitS) * time.Second
	a.Memory.ReadMaxChars = a.Cfg.Memory.ReadMaxChars
	a.Memory.SearchMaxHits = a.Cfg.Memory.SearchMaxHits
	a.Skills = &tools.SkillCatalog{Dir: b.skillsDir, External: a.Cfg.Skills.ExternalDirs, Guard: a.Cfg.Skills.Guard}
	return nil
}

// checkToolsets needs a.Cfg. It sets b.mcpServers. The config step checked the names.
func (b *builder) checkToolsets(_ context.Context) error {
	cfg := b.a.Cfg
	b.mcpServers = make([]string, 0, len(cfg.MCP.Servers))
	for name := range cfg.MCP.Servers {
		b.mcpServers = append(b.mcpServers, name)
	}
	return nil
}

// cronStore needs b.mcpServers. It sets a.Cron.
func (b *builder) cronStore(_ context.Context) error {
	a := b.a
	mcpServers := b.mcpServers
	var err error
	a.Cron, err = cron.NewStore(cron.StoreDeps{DB: a.DB, Loc: time.Local,
		RunHistory: a.Cfg.Cron.RunHistory, FailStreakLimit: a.Cfg.Cron.FailStreakLimit, Redact: a.Redactor.Redact,
		IsPrivate:    a.isPrivateTarget,
		ScriptsDir:   filepath.Join(a.DataDir, "scripts"),
		ValidToolset: func(s string) bool { return tools.ValidToolset(s, mcpServers) }})
	return err
}

// gatewayParts needs a.Gate, a.Skills (newScheduler copies Skills.Load), a.Cron, and a.role.
// It runs only for RoleGateway. It sets a.Sched, a.Gate.InGateway, a.Batches (with its ShowStatus),
// and the command /restart.
func (b *builder) gatewayParts(_ context.Context) error {
	a := b.a
	if a.role != RoleGateway {
		return nil
	}
	var err error
	if a.Sched, err = a.newScheduler(); err != nil {
		return err
	}
	// Only the gateway can restart itself. The chat role has no /restart.
	drain := time.Duration(a.Cfg.Agent.RestartDrainTimeoutS) * time.Second
	gateway.Register(gateway.RestartCommand(a.requestRestart, drain))
	a.Gate.InGateway = true
	a.Batches = &agent.Batches{
		DB:  a.DB,
		Log: a.Log,
		// The result file of a batch goes into the spill folder, which has one cleanup.
		SpillDir:  filepath.Join(a.DataDir, "cache", "spill"),
		SpillDays: a.Cfg.Context.SpillRetentionDays,
		Redact:    a.Redactor.Redact,
		Enqueue: func(ctx context.Context, key, text string, owner bool, outside tools.OutsideFacts) error {
			if err := a.Gateway().EnqueueAs(ctx, key, text, owner, outside); err != nil {
				return err
			}
			// A batch result can lift the barrier of a goal that waits on the batches.
			if sess, err := a.Store.Active(ctx, key); err == nil && sess != nil {
				a.wakeGoal(ctx, sess.ID)
			}
			return nil
		},
		// The status message of a batch goes to the chat of its key.
		ShowStatus: func(ctx context.Context, s agent.BatchStatus) (string, error) {
			ref, err := a.Gateway().ShowStatus(ctx, s)
			return ref, statusErr(err)
		},
		// RecoverLost reports only the batches of the channels of this process.
		Owns: func(key string) bool {
			src, _, _ := strings.Cut(key, ":")
			_, ok := a.Gateway().Channels[src]
			return ok
		},
	}
	return nil
}

// statusErr maps gateway.ErrStopping to agent.ErrStatusOff, so the batch stops its timer while the gateway stops.
func statusErr(err error) error {
	if errors.Is(err, gateway.ErrStopping) {
		return agent.ErrStatusOff
	}
	return err
}

// cronCommands needs a.Cron and a.Sched. It sets the commands /jobs and /brief.
func (b *builder) cronCommands(_ context.Context) error {
	a := b.a
	gateway.Register(gateway.JobsCommand(a.Cron, a.runNow()))
	gateway.Register(gateway.BriefCommand(a.briefText))
	return nil
}

// tools needs a.Cfg, a.Cron, a.Memory, a.Learn, a.cfgPath, and a.role. It sets
// a.Registry, a.Procs, a.Handles, the tools, and a.MCP.
func (b *builder) tools(ctx context.Context) error {
	a := b.a
	a.Registry = tools.NewRegistry()
	a.Procs = tools.NewProcRegistry()
	a.Procs.Keep = time.Duration(a.Cfg.Terminal.ProcessKeepS) * time.Second
	a.Handles = security.NewHandles()
	a.registerTools()
	a.startMCP(ctx, a.cfgPath)
	return nil
}

// agent needs a.MCP (MCPGen needs it), a.Registry, a.Set, a.Learn, and a.recordUsage. It
// sets a.Agent.
func (b *builder) agent(_ context.Context) error {
	a, dir := b.a, b.a.DataDir
	a.Agent = &agent.Agent{
		Chains:         a.Set,
		Tools:          a.Registry,
		Store:          a.Store,
		DB:             a.DB,
		Cfg:            a.Cfg,
		Log:            a.Log,
		SpillDir:       filepath.Join(dir, "cache", "spill"),
		Redactor:       a.Redactor,
		Handles:        a.Handles,
		BeforeToolText: func() { a.DotEnv.Refresh() },
		Prices:         a.Prices,
		Memory:         a.Memory,
		Skills:         a.Skills,
		WorkDir:        a.WorkDir,
		MediaInbox:     filepath.Join(dir, "cache", "media"),
		Compactor:      &ctxmgr.Compactor{Store: a.Store, DB: a.DB, Cfg: a.Cfg.Context, Log: a.Log},
	}
	// The frozen system prompt of each session. A /reload-mcp changes the MCP
	// generation, so the prompt is rebuilt.
	a.Agent.MCPGen = a.MCP.Generation
	a.Agent.Prompts = agent.NewPromptCache(a.Agent.SessionPrompt)
	a.Agent.Notices = a.Learn.Notices
	// A compaction starts a review of the part that the summary replaces.
	a.Agent.Compactor.OnCompact = a.Agent.ReviewOnCompaction
	// The compaction summary records its usage in an aux session.
	a.Agent.Compactor.Record = a.recordUsage
	// The chat type and the topic of a Telegram session go into its system prompt.
	a.Agent.ChatInfo = telegram.ChatInfo(a.Cfg.Telegram, telegram.User{})
	return nil
}

// delegation needs a.Agent, opts.Version, and a.Batches, which gatewayParts sets only in the
// gateway role. It sets a.ACP, a.Delegator, and Compactor.Todo.
func (b *builder) delegation(ctx context.Context) error {
	a := b.a
	a.startACP(ctx, b.opts.Version)
	a.registerDelegation()
	// The open items of the todo list go to the end of a compaction summary.
	a.Agent.Compactor.Todo = a.todoSnapshot
	return nil
}

// goalsAndCheckpoints needs a.Agent, a.Procs, and b.home. It sets a.Goals, the wake on a
// process exit, and a.Checkpoints.
func (b *builder) goalsAndCheckpoints(_ context.Context) error {
	a := b.a
	a.Goals = goals.NewManager(a.goalDeps())
	// A process exit can lift the barrier of a goal that waits on that process.
	a.Procs.OnExit(func(sessionID string, _ int) { a.wakeGoal(context.Background(), sessionID) })
	a.setupCheckpoints(b.home)
	return nil
}
