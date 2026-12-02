// Package checkpoint keeps file checkpoints of project folders in one shadow git store in
// the data dir. The design follows the CheckpointManager of Hermes Agent
// (agent/checkpoints/). The package imports only config, security, and the standard library.
package checkpoint

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dnwandana/tether-agent/internal/security"
)

// ErrGitMissing marks a missing git program or a git older than 2.32. GIT_CONFIG_GLOBAL came
// in git 2.32, and the store needs it to ignore the global config.
var ErrGitMissing = errors.New("checkpoints: git 2.32 or later is not installed")

// takeBudget is the time limit of one take, for all its git calls. Hermes uses 30 s. Tests
// lower it.
var takeBudget = 30 * time.Second

// gitFlags go in front of each git call. They turn off the fsmonitor, the hooks, and the
// global excludes and attributes, so no file of a project can start a program.
var gitFlags = []string{
	"-c", "core.fsmonitor=false",
	"-c", "core.hooksPath=/dev/null",
	"-c", "core.excludesFile=/dev/null",
	"-c", "core.attributesFile=/dev/null",
}

// CheckGit returns ErrGitMissing when bin does not run or prints a version under 2.32.
// An empty bin is "git".
func CheckGit(ctx context.Context, bin string) error {
	if bin == "" {
		bin = "git"
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, bin, "--version")
	cmd.Env = security.ChildEnv(os.Environ(), nil, nil)
	out, err := cmd.Output()
	if err != nil || !gitVersionOK(string(out)) {
		return ErrGitMissing
	}
	return nil
}

// gitVersionOK reports whether the output of "git --version" names 2.32 or later.
func gitVersionOK(out string) bool {
	f := strings.Fields(out)
	if len(f) < 3 || f[0] != "git" || f[1] != "version" {
		return false
	}
	nums := strings.Split(f[2], ".")
	if len(nums) < 2 {
		return false
	}
	major, err := strconv.Atoi(nums[0])
	if err != nil {
		return false
	}
	minor, err := strconv.Atoi(nums[1])
	if err != nil {
		return false
	}
	return major > 2 || (major == 2 && minor >= 32)
}

// gitRunner runs git on the store. BaseEnv returns the child environment of the terminal
// tool; nil uses the process environment with the secret names removed. Budget is the
// deadline of the take; nil means takeBudget from the call.
type gitRunner struct {
	Bin, StoreDir string
	BaseEnv       func() []string
	Budget        *time.Time
}

// environ returns the environment of one git call. It removes each GIT_* entry of the base
// environment, and then sets the store, the work tree, the index, and no global or system
// config. An empty workTree sets no GIT_WORK_TREE.
func (g gitRunner) environ(workTree, index string) []string {
	var base []string
	if g.BaseEnv != nil {
		base = g.BaseEnv()
	} else {
		base = security.ChildEnv(os.Environ(), nil, nil)
	}
	env := make([]string, 0, len(base)+7)
	for _, kv := range base {
		if !strings.HasPrefix(kv, "GIT_") {
			env = append(env, kv)
		}
	}
	env = append(env, "GIT_DIR="+g.StoreDir)
	if workTree != "" {
		env = append(env, "GIT_WORK_TREE="+workTree)
	}
	return append(env,
		"GIT_INDEX_FILE="+index,
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_LITERAL_PATHSPECS=1",
	)
}

// newIndex returns the path of a new index file in a new temp folder next to the store. done
// removes the folder. Two calls never share one index.
func (g gitRunner) newIndex() (path string, done func(), err error) {
	dir, err := os.MkdirTemp(filepath.Dir(g.StoreDir), "index-")
	if err != nil {
		return "", nil, fmt.Errorf("checkpoints: make the index folder: %w", err)
	}
	return filepath.Join(dir, "index"), func() { _ = os.RemoveAll(dir) }, nil
}

// run runs git with gitFlags and args. workTree is the project folder, or "" for a call that
// needs no work tree. index is the index file; "" gives the call its own temp index. stdin is
// the input of the call, for example a NUL list for --pathspec-from-file=-, or nil.
func (g gitRunner) run(ctx context.Context, workTree, index string, stdin []byte, args ...string) ([]byte, error) {
	deadline := time.Now().Add(takeBudget)
	if g.Budget != nil {
		deadline = *g.Budget
	}
	cctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if index == "" {
		p, done, err := g.newIndex()
		if err != nil {
			return nil, err
		}
		defer done()
		index = p
	}
	bin := g.Bin
	if bin == "" {
		bin = "git"
	}
	cmd := exec.CommandContext(cctx, bin, append(slices.Clone(gitFlags), args...)...)
	cmd.Env = g.environ(workTree, index)
	cmd.Dir = workTree
	if workTree == "" {
		cmd.Dir = filepath.Dir(g.StoreDir)
	}
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if cctx.Err() != nil {
		return nil, fmt.Errorf("checkpoints: git %s ran out of time: %w", args[0], cctx.Err())
	}
	if err != nil {
		first, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n")
		return nil, fmt.Errorf("checkpoints: git %s failed: %w: %s", args[0], err, first)
	}
	return stdout.Bytes(), nil
}
