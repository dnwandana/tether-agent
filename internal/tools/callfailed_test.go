package tools

import "testing"

func TestCallFailed(t *testing.T) {
	for _, c := range []struct {
		name, tool string
		r          Result
		want       bool
	}{
		{"error result", "web_fetch", Result{Text: "boom", IsError: true}, true},
		{"terminal error result", "terminal", Result{Text: "BLOCKED: no", IsError: true}, true},
		{"terminal exit code", "terminal", Result{Text: "boom\n[exit code: 2]"}, true},
		{"terminal timeout", "terminal", Result{Text: "x\n[timed out after 120s]"}, true},
		{"terminal kill", "terminal", Result{Text: "x\n[killed by signal killed]"}, true},
		{"terminal success", "terminal", Result{Text: "ok\n"}, false},
		{"exit code text of another tool", "read_file", Result{Text: "boom\n[exit code: 2]"}, false},
		{"success", "web_search", Result{Text: "ok"}, false},
	} {
		if got := CallFailed(c.tool, c.r); got != c.want {
			t.Errorf("%s: CallFailed = %v, want %v", c.name, got, c.want)
		}
	}
}
