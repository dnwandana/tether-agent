package tools

import (
	"fmt"
	"slices"
)

// DraftOnlyHidden returns the sorted names of the built-in tools that a draft-only run hides:
// each row of builtinSpecs whose rule is DraftDeny or DraftUnset.
func DraftOnlyHidden() []string {
	var out []string
	for name, sp := range builtinSpecs {
		if sp.Draft != DraftAllow {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// DraftOnlyAllowed reports whether t can run in a draft-only run. An MCP tool (MCPClassed)
// is not a built-in tool, so the result is true: the approval gate decides for each MCP call
// except a read call. In a draft-only run it also decides for a read tool that takes a URL or
// that only the server hint classes as read. A built-in
// tool needs the rule DraftAllow. A tool with no row is refused.
func DraftOnlyAllowed(t Tool) bool {
	if _, ok := t.(MCPClassed); ok {
		return true
	}
	return builtinSpecs[t.Name()].Draft == DraftAllow
}

// draftOnlyRefusal returns the text for the model when a draft-only run refuses the tool name.
func draftOnlyRefusal(name string) string {
	return fmt.Sprintf("This job is draft-only. It cannot call %s. Put what you need into a draft or into your final response.", name)
}
