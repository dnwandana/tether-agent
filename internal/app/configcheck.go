package app

import (
	"fmt"
	"maps"
	"slices"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// CheckConfig runs the config checks that need other packages: the human-only rule IDs and
// the toolset names. The config package cannot run them. It starts no MCP server and sets
// no global.
func CheckConfig(cfg *config.Config) error {
	if err := security.CheckHumanOnly(cfg.Approvals.HumanOnly); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	mcpServers := slices.Collect(maps.Keys(cfg.MCP.Servers))
	for _, key := range slices.Sorted(maps.Keys(cfg.Toolsets)) {
		for _, name := range cfg.Toolsets[key] {
			if !tools.ValidToolset(name, mcpServers) {
				return fmt.Errorf("config: toolsets.%s: unknown toolset %q", key, name)
			}
		}
	}
	return nil
}
