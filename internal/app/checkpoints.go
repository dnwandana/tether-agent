package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/checkpoint"
	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/gatewaylock"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// The checkpoint manager satisfies the interfaces of the agent and of /rollback.
var (
	_ agent.CheckpointTurns    = (*checkpoint.Manager)(nil)
	_ gateway.CheckpointSource = (*checkpoint.Manager)(nil)
)

// checkpointPruneEvery is the time between two prunes of the checkpoint store.
const checkpointPruneEvery = 24 * time.Hour

// checkpointState holds the prune throttle of the gateway role.
type checkpointState struct {
	mu      sync.Mutex
	pruneAt time.Time                   // the start of the last prune
	pruning bool                        // a prune runs now
	prune   func(context.Context) error // nil when checkpoints are off
}

// checkpointer takes a checkpoint of each target of a write before the tool runs.
type checkpointer struct {
	take interface {
		Take(ctx context.Context, turnID, start string) error
	}
	log *slog.Logger
}

// Before takes the checkpoints of the targets of one tool call. An error never stops the call.
// It does not log ErrGitMissing, because the manager logs the git warning once.
func (c *checkpointer) Before(ctx context.Context, env *tools.Env, tool string, args json.RawMessage) {
	if env == nil || env.CheckpointTurn == "" {
		return
	}
	for _, p := range checkpoint.Targets(tool, args, env.WorkDir) {
		if err := c.take.Take(ctx, env.CheckpointTurn, p); err != nil {
			if errors.Is(err, checkpoint.ErrGitMissing) {
				continue
			}
			c.log.Warn("checkpoints: cannot take a checkpoint", "tool", tool, "path", p, "err", err.Error())
		}
	}
}

// setupCheckpoints builds the checkpoint manager when checkpoints.enabled is true. It does
// no I/O.
func (a *App) setupCheckpoints(home string) {
	if !a.Cfg.Checkpoints.Enabled {
		return
	}
	m := checkpoint.New(checkpoint.Options{
		Cfg:       a.Cfg.Checkpoints,
		DataDir:   a.DataDir,
		Home:      home,
		TempDir:   os.TempDir(),
		GitBin:    "git",
		Protected: security.ProtectedPaths(a.DataDir, home),
		BaseEnv: func() []string {
			return security.ChildEnv(os.Environ(), a.DotEnv.Snapshot(), skillPassthrough(a.Cfg))
		},
		Log: a.Log,
		Now: time.Now,
	})
	a.Checkpoints = m
	a.Registry.SetCheckpointer(&checkpointer{take: m, log: a.Log})
	a.Agent.Checkpoints = m
	a.ck.prune = m.Prune
}

// tasksRunning reports whether a turn, a background batch, or a cron agent run is active.
// Outside the gateway role it also reports true while a gateway runs on the same data dir,
// because tether chat shares the checkpoint store but cannot see the turns of the gateway.
func (a *App) tasksRunning() bool {
	if len(a.Gateway().BusyKeys()) > 0 || a.Batches.RunningAny() > 0 ||
		(a.Sched != nil && a.Sched.ActiveRuns() > 0) {
		return true
	}
	return !a.gatewayRole && a.gatewayRunning()
}

// gatewayRunning reports whether a gateway process holds gateway.lock of the data dir. The
// probe does not keep the lock. Do not call it in the gateway role, because the gateway
// process holds the lock itself. A probe error counts as a running gateway, so a restore does
// not start when the state is not known.
func (a *App) gatewayRunning() bool {
	held, err := gatewaylock.Held(filepath.Join(a.DataDir, "gateway.lock"))
	if err != nil {
		a.Log.Warn("checkpoints: cannot check for a running gateway", "err", err.Error())
		return true
	}
	return held
}

// pruneCheckpoints starts a prune of the checkpoint store at most once in
// checkpointPruneEvery. It returns at once.
func (a *App) pruneCheckpoints(ctx context.Context) {
	a.ck.mu.Lock()
	prune := a.ck.prune
	if prune == nil || a.ck.pruning ||
		(!a.ck.pruneAt.IsZero() && a.now().Sub(a.ck.pruneAt) < checkpointPruneEvery) {
		a.ck.mu.Unlock()
		return
	}
	a.ck.pruneAt = a.now()
	a.ck.pruning = true
	a.ck.mu.Unlock()
	go func() {
		err := prune(context.WithoutCancel(ctx))
		if err != nil {
			a.Log.Warn("checkpoints: prune failed", "err", err.Error())
		}
		a.ck.mu.Lock()
		a.ck.pruning = false
		a.ck.mu.Unlock()
	}()
}
