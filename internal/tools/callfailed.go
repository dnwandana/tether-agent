package tools

// CallFailed reports whether a tool call failed: an error result, or a terminal call whose text
// ends with the note of a failed command (an exit code that is not 0, a timeout, or a kill). The
// tool rows and the audit rows of execute_code use it, so the two rules cannot drift.
func CallFailed(name string, r Result) bool {
	return r.IsError || (name == "terminal" && CommandFailed(r.Text))
}
