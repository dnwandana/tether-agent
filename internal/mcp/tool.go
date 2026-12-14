package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// mcpTool is one tool of an MCP server in the registry. A read call runs with no gate.
// Each other call goes through the approval gate. An owner answer can replace the arguments with a
// redacted copy. apply sets class
// (the final class) and hash (the ConfigHash of the server entry). In a draft-only run, a read
// tool that takes a URL and a read tool that only the server hint classes as read go to the gate.
type mcpTool struct {
	m                  *Manager
	server, tool, name string
	def                ToolDef
	parallel           bool
	class              Class
	hash               string
	urlRead            bool
	hintRead           bool
}

func (t *mcpTool) Name() string       { return t.name }
func (t *mcpTool) Toolset() string    { return tools.MCPPrefix + t.server }
func (t *mcpTool) ParallelSafe() bool { return t.parallel && t.class == ClassRead }

// MCPClass returns the final class of the tool.
func (t *mcpTool) MCPClass() string { return string(t.class) }

// hasURLParam reports whether the top level of an input schema has a property with the name
// url, urls, uri, link, or href, in any case. A schema that is not a JSON object gives false.
func hasURLParam(schema json.RawMessage) bool {
	var s struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if json.Unmarshal(schema, &s) != nil {
		return false
	}
	for name := range s.Properties {
		switch strings.ToLower(name) {
		case "url", "urls", "uri", "link", "href":
			return true
		}
	}
	return false
}

// firstSentence returns the first line of s, cut after the first ". ".
func firstSentence(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if i := strings.Index(s, ". "); i >= 0 {
		s = s[:i+1]
	}
	return strings.TrimSpace(s)
}

func (t *mcpTool) Schema() provider.ToolSchema {
	params := t.def.InputSchema
	if len(params) == 0 || string(params) == "null" || string(params) == "{}" {
		params = json.RawMessage(`{"type":"object"}`)
	}
	return provider.ToolSchema{Name: t.name, Description: t.def.Description, Parameters: params}
}

func (t *mcpTool) Run(ctx context.Context, args json.RawMessage, env *tools.Env) (string, error) {
	if t.class != ClassRead || ((t.urlRead || t.hintRead) && env != nil && env.DraftOnly) {
		if env == nil || env.Gate == nil {
			return "", fmt.Errorf("%w: approval gate missing: the MCP call %s cannot run without a gate", tools.ErrToolError, t.name)
		}
		call := security.MCPCall{Server: t.server, Tool: t.tool, Class: string(t.class), ConfigHash: t.hash,
			Summary: firstSentence(t.def.Description), Args: args, URLRead: t.urlRead, HintRead: t.hintRead}
		sendArgs, err := tools.GateOf(env).CheckMCP(ctx, env, call)
		if err != nil {
			return "", fmt.Errorf("%w: %s", tools.ErrToolError, err.Error())
		}
		if sendArgs != nil {
			args = sendArgs
		}
	}
	out, err := t.m.call(ctx, t.server, t.tool, t.class, args)
	var remote *tools.RemoteError
	if err != nil && !errors.Is(err, tools.ErrToolError) && !errors.As(err, &remote) {
		// The client error text is for the model, and it has no credentials.
		err = fmt.Errorf("%w: %s", tools.ErrToolError, err.Error())
	}
	return out, err
}
