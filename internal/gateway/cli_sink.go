package gateway

import (
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"

	"github.com/dnwandana/tether-agent/internal/tools"
)

// The ANSI codes of a dim line.
const (
	ansiDim   = "\x1b[2m"
	ansiReset = "\x1b[0m"
)

// CLISink writes the live output of a turn to the terminal. The answer text goes to W as
// it streams. Each tool call and each notice is one dim line. It is safe for concurrent
// use. Call Finish after the turn.
type CLISink struct {
	W io.Writer
	// Line returns the progress line of a tool call. Nil uses tools.ToolLine with the default limit.
	Line func(tool, preview string) string

	mu sync.Mutex
	// midLine is true when the last text that W got does not end with a newline.
	midLine bool
	// lastTodo is the preview of the last todo_list call. Plan reads the kind of the
	// call from it, because the two lists do not tell the kind of the call.
	lastTodo string
}

// Delta writes a part of the answer, without the control characters.
func (s *CLISink) Delta(text string) {
	text = termSafe(text)
	if text == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = io.WriteString(s.W, text)
	s.midLine = !strings.HasSuffix(text, "\n")
}

// ToolStart writes the dim progress line of a tool call.
func (s *CLISink) ToolStart(name, preview string) {
	line := tools.ToolLine("all", name, preview, "", 0)
	if s.Line != nil {
		line = s.Line(name, preview)
	}
	if name == "todo_list" {
		s.mu.Lock()
		s.lastTodo = preview
		s.mu.Unlock()
	}
	s.dimLine(line)
}

// Plan prints the Hermes plan row, so the terminal shows the progress of the task list.
func (s *CLISink) Plan(_, items []tools.TodoItem) {
	s.mu.Lock()
	kind := s.lastTodo
	s.mu.Unlock()
	done, total := tools.TodoSummary(items)
	n := len(items)
	var detail string
	switch {
	case strings.HasPrefix(kind, "reading"):
		detail = "reading tasks"
	case strings.HasPrefix(kind, "updating") && done > 0:
		detail = fmt.Sprintf("update %d/%d ✓", done, total)
	case strings.HasPrefix(kind, "updating"):
		detail = fmt.Sprintf("update %d task(s)", n)
	case done > 0:
		detail = fmt.Sprintf("%d/%d task(s)", done, total)
	default:
		detail = fmt.Sprintf("%d task(s)", n)
	}
	s.dimLine(fmt.Sprintf("┊ 📋 %-9s %s", "plan", detail))
}

// ToolEnd writes nothing. The progress line is enough.
func (s *CLISink) ToolEnd(string, bool) {}

// Boundary ends the line of the streamed text before the tool lines.
func (s *CLISink) Boundary() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.endLine()
}

// Notice writes a status text as a dim line.
func (s *CLISink) Notice(text string) { s.dimLine(text) }

// Notices prints each line of text as a dim line, in one write. A review summary uses it,
// so its lines stay together.
func (s *CLISink) Notices(text string) {
	var b strings.Builder
	for line := range strings.SplitSeq(text, "\n") {
		b.WriteString(ansiDim)
		b.WriteString(termSafe(line))
		b.WriteString(ansiReset)
		b.WriteString("\n")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.endLine()
	_, _ = io.WriteString(s.W, b.String())
}

// Finish ends the last line of the answer.
func (s *CLISink) Finish() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.endLine()
}

func (s *CLISink) dimLine(text string) {
	text = strings.ReplaceAll(termSafe(text), "\n", " ")
	s.mu.Lock()
	defer s.mu.Unlock()
	s.endLine()
	_, _ = io.WriteString(s.W, ansiDim+text+ansiReset+"\n")
}

// reEscape matches an ANSI escape sequence: CSI (ESC [ ... final byte), OSC (ESC ] ... BEL
// or ESC \), or ESC and one character.
var reEscape = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-Z\\-_])`)

// termSafe removes the escape sequences and the control characters from text that the model
// or a tool wrote, except "\n" and "\t". Such text must not move the cursor, clear the
// screen, or change the terminal title. A sequence that a stream splits loses its ESC, so
// the rest shows as plain text.
func termSafe(text string) string {
	if !strings.ContainsFunc(text, isTermControl) {
		return text
	}
	text = reEscape.ReplaceAllString(text, "")
	return strings.Map(func(r rune) rune {
		if isTermControl(r) {
			return -1
		}
		return r
	}, text)
}

// isTermControl reports whether r is a C0 control (not "\n" or "\t"), DEL, or a C1 control.
func isTermControl(r rune) bool {
	return (r < 0x20 && r != '\n' && r != '\t') || (r >= 0x7f && r <= 0x9f)
}

// endLine writes a newline when the cursor is not at the start of a line. The caller holds mu.
func (s *CLISink) endLine() {
	if s.midLine {
		_, _ = io.WriteString(s.W, "\n")
		s.midLine = false
	}
}
