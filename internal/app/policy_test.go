package app

import (
	"path/filepath"
	"testing"

	"github.com/dnwandana/tether-agent/internal/security"
)

func TestNewSetsPolicy(t *testing.T) {
	t.Cleanup(security.ResetPolicy)
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t),
		"approvals:\n  human_only: [recursive_delete]\n",
		"exec_secrets:\n  DEPLOY_TOKEN:\n    commands: [\"deploy\"]\n")
	a, err := New(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if !security.IsHumanOnlyRaised("recursive_delete") {
		t.Fatal("the raise list is not set")
	}
	if !security.IsSecretName("DEPLOY_TOKEN", nil) {
		t.Fatal("a bound name is not a secret name")
	}
	cmd := "echo x > " + filepath.Join(dir, "state.db")
	if len(security.MatchAllDangerousParsed(cmd, security.ReadCommand(cmd))) == 0 {
		t.Fatal("a write to state.db does not match a protected path rule")
	}
}

// TestNewMasksBoundEnvSecret pins the order of the build steps: the policy is set before the
// redactor is built. A bound name with no secret mark, that only the process env holds, is
// masked.
func TestNewMasksBoundEnvSecret(t *testing.T) {
	t.Cleanup(security.ResetPolicy)
	const value = "a1b2c3d4e5f6a7b8c9d0e1f2"
	t.Setenv("DEPLOY_HOOK", value)
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t), "exec_secrets:\n  DEPLOY_HOOK:\n    commands: [\"deploy\"]\n")
	a, err := New(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if got := a.Redactor.Redact("hook " + value); got != "hook «DEPLOY_HOOK»" {
		t.Fatalf("got %q", got)
	}
}
