package tools

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/dnwandana/tether-agent/internal/security"
)

// gitRepo makes a git repository with the files and returns its folder. It skips the test
// when no git program exists.
func gitRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git program")
	}
	dir := t.TempDir()
	if out, err := exec.Command(git, "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatal(string(out), err)
	}
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// checkRecorder is a Gate that records each check and blocks the command.
type checkRecorder struct {
	NopGate
	checks []CommandCheck
}

func (r *checkRecorder) CheckCommand(_ context.Context, _ *Env, c CommandCheck) error {
	r.checks = append(r.checks, c)
	return &security.BlockedError{Reason: "stop"}
}

func (r *checkRecorder) CheckScript(context.Context, *Env, string, string) error { return nil }

func TestTerminalFillsStagedCredentials(t *testing.T) {
	dir := gitRepo(t, map[string]string{".env": "A=1\n", "main.go": "package main\n"})
	rec := &checkRecorder{}
	env := &Env{WorkDir: dir, Gate: rec}
	args, _ := json.Marshal(map[string]string{"command": "git add -A"})
	_, _ = (&TerminalTool{}).Run(context.Background(), args, env)
	if len(rec.checks) != 1 || !slices.Equal(rec.checks[0].StagedCredentials, []string{".env"}) {
		t.Fatalf("%+v", rec.checks)
	}
	// The coding agent asks to run the same command.
	p := &recPrompter{scope: security.ScopeDeny}
	g := GateApprover{Gate: &security.Gate{Mode: "manual"}, Prompter: p}
	req := security.ApprovalRequest{Command: "git add -A", PatternID: "acp:claude-code:a1:execute"}
	if _, err := g.AskPermission(context.Background(), &Env{WorkDir: dir}, req); err != nil {
		t.Fatal(err)
	}
	if len(p.reqs) != 1 || !slices.Equal(p.reqs[0].StagedCredentials, []string{".env"}) || !p.reqs[0].HumanOnly {
		t.Fatalf("%+v", p.reqs)
	}
}
