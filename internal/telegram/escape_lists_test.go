package telegram

import (
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/gateway"
)

// TestEscapeListsMatch checks that gateway.EscapeMarkdown escapes exactly the characters of
// mdEscapes. AGENTS.md asks to keep markdownEscapes and mdEscapes the same.
func TestEscapeListsMatch(t *testing.T) {
	for c := byte(0x21); c <= 0x7E; c++ {
		s := string(rune(c))
		got := gateway.EscapeMarkdown(s)
		inList := strings.IndexByte(mdEscapes, c) >= 0
		switch {
		case inList && got != `\`+s:
			t.Errorf("mdEscapes holds %q, but gateway.EscapeMarkdown gives %q, want %q", s, got, `\`+s)
		case !inList && got != s:
			t.Errorf("gateway.EscapeMarkdown escapes %q (%q), but mdEscapes does not hold it", s, got)
		}
	}
}
