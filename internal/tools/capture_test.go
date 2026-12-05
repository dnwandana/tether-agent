package tools

import (
	"strings"
	"testing"
)

func TestCaptureText(t *testing.T) {
	filled := func(max int, s string) *capBuffer {
		c := newCapBuffer(max)
		_, _ = c.Write([]byte(s))
		return c
	}
	dropped := filled(16, strings.Repeat("x", 40)) // a head of 8, a ring of 8, 24 bytes dropped
	cases := []struct {
		name  string
		buf   *capBuffer
		notes []string
		want  string
	}{
		{"empty", filled(0, ""), nil, "[no output]"},
		{"empty with a note", filled(0, ""), []string{"[exit code: 1]"}, "[exit code: 1]"},
		{"output", filled(0, "hello"), nil, "hello"},
		{"output and a note", filled(0, "hello"), []string{"[exit code: 2]"}, "hello\n[exit code: 2]"},
		{"newline before the note", filled(0, "hello\n"), []string{"[exit code: 2]"}, "hello\n[exit code: 2]"},
		{"two notes", filled(0, "out"), []string{"[timed out after 5s]", "[x]"}, "out\n[timed out after 5s]\n[x]"},
		{"dropped bytes", dropped, []string{"[exit code: 1]"}, dropped.String() + "\n[exit code: 1]"},
	}
	for _, c := range cases {
		if got := captureText(c.buf, c.notes...); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
