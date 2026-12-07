package app

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/mcp"
	"github.com/dnwandana/tether-agent/internal/security"
)

func TestCheckConfig(t *testing.T) {
	cfg := config.Default()
	if err := CheckConfig(&cfg); err != nil {
		t.Fatal(err)
	}
	cfg.MCP.Servers = map[string]config.MCPServer{"gh": config.DefaultMCPServer()}
	cfg.Toolsets = map[string][]string{"member": {"web", "mcp_gh"}}
	if err := CheckConfig(&cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Toolsets["telegram"] = []string{"all", "nope"}
	if err := CheckConfig(&cfg); err == nil || err.Error() != `config: toolsets.telegram: unknown toolset "nope"` {
		t.Fatal(err)
	}
	cfg.Toolsets = nil
	cfg.Approvals.HumanOnly = []string{"no_such_rule"}
	if err := CheckConfig(&cfg); err == nil || !strings.HasPrefix(err.Error(), "config: approvals.human_only: ") {
		t.Fatal(err)
	}
	if security.IsHumanOnlyRaised("no_such_rule") {
		t.Fatal("CheckConfig must set no global")
	}
}

// /reload-mcp with a bad toolset name refuses the reload and keeps the old servers.
func TestReloadMCPRefusesABadConfig(t *testing.T) {
	a := newApp(t)
	before := slices.Sorted(maps.Keys(a.MCP.Servers))
	writeConfig(t, a.DataDir, fakeProviderURL(t), "toolsets:\n  member: [web, nope]\n")
	_, err := a.MCP.ReloadReport(ctx, a.Registry)
	if !errors.Is(err, mcp.ErrServerList) || !strings.Contains(err.Error(), `toolsets.member: unknown toolset "nope"`) {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(a.MCP.Servers)); !slices.Equal(got, before) {
		t.Fatalf("servers %v, want %v", got, before)
	}
}
