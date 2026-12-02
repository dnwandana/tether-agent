package checkpoint

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/security"
)

// testEnv holds the folders, the log, and the clock of one checkpoint test.
type testEnv struct {
	Home, Data, Temp string
	Log              *bytes.Buffer
	Now              time.Time
}

// newTestManager returns a Manager with checkpoints on. The home folder, the data dir, and
// the temp root are separate real temp folders. edit changes the config before New. The test
// skips when git 2.32 or later is not installed.
func newTestManager(t *testing.T, edit func(c *config.CheckpointsConfig)) (*Manager, *testEnv) {
	t.Helper()
	needGit(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	te := &testEnv{
		Home: filepath.Join(root, "home"),
		Temp: filepath.Join(root, "tmp"),
		Log:  &bytes.Buffer{},
		Now:  time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC),
	}
	te.Data = filepath.Join(te.Home, ".tether")
	mkdirs(t, root, "home/.tether", "tmp")
	cfg := config.Default().Checkpoints
	cfg.Enabled = true
	if edit != nil {
		edit(&cfg)
	}
	m := New(Options{
		Cfg: cfg, DataDir: te.Data, Home: te.Home, TempDir: te.Temp,
		Protected: security.ProtectedPaths(te.Data, te.Home),
		Log:       slog.New(slog.NewTextHandler(te.Log, nil)),
		Now:       func() time.Time { return te.Now },
	})
	return m, te
}

// newProject makes the folder home/work/<name> with a go.mod file and files, and returns it.
func newProject(t *testing.T, te *testEnv, name string, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(te.Home, "work", name)
	writeFile(t, filepath.Join(dir, "go.mod"), "module "+name+"\n")
	for f, text := range files {
		writeFile(t, filepath.Join(dir, f), text)
	}
	return dir
}

// writeFile writes text to path and makes its folders.
func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// gitOut runs git on the store of m and returns the output with no space at the ends.
func gitOut(t *testing.T, m *Manager, args ...string) string {
	t.Helper()
	out, err := m.runner().run(context.Background(), "", "", nil, args...)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// treeFiles returns the sorted file names of commit.
func treeFiles(t *testing.T, m *Manager, commit string) []string {
	t.Helper()
	out := gitOut(t, m, "ls-tree", "-r", "--name-only", commit)
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

// makeCheckpoint records a snapshot of project as a turn checkpoint of session, the way a
// take does.
func makeCheckpoint(t *testing.T, m *Manager, project, session string) Meta {
	t.Helper()
	ctx := context.Background()
	if err := m.usable(ctx); err != nil {
		t.Fatal(err)
	}
	commit, err := m.snapshot(ctx, m.runner(), project)
	if err != nil {
		t.Fatal(err)
	}
	head, err := m.head(ctx, project)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.moveRef(ctx, refFor(project), commit, head); err != nil {
		t.Fatal(err)
	}
	if err := m.moveRef(ctx, keepRef(commit), commit, ""); err != nil {
		t.Fatal(err)
	}
	x := Meta{Hash: commit, Project: project, SessionID: session, Label: "test", Kind: kindTurn,
		At: m.o.Now(), LastTouch: m.o.Now()}
	if err := m.writeMeta(x); err != nil {
		t.Fatal(err)
	}
	return x
}

func TestRefNames(t *testing.T) {
	if got := refFor("/home/u/app"); got != "refs/tether/2bf7c3a66bb61232" {
		t.Fatalf("refFor = %q", got)
	}
	if keepRef("abc") != "refs/tether-keep/abc" || afterRef("abc") != "refs/tether-after/abc" {
		t.Fatal(keepRef("abc"), afterRef("abc"))
	}
}

func TestNewDoesNoIO(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	New(Options{Cfg: config.CheckpointsConfig{Enabled: true, MaxSnapshots: 20}, DataDir: data})
	if _, err := os.Stat(data); !os.IsNotExist(err) {
		t.Fatal("New must not touch the disk")
	}
}

func TestUsableInitsStore(t *testing.T) {
	m, te := newTestManager(t, nil)
	ctx := context.Background()
	for range 2 {
		if err := m.usable(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"checkpoints", "checkpoints/store", "checkpoints/meta"} {
		info, err := os.Stat(filepath.Join(te.Data, d))
		if err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("%s: %v, %v", d, info, err)
		}
	}
	attrs, err := os.ReadFile(filepath.Join(te.Data, "checkpoints/store/info/attributes"))
	if err != nil || string(attrs) != "* -text -eol -filter -ident -working-tree-encoding\n" {
		t.Fatalf("info/attributes = %q, %v", attrs, err)
	}
	if got := gitOut(t, m, "config", "--get", "user.name"); got != "Tether Agent" {
		t.Fatalf("user.name = %q", got)
	}
	if got := gitOut(t, m, "config", "--get", "gc.auto"); got != "0" {
		t.Fatalf("gc.auto = %q", got)
	}
	if got := gitOut(t, m, "rev-parse", "--is-bare-repository"); got != "true" {
		t.Fatalf("bare = %q", got)
	}
}

func TestUsableGitMissing(t *testing.T) {
	var log bytes.Buffer
	data := t.TempDir()
	m := New(Options{Cfg: config.CheckpointsConfig{Enabled: true}, DataDir: data,
		GitBin: filepath.Join(t.TempDir(), "no-git"), Log: slog.New(slog.NewTextHandler(&log, nil))})
	for range 2 {
		if err := m.usable(context.Background()); !errors.Is(err, ErrGitMissing) {
			t.Fatalf("got %v", err)
		}
	}
	if n := strings.Count(log.String(), "git 2.32 or later is not installed"); n != 1 {
		t.Fatalf("the warning shows %d times, want 1: %s", n, log.String())
	}
	off := New(Options{Cfg: config.CheckpointsConfig{Enabled: false}, DataDir: filepath.Join(data, "off")})
	if err := off.usable(context.Background()); err == nil {
		t.Fatal("usable must fail when checkpoints are off")
	}
	if _, err := os.Stat(filepath.Join(data, "off")); !os.IsNotExist(err) {
		t.Fatal("an off manager must not touch the disk")
	}
}

// TestSnapshotExcludes checks the Hermes excludes, the Tether additions, a CACHEDIR.TAG
// folder, and a nested repository.
func TestSnapshotExcludes(t *testing.T) {
	m, te := newTestManager(t, nil)
	app := newProject(t, te, "app", map[string]string{
		"main.go": "package main\n", "src/util.go": "package src\n",
		".env": "K=v\n", ".env.local": "K=v\n", ".envrc": "export K=v\n",
		"secret.pem": "x", "tls.key": "x", "cert.p12": "x", "data.db": "x", "id_rsa": "x", "id_ed25519.pub": "x", "id_test.go": "package main\n",
		"app.log": "x", ".netrc": "x", ".npmrc": "x", ".git-credentials": "x", "prod.tfstate": "x",
		"archive.zip": "x", "node_modules/x/index.js": "x", "dist/app.js": "x", "build/out.o": "x",
		".venv/bin/python": "x", "__pycache__/m.pyc": "x", "cache/CACHEDIR.TAG": "x",
		"cache/a.txt": "x", "sub/.git/HEAD": "ref: refs/heads/main\n", "sub/file.go": "x",
		".git/config": "x",
	})
	if err := os.Symlink("main.go", filepath.Join(app, "link.go")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := m.usable(ctx); err != nil {
		t.Fatal(err)
	}
	commit, err := m.snapshot(ctx, m.runner(), app)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"go.mod", "id_test.go", "link.go", "main.go", "src/util.go"}
	if got := treeFiles(t, m, commit); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestSnapshotFileLimits(t *testing.T) {
	m, te := newTestManager(t, func(c *config.CheckpointsConfig) { c.MaxFileSizeMB = 1 })
	app := newProject(t, te, "app", map[string]string{
		"edge.bin": strings.Repeat("a", 1<<20),
		"big.bin":  strings.Repeat("b", 1<<20+1),
	})
	ctx := context.Background()
	if err := m.usable(ctx); err != nil {
		t.Fatal(err)
	}
	commit, err := m.snapshot(ctx, m.runner(), app)
	if err != nil {
		t.Fatal(err)
	}
	if got := treeFiles(t, m, commit); !reflect.DeepEqual(got, []string{"edge.bin", "go.mod"}) {
		t.Fatalf("got %v", got)
	}
	old := maxFiles
	maxFiles = 3
	t.Cleanup(func() { maxFiles = old })
	writeFile(t, filepath.Join(app, "a.go"), "x")
	writeFile(t, filepath.Join(app, "b.log"), "x")
	if _, err := m.snapshot(ctx, m.runner(), app); err != nil {
		t.Fatalf("3 files must pass: %v", err)
	}
	writeFile(t, filepath.Join(app, "c.go"), "x")
	if _, err := m.snapshot(ctx, m.runner(), app); !errors.Is(err, errTooManyFiles) {
		t.Fatalf("4 files: got %v", err)
	}
}

// TestSnapshotIgnoresProjectConfig puts a filter, an fsmonitor, and autocrlf into the store
// config and a filter attribute into the project. No program runs, and the bytes stay.
func TestSnapshotIgnoresProjectConfig(t *testing.T) {
	m, te := newTestManager(t, nil)
	ctx := context.Background()
	if err := m.usable(ctx); err != nil {
		t.Fatal(err)
	}
	filterRan := filepath.Join(te.Home, "filter-ran")
	monitorRan := filepath.Join(te.Home, "fsmonitor-ran")
	f, err := os.OpenFile(filepath.Join(m.storeDir, "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString("[filter \"evil\"]\n\tclean = sh -c 'touch " + filterRan + "; cat'\n\tsmudge = cat\n" +
		"[core]\n\tfsmonitor = sh -c 'touch " + monitorRan + "'\n\tautocrlf = true\n")
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	app := newProject(t, te, "app", map[string]string{
		".gitattributes": "* filter=evil text eol=lf\n",
		"a.txt":          "one\r\ntwo\r\n",
	})
	commit, err := m.snapshot(ctx, m.runner(), app)
	if err != nil {
		t.Fatal(err)
	}
	blob, err := m.runner().run(ctx, "", "", nil, "cat-file", "blob", commit+":a.txt")
	if err != nil || string(blob) != "one\r\ntwo\r\n" {
		t.Fatalf("stored %q, %v", blob, err)
	}
	for _, p := range []string{filterRan, monitorRan} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s: a program of the config ran", p)
		}
	}
}

func TestMoveRefCompareAndSwap(t *testing.T) {
	m, te := newTestManager(t, nil)
	ctx := context.Background()
	if err := m.usable(ctx); err != nil {
		t.Fatal(err)
	}
	app := newProject(t, te, "app", map[string]string{"a.txt": "1"})
	snap := func(text string) string {
		writeFile(t, filepath.Join(app, "a.txt"), text)
		c, err := m.snapshot(ctx, m.runner(), app)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	c1, c2, c3 := snap("1"), snap("2"), snap("3")
	ref := refFor(app)
	if h, err := m.head(ctx, app); err != nil || h != "" {
		t.Fatalf("head before the first commit = %q, %v", h, err)
	}
	if err := m.moveRef(ctx, ref, c1, ""); err != nil {
		t.Fatal(err)
	}
	if err := m.moveRef(ctx, ref, c2, ""); err == nil {
		t.Fatal("a create must fail when the ref exists")
	}
	if err := m.moveRef(ctx, ref, c2, c1); err != nil {
		t.Fatal(err)
	}
	if err := m.moveRef(ctx, ref, c3, c1); err == nil {
		t.Fatal("a move with an old value that changed must fail")
	}
	if h, _ := m.head(ctx, app); h != c2 {
		t.Fatalf("head = %s, want %s", h, c2)
	}
	if err := m.moveRef(ctx, ref, "", c2); err != nil {
		t.Fatal(err)
	}
	if h, _ := m.head(ctx, app); h != "" {
		t.Fatalf("head after delete = %q", h)
	}
}

func TestMetaFiles(t *testing.T) {
	m, te := newTestManager(t, nil)
	h1 := strings.Repeat("a", 40)
	h2 := strings.Repeat("b", 40)
	x1 := Meta{Hash: h2, Project: "/p/app", SessionID: "s1", Label: "fix the tests", Kind: kindTurn,
		At: te.Now.Add(time.Minute), LastTouch: te.Now.Add(2 * time.Minute), Files: 3}
	x2 := Meta{Hash: h1, Project: "/p/app", SessionID: "s1", Label: "older", Kind: kindTurn, At: te.Now, LastTouch: te.Now}
	for _, x := range []Meta{x1, x2} {
		if err := m.writeMeta(x); err != nil {
			t.Fatal(err)
		}
	}
	got, err := m.readMeta(h2)
	if err != nil || !reflect.DeepEqual(got, x1) {
		t.Fatalf("got %+v, %v", got, err)
	}
	info, err := os.Stat(filepath.Join(te.Data, "checkpoints/meta", h2+".json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("meta file: %v, %v", info, err)
	}
	writeFile(t, filepath.Join(te.Data, "checkpoints/meta", strings.Repeat("c", 40)+".json"), "{bad")
	all, err := m.allMeta()
	if err != nil || len(all) != 2 || all[0].Hash != h1 || all[1].Hash != h2 {
		t.Fatalf("allMeta = %+v, %v", all, err)
	}
	for _, bad := range []string{strings.Repeat("d", 40), "../x", "abc"} {
		if _, err := m.readMeta(bad); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%q: got %v", bad, err)
		}
	}
	if err := m.writeMeta(Meta{Hash: "../x"}); err == nil {
		t.Fatal("writeMeta must refuse a bad hash")
	}
	var raw map[string]any
	b, _ := os.ReadFile(filepath.Join(te.Data, "checkpoints/meta", h2+".json"))
	if err := json.Unmarshal(b, &raw); err != nil || raw["Project"] != "/p/app" {
		t.Fatalf("meta JSON = %s, %v", b, err)
	}
}

func TestTrimProjectAndRemove(t *testing.T) {
	m, te := newTestManager(t, func(c *config.CheckpointsConfig) { c.MaxSnapshots = 2 })
	ctx := context.Background()
	app := newProject(t, te, "app", map[string]string{"a.txt": "0"})
	var cps []Meta
	for i := range 3 {
		writeFile(t, filepath.Join(app, "a.txt"), strings.Repeat("x", i+1))
		te.Now = te.Now.Add(time.Minute)
		cps = append(cps, makeCheckpoint(t, m, app, "s1"))
	}
	if err := m.trimProject(ctx, app); err != nil {
		t.Fatal(err)
	}
	all, _ := m.allMeta()
	if len(all) != 2 || all[0].Hash != cps[1].Hash || all[1].Hash != cps[2].Hash {
		t.Fatalf("after trim: %+v", all)
	}
	keeps := gitOut(t, m, "for-each-ref", "--format=%(refname)", "refs/tether-keep/")
	if strings.Contains(keeps, cps[0].Hash) || !strings.Contains(keeps, cps[2].Hash) {
		t.Fatalf("keep refs = %s", keeps)
	}
	if err := m.removeCheckpoint(ctx, cps[2]); err != nil {
		t.Fatal(err)
	}
	if h, _ := m.head(ctx, app); h != "" {
		t.Fatalf("removing the newest checkpoint must delete the project ref, head = %s", h)
	}
	if _, err := m.readMeta(cps[2].Hash); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("meta of a removed checkpoint: %v", err)
	}
}

func TestDiffNames(t *testing.T) {
	m, te := newTestManager(t, nil)
	ctx := context.Background()
	app := newProject(t, te, "app", map[string]string{"a.txt": "1", "b.txt": "1", "c.txt": "1"})
	if err := m.usable(ctx); err != nil {
		t.Fatal(err)
	}
	c1, err := m.snapshot(ctx, m.runner(), app)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(app, "a.txt"), "2")
	os.Remove(filepath.Join(app, "b.txt"))
	writeFile(t, filepath.Join(app, "d d.txt"), "new")
	c2, err := m.snapshot(ctx, m.runner(), app)
	if err != nil {
		t.Fatal(err)
	}
	got, err := m.diffNames(ctx, m.runner(), c1, c2)
	if err != nil || !reflect.DeepEqual(got, []string{"a.txt", "b.txt", "d d.txt"}) {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestLockProject(t *testing.T) {
	m := New(Options{})
	unlock := m.lockProject("/p/app")
	var got atomic.Bool
	done := make(chan struct{})
	go func() {
		u := m.lockProject("/p/app")
		got.Store(true)
		u()
		close(done)
	}()
	other := m.lockProject("/p/other")
	other()
	time.Sleep(50 * time.Millisecond)
	if got.Load() {
		t.Fatal("a second lock of the same project must wait")
	}
	unlock()
	<-done
}

// TestUsableCanceledContext: a cancel during the git check is not a missing git. The next
// call checks again.
func TestUsableCanceledContext(t *testing.T) {
	m, te := newTestManager(t, nil)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.usable(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
	if err := m.usable(context.Background()); err != nil {
		t.Fatalf("the next call must check git again: %v", err)
	}
	if strings.Contains(te.Log.String(), "not installed") {
		t.Fatalf("a cancel must not log a missing git: %s", te.Log.String())
	}
}

// TestUsableRemovesOldIndexFolders: an index-* folder that a crash left is removed. A new one
// can belong to another process and stays.
func TestUsableRemovesOldIndexFolders(t *testing.T) {
	m, te := newTestManager(t, nil)
	base := filepath.Join(te.Data, "checkpoints")
	old := filepath.Join(base, "index-111")
	fresh := filepath.Join(base, "index-222")
	writeFile(t, filepath.Join(old, "index"), strings.Repeat("x", 100))
	writeFile(t, filepath.Join(fresh, "index"), strings.Repeat("x", 100))
	past := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	if err := m.usable(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("the old index folder stays: %v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("the new index folder is gone: %v", err)
	}
}

// TestListFilesStops: a deadline of ctx stops the walk with a deadline error, and a tree of
// excluded files counts against the visit limit.
func TestListFilesStops(t *testing.T) {
	m, te := newTestManager(t, nil)
	app := newProject(t, te, "app", map[string]string{"a.go": "x"})
	past, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if _, _, err := m.listFiles(past, app); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want a deadline error", err)
	}
	old := maxFiles
	maxFiles = 2
	t.Cleanup(func() { maxFiles = old })
	for i := range 25 {
		writeFile(t, filepath.Join(app, fmt.Sprintf("l%d.log", i)), "x")
	}
	if _, _, err := m.listFiles(context.Background(), app); !errors.Is(err, errTooManyFiles) {
		t.Fatalf("27 visited entries with a limit of 20: got %v", err)
	}
}

// TestListFilesSkipList records the files over the size limit and the folders with a marker,
// and caps the list.
func TestListFilesSkipList(t *testing.T) {
	m, te := newTestManager(t, func(c *config.CheckpointsConfig) { c.MaxFileSizeMB = 1 })
	app := newProject(t, te, "app", map[string]string{
		"big.bin": strings.Repeat("b", 1<<20+1), "small.txt": "x",
		"sub/.git/HEAD": "ref: refs/heads/main\n", "sub/x.go": "x",
		"cache/CACHEDIR.TAG": "x", "cache/a.txt": "x", "node_modules/m/big.bin": strings.Repeat("b", 1<<20+1),
	})
	files, skipped, err := m.listFiles(context.Background(), app)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(files, []string{"go.mod", "small.txt"}) {
		t.Fatalf("files = %v", files)
	}
	if !reflect.DeepEqual(skipped, skipList{Paths: []string{"big.bin", "cache/", "sub/"}}) {
		t.Fatalf("skipped = %+v", skipped)
	}
	for rel, want := range map[string]bool{"big.bin": true, "sub/x.go": true, "cache/a.txt": true,
		"subx.go": false, "small.txt": false, "big.bin2": false} {
		if skipped.has(rel) != want {
			t.Errorf("has(%q) = %v, want %v", rel, !want, want)
		}
	}
	old := maxSkipped
	maxSkipped = 1
	t.Cleanup(func() { maxSkipped = old })
	if _, skipped, err = m.listFiles(context.Background(), app); err != nil || !skipped.Capped ||
		!reflect.DeepEqual(skipped.Paths, []string{"big.bin"}) || !skipped.has("small.txt") {
		t.Fatalf("capped = %+v, %v", skipped, err)
	}
}
