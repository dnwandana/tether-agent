package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/dnwandana/tether-agent/internal/acp"
	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/browser"
	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/cron"
	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/mcp"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// registerTools registers the built-in tools that need no channel. registerDelegation
// adds delegate_task.
func (a *App) registerTools() {
	cfg := a.Cfg
	spill := filepath.Join(a.DataDir, "cache", "spill")
	home, _ := os.UserHomeDir()
	protected := security.ProtectedPaths(a.DataDir, home)
	a.WebClient = tools.GuardedClient(cfg.Web.BlockPrivateNetworks, time.Duration(cfg.Web.HTTPTimeoutS)*time.Second, 3)
	imageWait := time.Duration(cfg.Media.ImageDownloadTimeoutS) * time.Second
	a.terminal = &tools.TerminalTool{
		DefaultTimeout: time.Duration(cfg.Terminal.DefaultTimeoutS) * time.Second,
		// A child keeps only the secret names of terminal.env_passthrough, and the bound
		// secrets of a matching command.
		Passthrough: func(*tools.Env) []string { return skillPassthrough(cfg) },
		Bound:       boundCommands(cfg),
		Store:       a.DotEnv,
		Pins:        &security.PinStore{DB: a.DB},
		Marks:       kvMarks{DB: a.DB},
		Handles:     a.Handles,
		SpillDir:    spill,
		InGateway:   a.role == RoleGateway,
		Procs:       a.Procs,
	}
	a.RegisterTool(a.terminal)
	// request_secret always registers. With an empty exec_secrets, it refuses each name.
	a.RegisterTool(tools.RequestSecretTool{Bound: boundCommands(cfg)})
	a.RegisterTool(tools.ReadFileTool{MaxLines: cfg.Files.ReadMaxLines, MaxLineChars: cfg.Files.ReadMaxLineChars})
	// With Protected nil, the file tools refuse the protected paths of env.DataDir.
	a.RegisterTool(tools.WriteFileTool{})
	a.RegisterTool(tools.PatchTool{ContextLines: cfg.Files.PatchContextLines})
	a.RegisterTool(&tools.WebFetchTool{Client: a.WebClient, MaxURLs: cfg.Web.FetchMaxURLs, MaxBytes: int64(cfg.Web.FetchMaxBytes)})
	a.RegisterTool(&tools.WebSearchTool{Client: a.WebClient, DefaultResults: cfg.Web.SearchDefaultResults, MaxResults: cfg.Web.SearchMaxResults})
	a.RegisterTool(tools.MemoryTool{Store: a.Memory, MaxChars: cfg.Context.ToolOutputMaxChars, Quotes: a.Learn.Owners,
		Held: heldStore{held: a.Learn.Held, now: a.now}})
	a.RegisterTool(tools.ClarifyTool{Timeout: time.Duration(cfg.Approvals.TimeoutS) * time.Second})
	a.RegisterTool(tools.SessionSearchTool{
		Store: a.Store, Cron: a.Cron, MaxChars: cfg.Context.ToolOutputMaxChars,
		DefaultResults: cfg.Sessions.SearchDefaultResults, MaxResults: cfg.Sessions.SearchMaxResults,
		DefaultWindow: cfg.Sessions.ScrollDefaultWindow, MaxWindow: cfg.Sessions.ScrollMaxWindow,
	})
	// Sessions lets the first call after a restart restore the list from the history.
	a.RegisterTool(tools.TodoTool{Sessions: a.Store})
	a.RegisterTool(tools.SkillViewTool{Catalog: a.Skills, Reads: a.Learn.SkillLog,
		Archived: func(ctx context.Context, name string) bool { return a.Learn.Curator.IsArchived(ctx, name) }, MaxLinkedFiles: cfg.Skills.ViewMaxLinkedFiles, EnvStatus: func(names []string) []string { return envStatus(cfg, a.DotEnv, names) }})
	a.RegisterTool(tools.SkillsListTool{Catalog: a.Skills})
	a.RegisterTool(tools.SkillManageTool{Mgr: a.Learn.Skills, Catalog: a.Skills})
	cfgBrowser := cfg.Browser
	a.Browser = &browser.Manager{
		ProfileDir: filepath.Join(a.DataDir, "cache", "chrome-profile"),
		IdleClose:  time.Duration(cfgBrowser.IdleCloseMinutes) * time.Minute,
		Log:        a.Log,
	}
	// New does not look for Chrome. The first browser call does.
	tools.RegisterBrowserTools(a.Registry, &tools.BrowserTools{
		M:             a.Browser,
		ActionTimeout: time.Duration(cfgBrowser.ActionTimeoutS) * time.Second,
		ExcerptChars:  cfgBrowser.NavigateExcerptChars,
		Settle:        time.Duration(cfgBrowser.SettleS * float64(time.Second)),
		ShotDir:       filepath.Join(a.DataDir, "cache", "screenshots"),
		DetectErr: sync.OnceValue(func() error {
			p, err := browser.DetectChrome(cfgBrowser.ChromePath, exec.LookPath, os.Getenv, runtime.GOOS)
			if err != nil {
				return err
			}
			a.Browser.ChromePath = p
			return nil
		}),
	})
	a.Media = &tools.MediaSet{
		Cfg:       cfg.Media,
		Providers: cfg.Providers,
		Dir:       filepath.Join(a.DataDir, "cache", "media"),
		HC:        newKeyClient(),
		// An image URL in an endpoint response comes from the network, so the client is guarded.
		Download:  tools.GuardedClient(true, imageWait, 3),
		Env:       security.ChildEnv(os.Environ(), a.DotEnv.Snapshot(), cfg.Terminal.EnvPassthrough),
		Log:       a.Log,
		Protected: protected,
	}
	for _, t := range a.Media.Tools() {
		a.RegisterTool(t)
	}
	a.RegisterTool(tools.CronJobTool{
		Store:           a.Cron,
		RunNow:          a.runNow(),
		CurrentProvider: a.currentProvider,
		Sessions:        a.Store,
		ScriptsDir:      filepath.Join(a.DataDir, "scripts"),
		MissedRuns:      cfg.Cron.MissedRuns,
		Tick:            time.Duration(cfg.Cron.TickS) * time.Second,
		GraceMin:        time.Duration(cfg.Cron.GraceMinS) * time.Second,
		GraceMax:        time.Duration(cfg.Cron.GraceMaxS) * time.Second,
		PrivateTarget:   a.draftPrivateTarget,
		// AddTelegram sets a.titles after this call, so the function reads the field at each
		// call. With no Telegram client, the card shows "unknown chat".
		TargetInfo: func(ctx context.Context, t cron.Target) cron.TargetInfo {
			if a.titles == nil {
				return cron.TargetInfo{}
			}
			return a.cronTargetInfo(ctx, t)
		},
	})
	// view_image exists only when a vision provider exists.
	if vp, ok := tools.VisionProvider(cfg, a.Providers); ok {
		// The image download has its own client, so web.http_timeout_s does not cut it.
		a.RegisterTool(tools.VisionTool{
			Prov:            vp,
			Client:          tools.GuardedClient(cfg.Web.BlockPrivateNetworks, imageWait, 3),
			MaxBytes:        int64(cfg.Media.VisionMaxBytes),
			DownloadTimeout: imageWait,
			Record:          a.recordUsage,
			Protected:       protected,
		})
	}
	// execute_code needs python3. Without it, the tool is hidden and doctor reports it.
	if python, err := exec.LookPath("python3"); err == nil {
		a.RegisterTool(tools.ExecuteCodeTool{
			Reg:            a.Registry,
			ScratchRoot:    filepath.Join(a.DataDir, "cache"),
			TimeoutS:       cfg.CodeExecution.TimeoutS,
			MaxCalls:       cfg.CodeExecution.MaxToolCalls,
			MaxStdout:      cfg.CodeExecution.MaxStdoutBytes,
			Python:         python,
			DotEnv:         a.DotEnv.Snapshot(),
			Passthrough:    func(*tools.Env) []string { return skillPassthrough(cfg) },
			InGateway:      a.role == RoleGateway,
			MaxStderrChars: cfg.CodeExecution.MaxStderrChars,
			Callable:       cfg.CodeExecution.Callable,
			Concurrency:    max(cfg.Agent.ToolConcurrency, 1),
			MaxPauseS:      cfg.Approvals.TimeoutS,
			CodeCalls:      a.Store,
			Redactor:       a.Gate.Redactor,
		})
	}
}

// RegisterTool adds t to the registry.
func (a *App) RegisterTool(t tools.Tool) { a.Registry.Register(t) }

// currentProvider returns the provider name of the model override of the session, else
// "primary".
func (a *App) currentProvider(env *tools.Env) string {
	if env == nil || env.SessionID == "" {
		return "primary"
	}
	s, err := a.Store.Get(context.Background(), env.SessionID)
	if err != nil || s.ModelOverride == "" {
		return "primary"
	}
	name, _, _ := strings.Cut(s.ModelOverride, ":")
	if _, ok := a.Providers[name]; !ok {
		return "primary"
	}
	return name
}

// runNow returns the Run now function of the scheduler. The chat role has no scheduler, so
// it returns nil: Run now then makes the job due, and the gateway runs it.
func (a *App) runNow() func(context.Context, string) error {
	if a.Sched == nil {
		return nil
	}
	return a.Sched.RunNow
}

// registerDelegation registers delegate_task over the agent. Only the gateway
// role runs background batches: the router puts their results on the parent key as a new
// turn. In the chat role, background: true returns an error, and the model runs the
// tasks in the foreground.
func (a *App) registerDelegation() {
	a.Delegator = &agent.Delegator{Agent: a.Agent}
	a.Delegator.Batches = a.Batches
	d := a.Cfg.Delegation
	tool := tools.DelegateTool{
		Runner:        a.Delegator,
		MaxConcurrent: d.MaxConcurrentChildren,
		MaxDepth:      d.MaxSpawnDepth,
		MaxIterations: d.MaxIterations,
		TimeoutS:      d.ChildTimeoutS,
	}
	if a.Batches != nil {
		tool.Background = a.Delegator
	}
	a.RegisterTool(tool)
	// The tool exists only with a manager. A nil *acp.Manager in the interface is not nil.
	if a.ACP != nil {
		a.RegisterTool(tools.NewACPDelegateTool(a.Cfg.ACP, a.ACP, approvalWait(a.Cfg.Approvals.TimeoutS)))
	}
}

// mcpReapEvery is the time between two checks for idle MCP servers. Tests change it.
var mcpReapEvery = time.Minute

// startMCP makes the MCP manager, registers the MCP tools from the tool list cache, adds
// /reload-mcp, and starts the idle reaper. A server that fails to load only logs a warning.
func (a *App) startMCP(ctx context.Context, cfgPath string) {
	a.MCP = &mcp.Manager{
		Servers:  a.Cfg.MCP.Servers,
		CacheDir: filepath.Join(a.DataDir, "cache", "mcp-tools"),
		Log:      a.Log,
		BaseEnv:  os.Environ(),
		EnvStore: a.DotEnv,
		LoadServers: func() (map[string]config.MCPServer, error) {
			// A /reload-mcp sees a value that the owner saved after the start.
			a.DotEnv.Refresh()
			c, err := config.Load(cfgPath, security.EnvLookup(a.DotEnv.Snapshot()))
			if err != nil {
				return nil, err
			}
			if err := CheckConfig(c); err != nil {
				return nil, err
			}
			return c.MCP.Servers, nil
		},
	}
	if err := a.MCP.Init(ctx, a.Registry); err != nil {
		a.Log.Warn("mcp: some servers did not load, so their tools are missing", "err", err.Error())
	}
	gateway.Register(gateway.ReloadMCPCommand(a.MCP))
	mctx, stop := context.WithCancel(context.WithoutCancel(ctx))
	a.mcpStop = stop
	// The goroutine keeps its own copy of the manager, because Close sets a.MCP to nil.
	m := a.MCP
	a.mcpWait = runEvery(mctx, mcpReapEvery, func(context.Context) { m.ReapIdle() })
}

// acpReapEvery is the time between two checks for idle coding agent processes. Tests change it.
var acpReapEvery = time.Minute

// startACP builds the manager of the coding agents and starts its idle reaper. It starts
// no adapter process: the first acp_delegate call starts one.
func (a *App) startACP(ctx context.Context, version string) {
	if !a.Cfg.ACP.Enabled {
		return
	}
	if len(a.Cfg.ACP.EnabledAgents()) == 0 {
		a.Log.Warn("acp: acp.enabled is true, but no agent is enabled, so acp_delegate is not registered")
		return
	}
	if version == "" {
		version = "dev"
	}
	a.ACP = acp.NewManager(acp.ManagerOptions{
		Config:        a.Cfg.ACP,
		DataDir:       a.DataDir,
		EnvStore:      a.DotEnv,
		Store:         acp.NewStore(a.DB),
		ClientVersion: version,
		Log:           a.Log,
	})
	a.closeACP = a.ACP.Close
	// The reaper has its own ticker. A stop of an adapter takes up to 2 s, and that must
	// not delay the MCP reap.
	actx, stop := context.WithCancel(context.WithoutCancel(ctx))
	a.acpStop = stop
	m := a.ACP
	a.acpWait = runEvery(actx, acpReapEvery, func(context.Context) { m.ReapIdle() })
}
