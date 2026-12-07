package agent

import (
	_ "embed"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dnwandana/tether-agent/internal/skills"
)

//go:embed base_prompt.md
var basePrompt string

// skillDescMax is the maximum number of characters of a skill description in the index.
const skillDescMax = 1024

// promptTimeFormat is the time format of the CONTEXT section.
const promptTimeFormat = "2006-01-02 15:04 -07"

// contextHeader starts the CONTEXT section in the joined system prompt. The CONTEXT
// section is always the last part, so its last match marks the end of the stable part.
const contextHeader = "\n\n## CONTEXT\n"

// systemStable returns the length of the stable part of system: the bytes before the
// last CONTEXT section. A prompt with no CONTEXT section gives 0.
func systemStable(system string) int {
	if i := strings.LastIndex(system, contextHeader); i > 0 {
		return i
	}
	return 0
}

// promptTopicsMax is the maximum number of note topics in the MEMORY TOPICS section.
const promptTopicsMax = 40

// PromptInput holds the parts of a system prompt.
type PromptInput struct {
	Base string
	// Rules holds the entries of rules.md, the standing rules of the owner.
	Rules           string
	Memory, Profile string
	SkillsIndex     []SkillLine
	ToolNotes       []string
	// NoteTopics holds the topics of the memory notes, in the order of the prompt.
	NoteTopics []string
	// MaxTopics is the maximum number of topics in the MEMORY TOPICS section. 0 or less uses
	// promptTopicsMax.
	MaxTopics int
	// Now is the time that CONTEXT shows: the session start, or the time of the latest
	// compaction when Compacted is true.
	Now time.Time
	// Compacted is true when Now is the time of the latest compaction.
	Compacted bool
	// TZ is the name of the time zone, for example "Asia/Jakarta". It can be empty.
	TZ, WorkDir, Channel string
	// ChatInfo describes the chat, for example the chat type and the topic on Telegram.
	ChatInfo string
}

// SkillLine is one line of the skills index.
type SkillLine struct {
	Name, Description string
}

// SkillLines converts the skills index of the loader to the lines of the SKILLS section.
func SkillLines(index []skills.IndexLine) []SkillLine {
	out := make([]SkillLine, len(index))
	for i, l := range index {
		out[i] = SkillLine{Name: l.Name, Description: l.Description}
	}
	return out
}

// BasePrompt returns the embedded base prompt.
func BasePrompt() string { return basePrompt }

// BuildSystemPrompt returns the system prompt. The parts are in this order: base, OWNER RULES, MEMORY,
// USER PROFILE, MEMORY TOPICS, SKILLS, TOOL NOTES, and CONTEXT. A part with no content has no header. The
// output depends only on in, because the prompt cache of the provider needs the same bytes
// for the same input.
func BuildSystemPrompt(in PromptInput) string {
	var parts []string
	if s := strings.TrimSpace(in.Base); s != "" {
		parts = append(parts, s)
	}
	if s := strings.TrimSpace(in.Rules); s != "" {
		parts = append(parts, "## OWNER RULES\n"+s)
	}
	if s := strings.TrimSpace(in.Memory); s != "" {
		parts = append(parts, "## MEMORY\n"+s)
	}
	if s := strings.TrimSpace(in.Profile); s != "" {
		parts = append(parts, "## USER PROFILE\n"+s)
	}
	if len(in.NoteTopics) > 0 {
		maxTopics := in.MaxTopics
		if maxTopics <= 0 {
			maxTopics = promptTopicsMax
		}
		parts = append(parts, "## MEMORY TOPICS\nNotes: "+joinTopics(in.NoteTopics, maxTopics)+
			"\nFind facts with memory action search. Open a note with memory action read.")
	}
	if len(in.SkillsIndex) > 0 {
		var b strings.Builder
		b.WriteString("## SKILLS")
		for _, sk := range in.SkillsIndex {
			b.WriteString("\n- ")
			b.WriteString(oneLine(sk.Name))
			b.WriteString(": ")
			b.WriteString(capRunes(oneLine(sk.Description), skillDescMax))
		}
		parts = append(parts, b.String())
	}
	if len(in.ToolNotes) > 0 {
		var b strings.Builder
		b.WriteString("## TOOL NOTES")
		for _, n := range in.ToolNotes {
			b.WriteString("\n- ")
			b.WriteString(n)
		}
		parts = append(parts, b.String())
	}
	parts = append(parts, contextSection(in))
	return strings.Join(parts, "\n\n")
}

// joinTopics joins the first max names with ", ". With more names, the text ends with
// ", and <n> more". It does not change names.
func joinTopics(names []string, max int) string {
	if len(names) <= max {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:max], ", ") + ", and " + strconv.Itoa(len(names)-max) + " more"
}

// contextSection returns the CONTEXT section: the session start or the last compaction
// time, the time zone, the working directory, the channel, and the chat.
func contextSection(in PromptInput) string {
	var b strings.Builder
	b.WriteString(strings.TrimPrefix(contextHeader, "\n\n"))
	if in.Compacted {
		b.WriteString("- Last compaction: ")
	} else {
		b.WriteString("- Session start: ")
	}
	b.WriteString(in.Now.Format(promptTimeFormat))
	if in.TZ != "" {
		b.WriteString("\n- Time zone: ")
		b.WriteString(in.TZ)
	}
	if in.WorkDir != "" {
		b.WriteString("\n- Working directory: ")
		b.WriteString(in.WorkDir)
	}
	if in.Channel != "" {
		b.WriteString("\n- Channel: ")
		b.WriteString(in.Channel)
	}
	if in.ChatInfo != "" {
		b.WriteString("\n- Chat: ")
		b.WriteString(in.ChatInfo)
	}
	return b.String()
}

// The tool notes of DefaultToolNotes.
const (
	noteCurl    = "To call an API, use curl through the terminal tool: curl -sS -w '\\n%{http_code}' ...; put JSON bodies in a file and use --data @file."
	notePDF     = "For a PDF, download it with curl and convert it with pdftotext."
	noteBrowser = "If web_search or web_fetch fails, use the browser tools."
	noteTodo    = "Track multi-step work with todo_list."
	noteCode    = "Use execute_code when 3 or more related tool calls need logic between them: a loop, a filter of large output, or independent calls that can run in parallel. Use a direct call for one call, for a result that you must read in full, and for anything that needs the user. Print only the fields that you need."
)

// DefaultToolNotes returns the tool notes for the visible tools, in a fixed order.
func DefaultToolNotes(visible map[string]bool) []string {
	var out []string
	if visible["terminal"] {
		out = append(out, noteCurl)
	}
	if visible["web_fetch"] {
		out = append(out, notePDF)
	}
	if visible["browser_navigate"] {
		out = append(out, noteBrowser)
	}
	if visible["todo_list"] {
		out = append(out, noteTodo)
	}
	if visible["execute_code"] {
		out = append(out, noteCode)
	}
	return out
}

// secretNotesMax is the most bound names in the TOOL NOTES entry.
const secretNotesMax = 40

// noteSecrets is the first line of the bound-secrets entry of TOOL NOTES.
const noteSecrets = "Bound secrets: the owner bound these secrets to commands. " +
	"A matching terminal command gets the value in its environment. You never see a value. " +
	"Write \"$NAME\" on the command line only when the program needs it there. " +
	"When a value is missing, ask the owner with request_secret."

// SecretNotes returns the TOOL NOTES entry for the bound secrets: the first line, then one line
// for each name in sorted order with its commands. It shows at most 40 names. An empty map gives "".
func SecretNotes(bound map[string][]string) string {
	if len(bound) == 0 {
		return ""
	}
	names := make([]string, 0, len(bound))
	for n := range bound {
		names = append(names, n)
	}
	sort.Strings(names)
	var b strings.Builder
	b.WriteString(noteSecrets)
	for i, n := range names {
		if i == secretNotesMax {
			fmt.Fprintf(&b, "\n  · and %d more", len(names)-secretNotesMax)
			break
		}
		fmt.Fprintf(&b, "\n  · %s: %s", n, strings.Join(bound[n], ", "))
	}
	return b.String()
}

// oneLine joins the lines and the runs of white space of s into single spaces.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// capRunes cuts s to n runes.
func capRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
