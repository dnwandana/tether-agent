package setup

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dnwandana/tether-agent/internal/acp"
	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/mcp"
	"github.com/dnwandana/tether-agent/internal/security"
)

// checkMCP starts each enabled MCP server and lists its tools. The servers stop again
// before Run returns.
func (d *Doctor) checkMCP(ctx context.Context, cfg *config.Config, dotenv map[string]string) []Check {
	names := make([]string, 0, len(cfg.MCP.Servers))
	for name := range cfg.MCP.Servers {
		names = append(names, name)
	}
	slices.Sort(names)
	var (
		out    []Check
		closes sync.WaitGroup
	)
	for _, name := range names {
		s := cfg.MCP.Servers[name]
		c := Check{Name: "mcp " + name, Status: StatusOK}
		if !s.Enabled {
			c.Detail = "disabled, not checked"
			out = append(out, c)
			continue
		}
		next := fmt.Sprintf("check mcp.servers.%s in config.yaml, or set enabled: false", name)
		cctx, cancel := context.WithTimeout(ctx, time.Duration(cfg.Doctor.CheckTimeoutS)*time.Second)
		cl, err := mcp.Dial(cctx, name, s, os.Environ(), dotenv)
		if err != nil {
			cancel()
			c.Status, c.Detail, c.Next = StatusFail, "cannot start: "+err.Error(), next
			out = append(out, c)
			continue
		}
		defs, err := cl.ListTools(cctx)
		cancel()
		// A stdio server can take a few seconds to stop, so the stops run together.
		closes.Go(func() {
			_ = cl.Close()
		})
		if err != nil {
			c.Status, c.Detail, c.Next = StatusFail, "starts, but cannot list its tools: "+err.Error(), next
		} else {
			c = mcpListCheck(c, name, s, defs)
		}
		out = append(out, c)
	}
	closes.Wait()
	return out
}

// mcpListCheck sets the detail of a server that lists its tools. It adds the count of tools
// that tools.include and tools.exclude hide, and a warning for each filter entry that is wrong.
func mcpListCheck(c Check, name string, s config.MCPServer, defs []mcp.ToolDef) Check {
	c.Detail = fmt.Sprintf("starts and lists %d tools", len(defs))
	if len(s.Tools.Include) == 0 && len(s.Tools.Exclude) == 0 {
		c.Detail += mcpHintDetail(name, s, defs)
		return c
	}
	kept, hidden, warnings := mcp.CheckFilter(s, defs)
	c.Detail += fmt.Sprintf("; %d hidden by tools.include or tools.exclude", hidden)
	for _, w := range warnings {
		c.Detail += "; " + w
	}
	c.Detail += mcpHintDetail(name, s, kept)
	if len(warnings) > 0 {
		c.Status = StatusWarn
		c.Next = fmt.Sprintf("check mcp.servers.%s.tools in config.yaml", name)
	}
	return c
}

// mcpHintDetail returns the part of the detail that names the tools that are read-class only
// from the read-only hint of the server, or "" when the server has no such tool. Each name is
// one line of safe text.
func mcpHintDetail(name string, s config.MCPServer, defs []mcp.ToolDef) string {
	names := mcp.HintTools(name, defs, s.Tools.Class)
	if len(names) == 0 {
		return ""
	}
	verb := "tools are"
	if len(names) == 1 {
		verb = "tool is"
	}
	shown := names
	if len(shown) > 10 {
		shown = shown[:10]
	}
	clean := make([]string, len(shown))
	for i, n := range shown {
		clean[i] = security.CleanSummary(n)
	}
	list := strings.Join(clean, ", ")
	if more := len(names) - len(shown); more > 0 {
		list += fmt.Sprintf(", and %d more", more)
	}
	return fmt.Sprintf("; %d %s read-class only from the hint of the server: %s", len(names), verb, list)
}

// checkACP probes each enabled coding agent and checks acp.workdir_allowlist. The
// adapters stop again before it returns.
func (d *Doctor) checkACP(ctx context.Context, cfg *config.Config, dotenv map[string]string) []Check {
	probe := d.probeACP
	if probe == nil {
		probe = acp.Probe
	}
	var out []Check
	ids := cfg.ACP.EnabledAgents()
	if len(ids) == 0 {
		out = append(out, Check{Name: "acp agents", Status: StatusWarn,
			Detail: "acp.enabled is true, but no agent is enabled",
			Next:   "add an agent to acp.agents, for example claude-code"})
	}
	for _, id := range ids {
		a := cfg.ACP.Agents[id]
		pctx, cancel := context.WithTimeout(ctx, time.Duration(cfg.Doctor.ACPCheckTimeoutS)*time.Second)
		r, err := probe(pctx, id, a, dotenv)
		cancel()
		out = append(out, acpAgentChecks(id, a, r, err)...)
	}

	allow := Check{Name: "acp allowlist", Status: StatusOK}
	if len(cfg.ACP.WorkdirAllowlist) == 0 {
		allow.Status = StatusWarn
		allow.Detail = "acp.workdir_allowlist is empty, so acp_delegate refuses each call"
		allow.Next = "add the folder of your projects to acp.workdir_allowlist"
	} else {
		allow.Detail = strings.Join(cfg.ACP.WorkdirAllowlist, ", ")
	}
	return append(out, allow)
}

// acpAgentChecks returns the checks of one coding agent from its probe result. The rows stop
// at the first failed step that blocks the next steps.
func acpAgentChecks(id string, a config.ACPAgent, r acp.ProbeResult, err error) []Check {
	prefix := "acp " + id + " "
	runByHand := "run the command of acp.agents." + id + " by hand to see its error"
	errText := func() string {
		if err == nil {
			return "unknown error"
		}
		return err.Error()
	}

	if r.Program == "" {
		return []Check{{Name: prefix + "command", Status: StatusFail,
			Detail: "cannot find the program: " + errText(), Next: acpInstallText(id)}}
	}
	out := []Check{{Name: prefix + "command", Status: StatusOK, Detail: r.Program}}

	if len(a.Command) > 0 && !strings.ContainsRune(a.Command[0], '/') && underHome(r.Program) {
		out = append(out, Check{Name: prefix + "path", Status: StatusWarn,
			Detail: r.Program + " comes from the PATH of your shell",
			Next:   "set an absolute command; the tether service does not have your shell PATH"})
	}

	if r.NodeVersion != "" {
		c := Check{Name: prefix + "node", Status: StatusOK, Detail: "node " + r.NodeVersion}
		if nodeMajor(r.NodeVersion) < 22 {
			c.Status = StatusFail
			c.Detail = "node " + r.NodeVersion + " is too old"
			c.Next = "install Node 22 or later"
		}
		out = append(out, c)
	}

	if r.ProtocolVersion == 0 {
		return append(out, Check{Name: prefix + "handshake", Status: StatusFail,
			Detail: "cannot start: " + errText(), Next: runByHand})
	}
	version := r.AgentVersion
	if version == "" {
		version = "unknown"
	}
	hs := Check{Name: prefix + "handshake", Status: StatusOK,
		Detail: fmt.Sprintf("protocol %d, agent version %s", r.ProtocolVersion, version)}
	if a.VersionPin != "" && a.VersionPin != r.AgentVersion {
		hs.Status = StatusWarn
		hs.Detail += " (version_pin " + a.VersionPin + ")"
		hs.Next = "install version " + a.VersionPin + " of the adapter, or change acp.agents." + id + ".version_pin"
	}
	out = append(out, hs)

	sess := Check{Name: prefix + "session", Status: StatusOK}
	switch {
	case r.SessionOK:
		sess.Detail = "session start ok (the login is checked at the first prompt)"
	case r.NotLoggedIn:
		sess.Status, sess.Detail = StatusFail, "not logged in"
		sess.Next = "run claude once as the user that runs tether, and sign in"
	default:
		sess.Status, sess.Detail, sess.Next = StatusFail, "session start failed: "+errText(), runByHand
	}
	return append(out, sess)
}

// acpInstallText returns the next action for an adapter program that is not found.
func acpInstallText(id string) string {
	switch id {
	case "claude-code":
		return "install @agentclientprotocol/claude-agent-acp, or set acp.agents.claude-code.command"
	case "codex":
		return "install codex-acp, or set acp.agents.codex.command"
	}
	return "install the adapter of " + id + ", or set acp.agents." + id + ".command"
}

// underHome reports whether path is in the home folder of the user.
func underHome(path string) bool {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return false
	}
	rel, err := filepath.Rel(home, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../") && !filepath.IsAbs(rel)
}

// nodeMajor returns the major version of a node version text such as "v22.3.0". A text that
// does not parse gives 0, which counts as too old.
func nodeMajor(v string) int {
	major, _, _ := strings.Cut(strings.TrimPrefix(v, "v"), ".")
	n, err := strconv.Atoi(major)
	if err != nil {
		return 0
	}
	return n
}
