package issues

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/security"
)

func TestNormalize(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		// Paths: an absolute path with two parts or more, and a path in the home folder.
		{"open /home/u/proj/main.go: no such file", "open <path>: no such file"},
		{"stat ~/notes/todo.md failed", "stat <path> failed"},
		{"cd /tmp failed", "cd /tmp failed"},
		{"read /a/b.go:12:3 here", "read <path>:<n>:<n> here"},
		{"relative ./internal/x/y.go stays", "relative ./internal/x/y.go stays"},
		// Numbers.
		{"exit code 137 after 2.5 s", "exit code <n> after <n> s"},
		{"--- FAIL: TestParse (0.12s)", "--- FAIL: TestParse (<n>s)"},
		{"[exit code: 1]", "[exit code: <n>]"},
		{"sha256 and go1.26 and x86_64 stay", "sha256 and go1.26 and x86_64 stay"},
		{"pid 12345678 gone", "pid <n> gone"},
		// Ids: hex with a letter and a digit, 8 characters or more, and UUIDs.
		{"object a3f9e1c2d4b5 not found", "object <id> not found"},
		{"session 123e4567-e89b-12d3-a456-426614174000 gone", "session <id> gone"},
		{"short abc123 stays", "short abc123 stays"},
		// Quoted strings.
		{`old_string "foo bar" not found`, "old_string <s> not found"},
		{"unknown flag '--x'", "unknown flag <s>"},
		{"no command `make lint`", "no command <s>"},
		{`file "/home/u/a b.txt" is locked`, "file <s> is locked"},
		// White space.
		{"  a \t  b  ", "a b"},
	} {
		if got := Normalize(c.in); got != c.want {
			t.Errorf("Normalize(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestSignature(t *testing.T) {
	sum := sha256.Sum256([]byte("exit code <n>: go test <path>"))
	want := "terminal:" + hex.EncodeToString(sum[:])
	if got := Signature("terminal", "exit code 1: go test /home/u/p/x\nmore output"); got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	// Only the first line counts, and the leading blank lines do not.
	if Signature("terminal", "\n  exit code 2: go test /srv/q/y\nother") != want {
		t.Fatal("the same first line after the normalizer must give the same signature")
	}
	if Signature("patch", "exit code 1: go test /home/u/p/x") == want {
		t.Fatal("another tool must give another signature")
	}
	// The cut at 200 runes comes before the normalizer.
	long := strings.Repeat("é", 200)
	if Signature("x", long+" 1") != Signature("x", long+" 2 more") {
		t.Fatal("the text after 200 runes must not count")
	}
	if got := headLine("\n\n  first line  \nsecond"); got != "first line" {
		t.Fatalf("%q", got)
	}
	if got := headLine(strings.Repeat("a", 250)); got != strings.Repeat("a", 200) {
		t.Fatal(len(got))
	}
}

// An outside tool error is saved in the block of security.WrapUntrusted. The text in the block
// gives the signature and the shown line, not the tag line. The test uses the real wrapper, so
// it fails when the copy of the format in this package is old.
func TestSignatureUnwrapsUntrusted(t *testing.T) {
	const tool = "mcp_github_create_issue"
	a := "MCP error -32603: repository owner/alpha not found\nmore detail"
	b := "MCP error -32602: invalid params: title must not be empty"
	wa := security.WrapUntrusted(tool, a) + "\n\n[note from the agent]"
	wb := security.WrapUntrusted(tool, b)
	if wa == a || wb == b {
		t.Fatal("the test texts must be long enough to get the block")
	}
	if Signature(tool, wa) == Signature(tool, wb) {
		t.Fatal("two different wrapped errors of one tool must give two signatures")
	}
	if Signature(tool, wa) != Signature(tool, a) || Signature(tool, wb) != Signature(tool, b) {
		t.Fatal("a wrapped error must give the signature of its text")
	}
	if got := headLine(wa); got != "MCP error -32603: repository owner/alpha not found" {
		t.Fatalf("%q", got)
	}
	if got := headLine(wb); got != b {
		t.Fatalf("%q", got)
	}
	// A text that only starts like the block stays as it is.
	if got := headLine(`<untrusted_tool_result source="x">` + "\nother text"); got != `<untrusted_tool_result source="x">` {
		t.Fatalf("%q", got)
	}
}
