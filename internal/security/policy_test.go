package security

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestPolicyCompilesAllFields(t *testing.T) {
	t.Cleanup(ResetPolicy)
	home, _ := os.UserHomeDir()
	SetPolicy(Policy{
		HumanOnly:      []string{"recursive_delete", "mcp:files.write"},
		ProtectedPaths: []string{filepath.Join(home, ".tether") + "/"},
		BoundSecrets:   []string{"Deploy_Token"},
	})
	if !IsHumanOnlyRaised("recursive_delete") || !IsHumanOnlyMCP("files", "write") {
		t.Fatal("the raise list is not set")
	}
	cmd := "echo x > ~/.tether/config.yaml"
	if pats := MatchAllDangerousParsed(cmd, ReadCommand(cmd)); len(pats) == 0 {
		t.Fatal("the protected path rule does not match")
	}
}

func TestUpdatePolicyKeepsOtherFields(t *testing.T) {
	t.Cleanup(ResetPolicy)
	SetPolicy(Policy{HumanOnly: []string{"recursive_delete"}, ProtectedPaths: []string{"/srv/data/"}})
	UpdatePolicy(func(p *Policy) { p.BoundSecrets = []string{"X_KEY"} })
	if !IsHumanOnlyRaised("recursive_delete") {
		t.Fatal("UpdatePolicy cleared HumanOnly")
	}
	cmd := "rm /srv/data/a"
	if pats := MatchAllDangerousParsed(cmd, ReadCommand(cmd)); len(pats) == 0 {
		t.Fatal("UpdatePolicy cleared ProtectedPaths")
	}
	// The old setters change only their own field during the transition.
	ResetPolicy()
	if pats := MatchAllDangerousParsed(cmd, ReadCommand(cmd)); len(pats) == 0 {
		t.Fatal("UpdatePolicy of HumanOnly cleared ProtectedPaths")
	}
}

func TestResetPolicy(t *testing.T) {
	SetPolicy(Policy{HumanOnly: []string{"recursive_delete"}})
	ResetPolicy()
	if IsHumanOnlyRaised("recursive_delete") {
		t.Fatal("ResetPolicy kept HumanOnly")
	}
}

func TestPolicyBoundSecrets(t *testing.T) {
	t.Cleanup(ResetPolicy)
	SetPolicy(Policy{BoundSecrets: []string{"Deploy_Token"}})
	if !IsSecretName("DEPLOY_TOKEN", nil) {
		t.Fatal("a bound name is not a secret name")
	}
	if got := BoundSecretNames(); !slices.Equal(got, []string{"Deploy_Token"}) {
		t.Fatalf("BoundSecretNames() = %v", got)
	}
	ResetPolicy()
	if BoundSecretNames() != nil {
		t.Fatal("ResetPolicy kept the bound names")
	}
}
