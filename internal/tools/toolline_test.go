package tools

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestToolLineCut40(t *testing.T) {
	line := ToolLine("all", "terminal", strings.Repeat("é", 100), "{}", 0)
	start := strings.Index(line, `"`)
	preview := strings.Trim(line[start:], `"`)
	if utf8.RuneCountInString(preview) != 40 || !strings.HasSuffix(preview, "...") {
		t.Fatal(line)
	}
	if got := ToolLine("all", "terminal", "ls -la", "{}", 0); got != `💻 terminal: "ls -la"` {
		t.Fatal(got)
	}
	if got := ToolLine("all", "unknown_tool", "", "{}", 0); got != "🔧 unknown_tool..." {
		t.Fatal(got)
	}
	if got := ToolLine("all", "terminal", "a\nb", "{}", 0); strings.Contains(got, "\n") {
		t.Fatal("preview must be one line:", got)
	}
}

func TestToolLineVerbose(t *testing.T) {
	got := ToolLine("verbose", "read_file", "a.txt", `{"path":"a.txt","limit":5}`, 0)
	if got != "📖 read_file(path, limit)\n{\"path\":\"a.txt\",\"limit\":5}" {
		t.Fatal(got)
	}
	if got := ToolLine("verbose", "read_file", "a.txt", "{}", 0); got != `📖 read_file: "a.txt"` {
		t.Fatal(got)
	}
}

func TestToolLineLimit(t *testing.T) {
	line := ToolLine("all", "terminal", strings.Repeat("é", 100), "{}", 10)
	start := strings.Index(line, `"`)
	preview := strings.Trim(line[start:], `"`)
	if utf8.RuneCountInString(preview) != 10 || !strings.HasSuffix(preview, "...") {
		t.Fatal(line)
	}
	for _, limit := range []int{0, -1} {
		if ToolLine("all", "terminal", strings.Repeat("é", 100), "{}", limit) != ToolLine("all", "terminal", strings.Repeat("é", 100), "{}", 40) {
			t.Fatal("a limit of 0 or less keeps 40 characters")
		}
	}
	if got := ToolLine("verbose", "read_file", "a.txt", `{"path":"a.txt"}`, 4); got != "📖 read_file(path)\n{\"path\":\"a.txt\"}" {
		t.Fatal(got)
	}
	// A limit of 3 or less cuts with no "...".
	if got := ToolLine("all", "terminal", "abcdef", "", 3); got != `💻 terminal: "abc"` {
		t.Fatal(got)
	}
}
