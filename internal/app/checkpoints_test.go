package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/checkpoint"
	"github.com/dnwandana/tether-agent/internal/gatewaylock"
	"github.com/dnwandana/tether-agent/internal/tools"
)

const checkpointsOn = "checkpoints:\n  enabled: true\n"

func TestCheckpointsOffByDefault(t *testing.T) {
	a := newApp(t)
	if a.Checkpoints != nil || a.Agent.Checkpoints != nil {
		t.Fatal("checkpoints are off by default")
	}
	d := a.Deps()
	if d.Checkpoints != nil {
		t.Fatalf("Deps().Checkpoints must be a nil interface, got %#v", d.Checkpoints)
	}
	if d.TasksRunning == nil || d.TasksRunning() {
		t.Fatal("an idle app runs no task")
	}
	if d.BackgroundProcs == nil || len(d.BackgroundProcs()) != 0 {
		t.Fatal("Deps().BackgroundProcs must be set, and an idle app has no background command")
	}
}

func TestCheckpointsOnWiresTheManager(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t), checkpointsOn)
	a, err := New(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	if a.Checkpoints == nil {
		t.Fatal("no checkpoint manager")
	}
	if a.Agent.Checkpoints != agent.CheckpointTurns(a.Checkpoints) {
		t.Fatal("the agent must get the manager")
	}
	if a.Deps().Checkpoints == nil {
		t.Fatal("/rollback must get the manager")
	}
	if _, err := os.Stat(filepath.Join(dir, "checkpoints")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("app.New must not make the store:", err)
	}
}

type takeCall struct{ turn, start string }

type fakeTaker struct {
	mu    sync.Mutex
	calls []takeCall
	err   error
}

func (f *fakeTaker) Take(_ context.Context, turn, start string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, takeCall{turn, start})
	return f.err
}

func TestCheckpointerTakesEachTarget(t *testing.T) {
	work := t.TempDir()
	args := json.RawMessage(`{"path":"src/main.go","content":"package main"}`)
	targets := checkpoint.Targets("write_file", args, work, []string{filepath.Join(work, "src/main.go")})
	if len(targets) == 0 {
		t.Fatal("write_file must have a target")
	}
	f := &fakeTaker{}
	c := &checkpointer{take: f, log: slog.New(slog.DiscardHandler)}
	c.Before(ctx, &tools.Env{CheckpointTurn: "turn-1", WorkDir: work}, "write_file", args, []string{filepath.Join(work, "src/main.go")})
	var want []takeCall
	for _, p := range targets {
		want = append(want, takeCall{"turn-1", p})
	}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("got %v, want %v", f.calls, want)
	}
}

func TestCheckpointerSkipsACallWithNoTurn(t *testing.T) {
	f := &fakeTaker{}
	c := &checkpointer{take: f, log: slog.New(slog.DiscardHandler)}
	c.Before(ctx, &tools.Env{WorkDir: t.TempDir()}, "write_file", json.RawMessage(`{"path":"a.go","content":""}`), nil)
	if len(f.calls) != 0 {
		t.Fatal("a call with no checkpoint turn takes no checkpoint:", f.calls)
	}
}

func TestCheckpointerLogsATakeError(t *testing.T) {
	var buf bytes.Buffer
	f := &fakeTaker{err: errors.New("checkpoints: git 2.32 or later is not installed")}
	c := &checkpointer{take: f, log: slog.New(slog.NewTextHandler(&buf, nil))}
	work := t.TempDir()
	c.Before(ctx, &tools.Env{CheckpointTurn: "turn-1", WorkDir: work}, "write_file",
		json.RawMessage(`{"path":"a.go","content":""}`), []string{filepath.Join(work, "a.go")})
	if !strings.Contains(buf.String(), "level=WARN") || !strings.Contains(buf.String(), "git 2.32 or later") {
		t.Fatalf("log: %s", buf.String())
	}
}

// The manager logs the git warning once, so a take without git logs nothing more.
func TestCheckpointerSkipsTheGitMissingLog(t *testing.T) {
	var buf bytes.Buffer
	f := &fakeTaker{err: fmt.Errorf("take: %w", checkpoint.ErrGitMissing)}
	c := &checkpointer{take: f, log: slog.New(slog.NewTextHandler(&buf, nil))}
	work := t.TempDir()
	c.Before(ctx, &tools.Env{CheckpointTurn: "turn-1", WorkDir: work}, "write_file",
		json.RawMessage(`{"path":"a.go","content":""}`), []string{filepath.Join(work, "a.go")})
	if len(f.calls) == 0 {
		t.Fatal("the checkpointer must try the take")
	}
	if buf.Len() != 0 {
		t.Fatalf("a missing git must not log at each take: %s", buf.String())
	}
}

// tether chat cannot see the turns of a running gateway, so it counts a held gateway.lock as
// a running task.
func TestTasksRunningInChatSeesTheGateway(t *testing.T) {
	a := newApp(t)
	if a.tasksRunning() {
		t.Fatal("no gateway runs")
	}
	release, err := gatewaylock.Acquire(filepath.Join(a.DataDir, "gateway.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if !a.tasksRunning() {
		t.Fatal("a running gateway must count as a running task in tether chat")
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if a.tasksRunning() {
		t.Fatal("the probe must not keep the lock, and a stopped gateway runs no task")
	}
}

// The gateway holds gateway.lock itself, so the gateway role does not probe the lock.
func TestTasksRunningInGatewayIgnoresTheLock(t *testing.T) {
	a := gatewayApp(t, "", "")
	release, err := gatewaylock.Acquire(filepath.Join(a.DataDir, "gateway.lock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = release() })
	if a.tasksRunning() {
		t.Fatal("the gateway role must not count its own lock as a task")
	}
}

func TestTasksRunningIsFalseWhenIdle(t *testing.T) {
	a := gatewayApp(t, "", checkpointsOn)
	if a.Sched == nil || a.Batches == nil {
		t.Fatal("the gateway role has a scheduler and batches")
	}
	if a.tasksRunning() {
		t.Fatal("an idle gateway runs no task")
	}
}

func TestPruneRunsOnceADay(t *testing.T) {
	a := newApp(t)
	now := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	a.clock = func() time.Time { return now }
	runs := make(chan struct{}, 4)
	a.ck.prune = func(context.Context) error { runs <- struct{}{}; return nil }
	a.ck.pruneThrottle.every = checkpointPruneEvery
	wait := func(want int) {
		t.Helper()
		got := 0
		deadline := time.After(2 * time.Second)
		for got < want {
			select {
			case <-runs:
				got++
			case <-deadline:
				t.Fatalf("got %d prunes, want %d", got, want)
			}
		}
		select {
		case <-runs:
			t.Fatal("one prune too many")
		case <-time.After(50 * time.Millisecond):
		}
	}
	a.pruneCheckpoints(ctx)
	wait(1)
	now = now.Add(23 * time.Hour)
	a.pruneCheckpoints(ctx)
	wait(0)
	now = now.Add(2 * time.Hour)
	a.pruneCheckpoints(ctx)
	wait(1)
}

func TestPruneDoesNothingWhenOff(t *testing.T) {
	a := newApp(t)
	a.pruneCheckpoints(ctx) // must not panic with no manager
	if !a.ck.pruneThrottle.last.IsZero() {
		t.Fatal("no prune with checkpoints off")
	}
}
