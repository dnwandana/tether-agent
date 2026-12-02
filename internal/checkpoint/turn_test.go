package checkpoint

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
)

func TestBeginTurnOff(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	m := New(Options{Cfg: config.CheckpointsConfig{Enabled: false, MaxSnapshots: 20}, DataDir: data})
	id := m.BeginTurn("s1", "fix the tests")
	if id != "" {
		t.Fatalf("an off manager gave the turn id %q", id)
	}
	if err := m.Take(context.Background(), id, "/p/app"); err != nil {
		t.Fatal(err)
	}
	m.EndTurn(context.Background(), id)
	if _, err := os.Stat(data); !os.IsNotExist(err) {
		t.Fatal("an off manager must not touch the disk")
	}
}

// TestTakeOncePerProjectAndTurn takes one checkpoint for each project in a turn. A later
// trigger in the same project only moves LastTouch.
func TestTakeOncePerProjectAndTurn(t *testing.T) {
	m, te := newTestManager(t, nil)
	ctx := context.Background()
	app := newProject(t, te, "app", map[string]string{"main.go": "package main\n", "sub/x.go": "package sub\n"})
	web := newProject(t, te, "web", map[string]string{"index.html": "<p>1</p>\n"})
	start := te.Now
	id := m.BeginTurn("s1", "fix the tests")
	if id == "" {
		t.Fatal("no turn id")
	}
	if err := m.Take(ctx, id, app); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(app, "main.go"), "package main // 2\n")
	te.Now = te.Now.Add(time.Minute)
	if err := m.Take(ctx, id, filepath.Join(app, "sub")); err != nil {
		t.Fatal(err)
	}
	if err := m.Take(ctx, id, web); err != nil {
		t.Fatal(err)
	}
	all, err := m.allMeta()
	if err != nil || len(all) != 2 {
		t.Fatalf("got %+v, %v; want 2 checkpoints", all, err)
	}
	var x Meta
	for _, a := range all {
		if a.Project == app {
			x = a
		}
	}
	if x.SessionID != "s1" || x.Label != "fix the tests" || x.Kind != "turn" || !x.At.Equal(start) ||
		!x.LastTouch.Equal(start.Add(time.Minute)) || x.After != "" {
		t.Fatalf("meta = %+v", x)
	}
	if got := gitOut(t, m, "cat-file", "blob", x.Hash+":main.go"); got != "package main" {
		t.Fatalf("the checkpoint holds %q, want the state before the change", got)
	}
	if h, _ := m.head(ctx, app); h != x.Hash {
		t.Fatalf("head = %s, want %s", h, x.Hash)
	}
	if got := gitOut(t, m, "for-each-ref", "--format=%(objectname)", keepRef(x.Hash)); got != x.Hash {
		t.Fatalf("keep ref = %q", got)
	}
}

// TestForegroundChildSharesTurn runs 4 parallel takes with one turn id, as a parent and its
// foreground children do. Only one checkpoint is taken, and each call returns after it.
func TestForegroundChildSharesTurn(t *testing.T) {
	m, te := newTestManager(t, nil)
	ctx := context.Background()
	app := newProject(t, te, "app", map[string]string{"main.go": "package main\n"})
	id := m.BeginTurn("s1", "fix the tests")
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Go(func() {
			errs[i] = m.Take(ctx, id, app)
			if all, _ := m.allMeta(); len(all) != 1 {
				errs[i] = fmt.Errorf("Take returned before the checkpoint existed: %d", len(all))
			}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	if all, _ := m.allMeta(); len(all) != 1 {
		t.Fatalf("got %d checkpoints, want 1", len(all))
	}
}

// TestTakeSkipsNoChange: with no change since the last checkpoint of the same session, the
// turn uses that checkpoint. Another session gets its own checkpoint.
func TestTakeSkipsNoChange(t *testing.T) {
	m, te := newTestManager(t, nil)
	ctx := context.Background()
	app := newProject(t, te, "app", map[string]string{"main.go": "v1\n"})
	id1 := m.BeginTurn("s1", "look around")
	if err := m.Take(ctx, id1, app); err != nil {
		t.Fatal(err)
	}
	m.EndTurn(ctx, id1)
	te.Now = te.Now.Add(time.Minute)
	id2 := m.BeginTurn("s1", "fix the tests")
	if err := m.Take(ctx, id2, app); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(app, "main.go"), "v2\n")
	m.EndTurn(ctx, id2)
	all, _ := m.allMeta()
	if len(all) != 1 {
		t.Fatalf("got %d checkpoints, want 1", len(all))
	}
	if x := all[0]; x.Label != "fix the tests" || x.Files != 1 || x.After == "" {
		t.Fatalf("meta = %+v", x)
	}
	if got := gitOut(t, m, "cat-file", "blob", all[0].After+":main.go"); got != "v2" {
		t.Fatalf("after = %q", got)
	}
	writeFile(t, filepath.Join(app, "main.go"), "v1\n")
	te.Now = te.Now.Add(time.Minute)
	id3 := m.BeginTurn("s2", "other chat")
	if err := m.Take(ctx, id3, app); err != nil {
		t.Fatal(err)
	}
	if all, _ := m.allMeta(); len(all) != 2 {
		t.Fatalf("another session must get its own checkpoint, got %d", len(all))
	}
}

func TestEndTurnTakesAfterSnapshot(t *testing.T) {
	m, te := newTestManager(t, nil)
	ctx := context.Background()
	app := newProject(t, te, "app", map[string]string{"main.go": "v1\n", "old.go": "x\n"})
	id := m.BeginTurn("s1", "refactor")
	if err := m.Take(ctx, id, app); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(app, "main.go"), "v2\n")
	writeFile(t, filepath.Join(app, "new.go"), "y\n")
	os.Remove(filepath.Join(app, "old.go"))
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	m.EndTurn(stopped, id) // a turn that /stop ended still gets its "after" snapshot
	all, _ := m.allMeta()
	x := all[0]
	if x.After == "" || x.Files != 3 {
		t.Fatalf("meta = %+v", x)
	}
	if got := gitOut(t, m, "for-each-ref", "--format=%(objectname)", afterRef(x.Hash)); got != x.After {
		t.Fatalf("after ref = %q, want %s", got, x.After)
	}
	if got := treeFiles(t, m, x.After); !reflect.DeepEqual(got, []string{"go.mod", "main.go", "new.go"}) {
		t.Fatalf("after tree = %v", got)
	}
	m.EndTurn(ctx, id) // a second end does nothing
}

func TestTakeTimeoutSkipsProject(t *testing.T) {
	m, te := newTestManager(t, nil)
	ctx := context.Background()
	if err := m.usable(ctx); err != nil {
		t.Fatal(err)
	}
	app := newProject(t, te, "app", map[string]string{"main.go": "v1\n"})
	old := takeBudget
	takeBudget = time.Nanosecond
	err := m.Take(ctx, m.BeginTurn("s1", "slow"), app)
	takeBudget = old
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want a deadline error", err)
	}
	if !strings.Contains(te.Log.String(), "ran out of time") {
		t.Fatalf("log = %s", te.Log.String())
	}
	if err := m.Take(ctx, m.BeginTurn("s1", "next"), app); err != nil {
		t.Fatal(err)
	}
	if all, _ := m.allMeta(); len(all) != 0 {
		t.Fatalf("a project that ran out of time must get no checkpoint, got %d", len(all))
	}
}

// TestTakeCallerDeadlineDoesNotSkipProject: a deadline of the caller, not the budget of the
// take, fails the take but keeps the project on.
func TestTakeCallerDeadlineDoesNotSkipProject(t *testing.T) {
	m, te := newTestManager(t, nil)
	ctx := context.Background()
	if err := m.usable(ctx); err != nil {
		t.Fatal(err)
	}
	app := newProject(t, te, "app", map[string]string{"main.go": "v1\n"})
	past, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer cancel()
	if err := m.Take(past, m.BeginTurn("s1", "child"), app); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want a deadline error", err)
	}
	if strings.Contains(te.Log.String(), "until the next start") {
		t.Fatalf("a caller deadline must not skip the project; log = %s", te.Log.String())
	}
	if err := m.Take(ctx, m.BeginTurn("s1", "next"), app); err != nil {
		t.Fatal(err)
	}
	if all, _ := m.allMeta(); len(all) != 1 {
		t.Fatalf("the next turn must get a checkpoint, got %d", len(all))
	}
}

func TestTakeKeepsMaxSnapshots(t *testing.T) {
	m, te := newTestManager(t, func(c *config.CheckpointsConfig) { c.MaxSnapshots = 2 })
	ctx := context.Background()
	app := newProject(t, te, "app", map[string]string{"main.go": "v0\n"})
	for i := range 3 {
		writeFile(t, filepath.Join(app, "main.go"), fmt.Sprintf("v%d\n", i+1))
		te.Now = te.Now.Add(time.Minute)
		id := m.BeginTurn("s1", fmt.Sprintf("turn %d", i))
		if err := m.Take(ctx, id, app); err != nil {
			t.Fatal(err)
		}
		m.EndTurn(ctx, id)
	}
	all, _ := m.allMeta()
	if len(all) != 2 || all[0].Label != "turn 1" || all[1].Label != "turn 2" {
		t.Fatalf("got %+v", all)
	}
}

func TestTakeRefusedFolder(t *testing.T) {
	m, te := newTestManager(t, nil)
	ctx := context.Background()
	id := m.BeginTurn("s1", "clean home")
	for _, dir := range []string{te.Home, te.Data, te.Temp} {
		if err := m.Take(ctx, id, dir); err != nil {
			t.Fatalf("%s: %v", dir, err)
		}
	}
	if err := m.Take(ctx, "no-such-turn", te.Home); err != nil {
		t.Fatal(err)
	}
	if all, _ := m.allMeta(); len(all) != 0 {
		t.Fatalf("got %d checkpoints, want 0", len(all))
	}
}

// TestTakeDoesNotReuseRollbackPoint: the head has the same tree and session, but it is a
// "before rollback" point. The turn gets its own checkpoint, so the list shows it.
func TestTakeDoesNotReuseRollbackPoint(t *testing.T) {
	m, te := newTestManager(t, nil)
	ctx := context.Background()
	app := newProject(t, te, "app", map[string]string{"main.go": "v1\n"})
	x := makeCheckpoint(t, m, app, "s1")
	x.Kind = kindBeforeRollback
	if err := m.writeMeta(x); err != nil {
		t.Fatal(err)
	}
	te.Now = te.Now.Add(time.Minute)
	id := m.BeginTurn("s1", "fix the tests")
	if err := m.Take(ctx, id, app); err != nil {
		t.Fatal(err)
	}
	rows, err := m.List([]string{"s1"}, 10)
	if err != nil || len(rows) != 1 || rows[0].Hash == x.Hash || rows[0].Kind != "turn" || rows[0].Label != "fix the tests" {
		t.Fatalf("rows = %+v, %v; want one new turn checkpoint", rows, err)
	}
	if got, err := m.readMeta(x.Hash); err != nil || got.Kind != kindBeforeRollback {
		t.Fatalf("the point = %+v, %v", got, err)
	}
}

// TestTakeKeepsProjectOfStartInTurn: a second trigger in the same start folder of a turn does
// not read the metadata files again. It only moves LastTouch.
func TestTakeKeepsProjectOfStartInTurn(t *testing.T) {
	m, te := newTestManager(t, nil)
	ctx := context.Background()
	app := newProject(t, te, "app", map[string]string{"main.go": "v1\n"})
	id := m.BeginTurn("s1", "fix the tests")
	if err := m.Take(ctx, id, app); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(te.Data, "checkpoints/meta", strings.Repeat("c", 40)+".json"), "{bad")
	te.Now = te.Now.Add(time.Minute)
	if err := m.Take(ctx, id, app); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(te.Log.String(), "cannot read the metadata") {
		t.Fatalf("the second take read all the metadata files: %s", te.Log.String())
	}
	all, _ := m.allMeta()
	if len(all) != 1 || !all[0].LastTouch.Equal(te.Now) {
		t.Fatalf("got %+v; want one checkpoint with a new LastTouch", all)
	}
}
