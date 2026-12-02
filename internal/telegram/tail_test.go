package telegram

import (
	"slices"
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/security"
)

// tailSecret is the .env value that the redactor of the tail tests knows.
const tailSecret = "hunter2-correct-horse-battery"

// tailOf runs TailText with a redactor that knows tailSecret.
func tailOf(raw string, mid bool) []string {
	r := security.NewRedactor([]string{tailSecret})
	return TailText([]byte(raw), mid, r.Redact, r.PartialExact)
}

func TestTailText(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		mid  bool
		want []string
	}{
		{"last two lines", "line one\nline two\nline three\n", false, []string{"line two", "line three"}},
		{"a known secret", "token is " + tailSecret + "\ndone\n", false, []string{"token is hunter...tery", "done"}},
		{"a secret cut at the 4 KB start", "ter2-correct-horse-battery rest\nok\nlast\n", true, []string{"ok", "last"}},
		{"a middle start with no line end", "abcdef", true, nil},
		{"a partial secret at the end", "ok\nexport X hunter2-corr", false, []string{"ok", "export X"}},
		{"an open private key", "Generating key\n-----BEGIN " + "OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\nAAAABG5vbmUAAAAEbm9uZQ\n", false, []string{"Generating key"}},
		{"the end of a key that starts before the 4 KB start", "AAAAB3Nza\nb3BlbnNzaC1rZXktdjEAAAAA\n-----END OPENSSH PRIVATE KEY-----\n", true, nil},
		{"the end of a key and a line after it", "AAAAB3Nza\nb3BlbnNzaC1rZXktdjEAAAAA\n-----END RSA PRIVATE KEY-----\nkey saved\n", true, []string{"key saved"}},
		{"ANSI codes", "\x1b[32mok\x1b[0m   internal/gateway\n\x1b]0;title\x07\x1b[1mBOLD\x1b[0m\n", false, []string{"ok   internal/gateway", "BOLD"}},
		{"carriage returns", "Downloading 10%\rDownloading 55%\rDownloading 100%\ndone\r\n", false, []string{"Downloading 100%", "done"}},
		{"invalid UTF-8", "a\xff\xfeb\nc\n", false, []string{"ab", "c"}},
		{"environment values", "DB_HOST=db.internal PORT=5432 ./run\n=== RUN TestX\n", false, []string{"DB_HOST=*** PORT=*** ./run", "=== RUN TestX"}},
		{"empty lines", "a\n\n   \nb\n\n", false, []string{"a", "b"}},
		{"no output", "", false, nil},
	}
	for _, c := range cases {
		if got := tailOf(c.raw, c.mid); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestTailTextCutsRunes(t *testing.T) {
	got := tailOf(strings.Repeat("é", 100)+"\n", false)
	if len(got) != 1 || got[0] != strings.Repeat("é", 80) {
		t.Fatalf("%q", got)
	}
	// A cut inside a multi-byte rune at the end of a running line.
	raw := []byte("first\nnaïve ü")
	if got := TailText(raw[:len(raw)-1], false, nil, nil); !slices.Equal(got, []string{"first", "naïve"}) {
		t.Fatalf("end cut: %q", got)
	}
	// A cut inside a multi-byte rune at the 4 KB start.
	raw = []byte("ü first\nsecond\n")
	if got := TailText(raw[1:], true, nil, nil); !slices.Equal(got, []string{"second"}) {
		t.Fatalf("start cut: %q", got)
	}
}

// TestTailTextRedactsTheWholeText checks that a secret across the line ends is masked: the
// redactor sees the whole text, not one line at a time.
func TestTailTextRedactsTheWholeText(t *testing.T) {
	r := security.NewRedactor(nil)
	raw := "-----BEGIN " + "RSA PRIVATE KEY-----\nMIIEow\n-----END RSA PRIVATE KEY-----\nafter\n"
	got := TailText([]byte(raw), false, r.Redact, r.PartialExact)
	if !slices.Equal(got, []string{"[REDACTED PRIVATE KEY]", "after"}) {
		t.Fatalf("%q", got)
	}
	if strings.Contains(strings.Join(got, "\n"), "MIIEow") {
		t.Fatal("the key body leaked")
	}
}
