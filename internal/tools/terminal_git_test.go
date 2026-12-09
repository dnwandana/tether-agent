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
	req := security.ApprovalRequest{Command: "git add -A", PatternID: "acp:claude-code:a1:execute:git", ACPKind: "execute"}
	if _, err := g.AskPermission(context.Background(), &Env{WorkDir: dir}, req); err != nil {
		t.Fatal(err)
	}
	if len(p.reqs) != 1 || !slices.Equal(p.reqs[0].StagedCredentials, []string{".env"}) || !p.reqs[0].HumanOnly {
		t.Fatalf("%+v", p.reqs)
	}
}

// The staged-credential check runs for each execute request of a coding agent. The kind
// comes from the request, not from the end of the pattern id.
func TestAskPermissionStagedCheckByKind(t *testing.T) {
	dir := gitRepo(t, map[string]string{".env": "A=1\n", "main.go": "package main\n"})
	other := gitRepo(t, map[string]string{"main.go": "package main\n"})
	ask := func(req security.ApprovalRequest) security.ApprovalRequest {
		t.Helper()
		p := &recPrompter{scope: security.ScopeDeny}
		g := GateApprover{Gate: &security.Gate{Mode: "manual"}, Prompter: p}
		if _, err := g.AskPermission(context.Background(), &Env{WorkDir: dir}, req); err != nil {
			t.Fatal(err)
		}
		if len(p.reqs) != 1 {
			t.Fatalf("got %d prompts, want 1", len(p.reqs))
		}
		return p.reqs[0]
	}
	// A real pattern id of the bridge ends with the program. The check covers a broad add only.
	// A named credential file is a rule of Classify, which the bridge applies.
	for _, cmd := range []string{"git add -A", "git add ."} {
		got := ask(security.ApprovalRequest{Command: cmd, PatternID: "acp:codex:s1:execute:git", ACPKind: "execute"})
		if !slices.Equal(got.StagedCredentials, []string{".env"}) || !got.HumanOnly || !got.NoSession ||
			got.PatternID != security.HumanOnlyStageCredential || got.Tool != "acp:codex" {
			t.Errorf("%q: %+v", cmd, got)
		}
	}
	// The folder of the request comes before the folder of the turn.
	got := ask(security.ApprovalRequest{Command: "git add -A", PatternID: "acp:codex:s1:execute:git", ACPKind: "execute", Workdir: other})
	if len(got.StagedCredentials) != 0 || got.StageUnchecked || got.HumanOnly {
		t.Errorf("a repository with no credential file: %+v", got)
	}
	// A request of another kind gets no check.
	got = ask(security.ApprovalRequest{Command: "git add -A", PatternID: "acp:codex:s1:other", ACPKind: "other"})
	if len(got.StagedCredentials) != 0 || got.StageUnchecked {
		t.Errorf("kind other: %+v", got)
	}
	// A command list: the card text "bash -lc git add -A" gives git as the inline code of
	// bash. The check reads the quoted text of the bridge, and the card text does not change.
	got = ask(security.ApprovalRequest{Command: "bash -lc git add -A", ClassifyText: `'bash' '-lc' 'git add -A'`,
		PatternID: "acp:codex:s1:execute:bash", ACPKind: "execute"})
	if !slices.Equal(got.StagedCredentials, []string{".env"}) || !got.HumanOnly || got.Command != "bash -lc git add -A" {
		t.Errorf("command list: %+v", got)
	}
	// The end of the pattern id does not select the check.
	got = ask(security.ApprovalRequest{Command: "git add -A", PatternID: "acp:codex:s1:execute"})
	if len(got.StagedCredentials) != 0 || got.StageUnchecked {
		t.Errorf("no kind: %+v", got)
	}
}
