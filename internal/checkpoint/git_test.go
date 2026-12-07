package checkpoint

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/security"
)

// needGit skips the test when git 2.32 or later is not installed.
func needGit(t *testing.T) {
	t.Helper()
	if err := CheckGit(context.Background(), "git"); err != nil {
		t.Skip("git 2.32 or later is not installed")
	}
}

// fakeGit writes a script that prints version and returns its path.
func fakeGit(t *testing.T, version string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "git")
	if err := os.WriteFile(p, []byte("#!/bin/sh\necho '"+version+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestGitVersionOK(t *testing.T) {
	for out, want := range map[string]bool{
		"git version 2.32.0\n":               true,
		"git version 2.43.0":                 true,
		"git version 2.39.3 (Apple Git-145)": true,
		"git version 2.45.1.windows.1":       true,
		"git version 3.0.0":                  true,
		"git version 2.31.8":                 false,
		"git version 1.9.5":                  false,
		"git version 2":                      false,
		"hub version 2.14.2":                 false,
		"":                                   false,
	} {
		if got := gitVersionOK(out); got != want {
			t.Errorf("gitVersionOK(%q) = %v, want %v", out, got, want)
		}
	}
}

func TestCheckGit(t *testing.T) {
	ctx := context.Background()
	if err := CheckGit(ctx, filepath.Join(t.TempDir(), "no-git")); !errors.Is(err, ErrGitMissing) {
		t.Fatalf("a missing program: %v", err)
	}
	if err := CheckGit(ctx, fakeGit(t, "git version 2.31.8")); !errors.Is(err, ErrGitMissing) {
		t.Fatalf("git 2.31: %v", err)
	}
	if err := CheckGit(ctx, fakeGit(t, "git version 2.32.0")); err != nil {
		t.Fatalf("git 2.32: %v", err)
	}
	if ErrGitMissing.Error() != "checkpoints: git 2.32 or later is not installed" {
		t.Fatal(ErrGitMissing)
	}
}

// TestGitEnviron checks that an outside GIT_* value does not reach git, and that each fixed
// variable is set once.
func TestGitEnviron(t *testing.T) {
	g := gitRunner{Bin: "git", StoreDir: "/d/checkpoints/store", BaseEnv: func() []string {
		return []string{"PATH=/usr/bin", "HOME=/h", "GIT_DIR=/evil", "GIT_SSH_COMMAND=x", "GIT_CONFIG_GLOBAL=/h/.gitconfig", "FOO=1"}
	}}
	env := g.environ("/w/app", "/d/checkpoints/index-1/index")
	for _, want := range []string{
		"PATH=/usr/bin", "HOME=/h", "FOO=1",
		"GIT_DIR=/d/checkpoints/store",
		"GIT_WORK_TREE=/w/app",
		"GIT_INDEX_FILE=/d/checkpoints/index-1/index",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_LITERAL_PATHSPECS=1",
	} {
		if !slices.Contains(env, want) {
			t.Errorf("the environment misses %q: %v", want, env)
		}
	}
	var gitVars []string
	for _, kv := range env {
		if strings.HasPrefix(kv, "GIT_") {
			gitVars = append(gitVars, kv)
		}
	}
	if len(gitVars) != 7 {
		t.Fatalf("got %d GIT_ entries, want 7: %v", len(gitVars), gitVars)
	}
	for _, kv := range g.environ("", "/i") {
		if strings.HasPrefix(kv, "GIT_WORK_TREE=") {
			t.Fatal("no work tree must give no GIT_WORK_TREE")
		}
	}
}

// TestGitEnvironDropsBoundSecret checks the default base environment: a bound secret of
// exec_secrets does not reach git.
func TestGitEnvironDropsBoundSecret(t *testing.T) {
	security.UpdatePolicy(func(p *security.Policy) { p.BoundSecrets = []string{"DEPLOY_TOKEN"} })
	t.Cleanup(security.ResetPolicy)
	t.Setenv("DEPLOY_TOKEN", "s3cret")
	g := gitRunner{Bin: "git", StoreDir: "/d/checkpoints/store"}
	for _, kv := range g.environ("", "/i") {
		if strings.HasPrefix(kv, "DEPLOY_TOKEN=") {
			t.Fatalf("the bound secret reached git: %q", kv)
		}
	}
}

// TestGitRunIgnoresOutsideConfig runs real git with an outside GIT_DIR and an outside global
// config. git must use the store, and the fixed -c flags must win.
func TestGitRunIgnoresOutsideConfig(t *testing.T) {
	needGit(t)
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "fsmonitor-ran")
	global := filepath.Join(home, ".gitconfig")
	if err := os.WriteFile(global, []byte("[core]\n\tfsmonitor = touch "+marker+"\n\thooksPath = "+home+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	t.Setenv("GIT_DIR", filepath.Join(root, "evil"))
	g := gitRunner{Bin: "git", StoreDir: filepath.Join(root, "checkpoints", "store")}
	if err := os.MkdirAll(filepath.Dir(g.StoreDir), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := g.run(ctx, "", "", nil, "init", "--bare", "--quiet"); err != nil {
		t.Fatal(err)
	}
	out, err := g.run(ctx, "", "", nil, "rev-parse", "--git-dir")
	if err != nil || strings.TrimSpace(string(out)) != g.StoreDir {
		t.Fatalf("git dir %q, %v; want %s", out, err, g.StoreDir)
	}
	for key, want := range map[string]string{"core.fsmonitor": "false", "core.hooksPath": "/dev/null",
		"core.excludesFile": "/dev/null", "core.attributesFile": "/dev/null"} {
		out, err := g.run(ctx, "", "", nil, "config", "--get", key)
		if err != nil || strings.TrimSpace(string(out)) != want {
			t.Errorf("%s = %q, %v; want %s", key, out, err, want)
		}
	}
	work := filepath.Join(root, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "a.txt"), []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	index, done, err := g.newIndex()
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if _, err := g.run(ctx, work, index, []byte("a.txt\x00"), "add", "-f", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("the fsmonitor of the outside config ran")
	}
	if _, err := os.Stat(filepath.Join(root, "evil")); !os.IsNotExist(err) {
		t.Fatal("git wrote the outside GIT_DIR")
	}
}

// TestGitRunBudget checks that a passed deadline stops the call with an error that wraps
// context.DeadlineExceeded.
func TestGitRunBudget(t *testing.T) {
	needGit(t)
	dl := time.Now().Add(-time.Second)
	g := gitRunner{Bin: "git", StoreDir: filepath.Join(t.TempDir(), "store"), Budget: &dl}
	_, err := g.run(context.Background(), "", "", nil, "--version")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want a deadline error", err)
	}
}

// TestGitRunTempIndex checks that each call with no index gets its own temp index, which the
// call removes, and that newIndex gives a new path each time.
func TestGitRunTempIndex(t *testing.T) {
	needGit(t)
	base := t.TempDir()
	g := gitRunner{Bin: "git", StoreDir: filepath.Join(base, "store")}
	ctx := context.Background()
	if _, err := g.run(ctx, "", "", nil, "init", "--bare", "--quiet"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.run(ctx, "", "", nil, "rev-parse", "--verify", "no-such-ref"); err == nil ||
		!strings.Contains(err.Error(), "checkpoints: git rev-parse failed") {
		t.Fatalf("got %v", err)
	}
	ents, err := os.ReadDir(base)
	if err != nil || len(ents) != 1 || ents[0].Name() != "store" {
		t.Fatalf("the folder holds %v, %v; want only store", ents, err)
	}
	a, doneA, err := g.newIndex()
	if err != nil {
		t.Fatal(err)
	}
	b, doneB, err := g.newIndex()
	if err != nil {
		t.Fatal(err)
	}
	if a == b || filepath.Base(a) != "index" {
		t.Fatalf("got %s and %s", a, b)
	}
	doneA()
	doneB()
	if _, err := os.Stat(filepath.Dir(a)); !os.IsNotExist(err) {
		t.Fatal("done must remove the temp folder of the index")
	}
}
