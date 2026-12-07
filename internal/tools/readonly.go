package tools

import (
	"encoding/json"
	"fmt"
	"slices"
)

// ReadOnlyCaller is an optional interface of a tool with read and write actions. It reports
// whether the call args only read. It decodes args with the same struct as Run.
type ReadOnlyCaller interface {
	ReadOnlyCall(args json.RawMessage) bool
}

// MCPClassed is an optional interface of an MCP tool. It returns the class of the tool: read,
// write, send, or human-only.
type MCPClassed interface {
	MCPClass() string
}

// ReadOnlyDenied returns the sorted names of the whole tools that read-only mode hides.
func ReadOnlyDenied() []string {
	var out []string
	for name, sp := range builtinSpecs {
		if sp.ReadOnly == ReadOnlyDeny {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// ReadOnlyAllowed reports whether the call of t with args may run in read-only mode. A tool
// with no row, or with an unset rule, is refused.
func ReadOnlyAllowed(t Tool, args json.RawMessage) bool {
	if m, ok := t.(MCPClassed); ok {
		return m.MCPClass() == "read"
	}
	switch builtinSpecs[t.Name()].ReadOnly {
	case ReadOnlyAllow:
		return true
	case ReadOnlyPerCall:
		c, ok := t.(ReadOnlyCaller)
		return ok && c.ReadOnlyCall(args)
	}
	return false
}

// readOnlyRefusal returns the text for the model when read-only mode refuses a call.
func readOnlyRefusal(t Tool, args json.RawMessage) string {
	part := ""
	if m, ok := t.(MCPClassed); ok {
		part = m.MCPClass()
	} else if builtinSpecs[t.Name()].ReadOnly == ReadOnlyPerCall {
		// This decode is only for the text. It never decides the call.
		var a struct {
			Action string `json:"action"`
		}
		_ = json.Unmarshal(args, &a)
		part = a.Action
	}
	if part != "" {
		part = " (" + part + ")"
	}
	return fmt.Sprintf("This topic is read-only. The tool %s%s cannot run here. Tell the owner, who can send /mode guarded.", t.Name(), part)
}

// ReadOnlyHidden returns the tools that a read-only turn hides: the denied built-in tools and
// each MCP tool whose class is not read.
func (r *Registry) ReadOnlyHidden() []string {
	out := ReadOnlyDenied()
	if r == nil {
		return out
	}
	for _, t := range r.All() {
		if mc, ok := t.(MCPClassed); ok && mc.MCPClass() != "read" {
			out = append(out, t.Name())
		}
	}
	return out
}
