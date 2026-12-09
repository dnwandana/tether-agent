package gateway

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/dnwandana/tether-agent/internal/mcp"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// ReloadMCPCommand returns the /reload-mcp command for the MCP manager m. The app
// registers it with Register after it makes the manager. A nil m replies that no MCP
// server is configured. The command is slow in all forms, and /stop does not cancel it.
func ReloadMCPCommand(m *mcp.Manager) Command {
	return Command{
		Name: "reload-mcp",
		Help: "Reload the MCP servers and their tool lists. The next request has no prompt cache",
		Slow: func(string) bool { return true },
		Run: func(ctx context.Context, c *CommandCtx, _ string) error {
			// /stop does not cancel the reload. The old servers already stopped, and a
			// cancelled relist leaves no MCP tools. For the same reason, /now and a stop of
			// the gateway do not end it: the key stays busy, and Gateway.Wait waits, until the
			// connect timeouts of the servers end.
			ctx = context.WithoutCancel(ctx)
			if m == nil {
				c.send(Reply{Text: "🔌 **No MCP servers**\nAdd a server under `mcp.servers` in config.yaml."})
				return nil
			}
			var reg *tools.Registry
			if c.Deps.Agent != nil {
				reg = c.Deps.Agent.Tools
			}
			if reg == nil {
				reg = tools.NewRegistry()
			}
			res, err := m.ReloadReport(ctx, reg)
			c.send(Reply{Text: reloadMCPReply(res, err)})
			return nil
		},
	}
}

// reloadMCPReply returns the reply to /reload-mcp. The parts of the report follow Hermes
// gateway.reload_mcp.
func reloadMCPReply(res mcp.ReloadResult, err error) string {
	if errors.Is(err, mcp.ErrServerList) {
		return fmt.Sprintf("⚠️ **MCP reload failed**\n%s\nThe MCP tools did not change.", EscapeMarkdown(err.Error()))
	}
	lines := []string{"🔌 **MCP servers reloaded**"}
	for _, l := range []struct {
		label string
		names []string
	}{{"Reloaded", res.Reloaded}, {"Added", res.Added}, {"Removed", res.Removed}} {
		if len(l.names) > 0 {
			lines = append(lines, "• "+l.label+": "+escapeNames(l.names))
		}
	}
	if res.Servers == 0 {
		lines = append(lines, "No MCP servers are enabled.")
	} else {
		lines = append(lines, fmt.Sprintf("%s from %s.", plural(res.Tools, "tool"), plural(res.Servers, "server")))
	}
	if len(res.Skipped) > 0 {
		lines = append(lines, "• Not added, because another tool has the same name: "+escapeNames(res.Skipped))
	}
	for _, name := range slices.Sorted(maps.Keys(res.Hidden)) {
		lines = append(lines, fmt.Sprintf("• %s: %s hidden by tools.include or tools.exclude", EscapeMarkdown(name), plural(res.Hidden[name], "tool")))
	}
	for _, name := range slices.Sorted(maps.Keys(res.HintTools)) {
		if len(res.HintTools[name]) > 0 {
			lines = append(lines, hintToolsLine(name, res.HintTools[name]))
		}
	}
	for _, w := range res.Warnings {
		lines = append(lines, "⚠️ "+EscapeMarkdown(w))
	}
	if err != nil {
		lines = append(lines, "⚠️ Some servers did not reload. They keep their last tool lists: "+EscapeMarkdown(err.Error()))
	}
	lines = append(lines, "_The changes apply from your next message. That message does not use the prompt cache._")
	return strings.Join(lines, "\n")
}

// maxHintNames is the most tool names that the hint line of a server shows.
const maxHintNames = 10

// hintToolsLine returns the line of /reload-mcp for the tools of a server that are read-class
// only from the read-only hint of the server. It shows at most maxHintNames names.
func hintToolsLine(server string, names []string) string {
	verb := "tools are"
	if len(names) == 1 {
		verb = "tool is"
	}
	shown := names
	if len(shown) > maxHintNames {
		shown = shown[:maxHintNames]
	}
	esc := make([]string, len(shown))
	for i, n := range shown {
		esc[i] = EscapeMarkdown(n)
	}
	list := strings.Join(esc, ", ")
	if more := len(names) - len(shown); more > 0 {
		list += fmt.Sprintf(", and %d more", more)
	}
	return fmt.Sprintf("• %s: %d %s read-class only from the hint of the server: %s", EscapeMarkdown(server), len(names), verb, list)
}

// escapeNames returns the names as a comma list. The Markdown markers in a name show
// literally.
func escapeNames(names []string) string {
	return EscapeMarkdown(strings.Join(names, ", "))
}

// plural returns "1 {word}" or "{n} {word}s".
func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}
