package tools

import "testing"

func TestEmoji(t *testing.T) {
	for name, want := range map[string]string{
		"terminal":                "💻",
		"read_file":               "📖",
		"write_file":              "✍️",
		"patch":                   "🔧",
		"web_search":              "🔍",
		"web_fetch":               "📄",
		"session_search":          "🔍",
		"delegate_task":           "🔀",
		"acp_delegate":            "🤖",
		"execute_code":            "🐍",
		"browser_read":            "📸",
		"browser_take_screenshot": "👁️",
		"todo_list":               "📋",
		"mcp_github_search":       "🔧",
		"":                        "🔧",
	} {
		if got := Emoji(name); got != want {
			t.Errorf("Emoji(%q) = %q, want %q", name, got, want)
		}
	}
	n := 0
	for _, sp := range builtinSpecs {
		if sp.Emoji != "" {
			n++
		}
	}
	if n != 26 {
		t.Fatalf("the spec rows have %d emoji, want the 26 entries of the Telegram table", n)
	}
}
