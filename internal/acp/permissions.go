package acp

import (
	"path/filepath"
	"regexp"
	"strings"

	"github.com/dnwandana/tether-agent/internal/security"
)

// compoundMarks hide what a command runs or what it writes, so such a command asks each
// time. "&" also covers "&&", "|" covers "||", and "<" and ">" cover redirects and the
// process substitutions "<(" and ">(".
var compoundMarks = []string{"&", "|", ";", "$(", "`", "<", ">", "\n", "\r"}

// assignRe matches a leading NAME=value word of a command.
var assignRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// plainProgramRe matches a program name with no shell syntax. A quoted, escaped, or
// expanded name, for example "sudo" or $SHELL, does not tell what runs.
var plainProgramRe = regexp.MustCompile(`^[A-Za-z0-9._+-]+$`)

// classifyText returns the command text for the classification. A command list gives each
// item as one quoted shell word, so the reader finds the inner command of a shell.
func classifyText(in permissionInput) string {
	if len(in.CommandWords) == 0 {
		return in.Command
	}
	quoted := make([]string, len(in.CommandWords))
	for i, w := range in.CommandWords {
		quoted[i] = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
	}
	return strings.Join(quoted, " ")
}

// humanOnly reports whether the command of the request is a human-only command.
func humanOnly(in permissionInput, cwd string) bool {
	if in.Command == "" {
		return false
	}
	c := security.Classify(classifyText(in), security.ClassifyOpts{Workdir: cwd, RelativeUnknown: true})
	return c.Stage == security.StageHumanOnly
}

// classifyIn classifies the command of in in the folder of the bridge. The folder of a command
// of a coding agent can differ, so a relative word cannot be resolved. A command list is read
// first in the quoted form, which is the command that runs. Then the card text is read, so a
// rule that the card shows also counts. dangerous is true for each stage except StageSafe, also
// for a command that the gate cannot read in full. pat is the first rule, or the zero Pattern
// for an unread command with no rule. parsed is the reading of the text that decided, with the
// word limit of Classify: the quoted form when it is not safe, else in.Command.
func classifyIn(in permissionInput, cwd string) (pat security.Pattern, dangerous bool, parsed security.Parsed) {
	if in.Command == "" {
		return security.Pattern{}, false, security.Parsed{}
	}
	opts := security.ClassifyOpts{Workdir: cwd, RelativeUnknown: true}
	first := security.Classify(classifyText(in), opts)
	second := first
	if len(in.CommandWords) > 0 {
		if first.Stage != security.StageSafe {
			return firstPattern(first, classifyText(in), opts), true, first.Parsed
		}
		second = security.Classify(in.Command, opts)
	}
	if second.Stage != security.StageSafe {
		return firstPattern(second, in.Command, opts), true, second.Parsed
	}
	return security.Pattern{}, false, second.Parsed
}

// firstPattern returns the first rule of c, or the zero Pattern when c has none. A floor rule
// with no description, for example the sudo guard, takes the description of the first
// dangerous rule of text, so the card keeps its danger note.
func firstPattern(c security.Class, text string, opts security.ClassifyOpts) security.Pattern {
	if len(c.Patterns) == 0 {
		return security.Pattern{}
	}
	p := c.Patterns[0]
	if p.Description == "" && c.Stage == security.StageFloor {
		to := security.TargetOpts{Workdir: opts.Workdir, RelativeUnknown: opts.RelativeUnknown}
		if pats := security.MatchAllDangerousIn(text, c.Parsed, to); len(pats) > 0 {
			p.Description = pats[0].Description
		}
	}
	return p
}

// dangerousIn returns the first dangerous rule of the command of in. See classifyIn.
func dangerousIn(in permissionInput, cwd string) (security.Pattern, bool) {
	pat, dangerous, _ := classifyIn(in, cwd)
	return pat, dangerous
}

// patternID returns the approval pattern id of a permission request. The id has the ACP
// session id, so a new ACP session starts with no "this session" grants. For an execute
// request, the id ends with the base name of the program. noSession is true when the id
// does not tell exactly what runs, so the user must answer each time. This is the case for
// a compound command, a wrapper program of the shared table of security, a program word with a path, and a command that
// starts with NAME=value words. A command that the gate cannot read, and a command with an
// inner command, also set noSession. This includes a command over 512 words, which the gate
// does not read in full, for a request of any kind. A path can point to any file, so "./ls" is not always ls.
// A NAME=value word such as LD_PRELOAD or PATH can change what the program runs. A command
// that matches a dangerous rule also sets noSession, so a grant never covers it. This holds
// for a request of any kind that has such a command, so one "this session" answer to an
// "other" request does not cover a later dangerous command. The dangerous rules read a
// command list as dangerousIn does. The other checks read the card text.
func patternID(agentID, acpSessionID string, in permissionInput, cwd string) (id string, noSession bool) {
	kind, command := in.Kind, in.Command
	if kind == "" {
		kind = "other"
	}
	id = "acp:" + agentID + ":" + acpSessionID + ":" + kind
	switch kind {
	case "switch_mode":
		return id, true
	case "execute":
	default:
		if _, ok := dangerousIn(in, cwd); ok {
			return id, true
		}
		return id, false
	}
	for _, m := range compoundMarks {
		if strings.Contains(command, m) {
			noSession = true
			break
		}
	}
	if _, dangerous, parsed := classifyIn(in, cwd); dangerous || !parsed.Read || len(parsed.Cmds) > 1 {
		noSession = true
	}
	program, indirect := commandProgram(command)
	if program == "" {
		return id, true
	}
	if _, wrapper := security.LookupWrapper(program); indirect || wrapper || !plainProgramRe.MatchString(program) {
		noSession = true
	}
	return id + ":" + program, noSession
}

// commandProgram returns the base name of the program of a command. It skips the leading
// NAME=value words. A compound mark ends the program word, so "a; b" gives "a". It
// returns "" when the command has no program word. indirect is true when NAME=value words
// come before the program word, or when the program word has a "/" before the base name
// is taken.
func commandProgram(command string) (program string, indirect bool) {
	for w := range strings.FieldsSeq(command) {
		if assignRe.MatchString(w) {
			indirect = true
			continue
		}
		for _, m := range compoundMarks {
			if i := strings.Index(w, m); i >= 0 {
				w = w[:i]
			}
		}
		if w == "" {
			return "", indirect
		}
		if strings.Contains(w, "/") {
			indirect = true
		}
		return filepath.Base(w), indirect
	}
	return "", indirect
}

// pathNotes holds the path notes of a request. NoSession is true when a note makes the user
// answer each time.
type pathNotes struct {
	Notes     []string
	NoSession bool
}

// notesFor returns the path notes of a request. With a cwd that is not empty, a path outside
// cwd gets a note. The note shows the path as one clean line, because the agent
// controls the path text. An edit, delete, or move request with no path also gets a note,
// and so does a request with a command that cannot be read.
func notesFor(in permissionInput, paths []string, cwd string) pathNotes {
	var pn pathNotes
	if cwd != "" {
		for _, p := range paths {
			if p != cwd && !strings.HasPrefix(p, cwd+string(filepath.Separator)) {
				pn.Notes = append(pn.Notes, "(outside the work folder: "+security.CleanSummary(p)+")")
			}
		}
	}
	if len(paths) == 0 {
		switch in.Kind {
		case "edit", "delete", "move":
			pn.Notes = append(pn.Notes, "(the request names no path)")
		}
	}
	if in.CommandUnread {
		pn.Notes = append(pn.Notes, "(the command could not be read)")
	}
	pn.NoSession = len(pn.Notes) > 0
	return pn
}

// describe returns the "Flagged:" line of a permission request. It has the verb of the kind,
// the danger note of the command, and the path notes.
func describe(agentID string, in permissionInput, pn pathNotes, cwd string) string {
	var desc strings.Builder
	desc.WriteString(agentID)
	desc.WriteString(" wants to ")
	desc.WriteString(verbFor(in.Kind))
	if in.Command != "" {
		if p, hit := dangerousIn(in, cwd); hit && p.Description != "" {
			desc.WriteString(" (dangerous: ")
			desc.WriteString(p.Description)
			desc.WriteString(")")
		}
	}
	for _, n := range pn.Notes {
		desc.WriteString(" ")
		desc.WriteString(n)
	}
	return desc.String()
}

// buildApproval maps a permission request of the agent to an approval request. allowID and
// rejectID are the ids of the first allow_once and the first reject_once options. ok is
// false when one of them is missing. An allow_always option is never selected, because
// Tether Agent keeps the grants itself.
func buildApproval(agentID, acpSessionID string, in permissionInput, pn pathNotes, cwd string) (req security.ApprovalRequest, allowID, rejectID string, ok bool) {
	for _, o := range in.Options {
		switch o.Kind {
		case "allow_once":
			if allowID == "" {
				allowID = o.ID
			}
		case "reject_once":
			if rejectID == "" {
				rejectID = o.ID
			}
		}
	}
	human := humanOnly(in, cwd)
	if allowID == "" || (rejectID == "" && !human) {
		return security.ApprovalRequest{}, "", "", false
	}
	id, noSession := patternID(agentID, acpSessionID, in, cwd)
	kind := in.Kind
	if kind == "" {
		kind = "other"
	}
	req = security.ApprovalRequest{
		Summary:     security.CleanSummary(in.Title),
		Description: describe(agentID, in, pn, cwd),
		Command:     bodyFor(in),
		PatternID:   id,
		NoAlways:    true,
		NoSession:   noSession || pn.NoSession,
		Workdir:     cwd,
		ACPKind:     kind,
	}
	if len(in.CommandWords) > 0 {
		req.ClassifyText = classifyText(in)
	}
	if human {
		req.HumanOnly, req.NoSession, req.NoAlways = true, true, true
	}
	return req, allowID, rejectID, true
}

// verbFor returns the verb of the "Flagged:" line for an ACP tool kind.
func verbFor(kind string) string {
	switch kind {
	case "execute":
		return "run a command"
	case "edit":
		return "edit a file"
	case "delete":
		return "delete a file"
	case "move":
		return "move a file"
	case "fetch":
		return "fetch a URL"
	case "read":
		return "read files"
	case "search":
		return "search files"
	case "switch_mode":
		return "leave plan mode and start to code"
	default:
		return "use a tool"
	}
}

// bodyFor returns the text of the code block of the approval message. An edit with no diff
// gives the title and then each location.
func bodyFor(in permissionInput) string {
	switch in.Kind {
	case "execute":
		if in.Command != "" {
			return in.Command
		}
	case "edit":
		if len(in.Diffs) > 0 {
			return editBody(in.Diffs)
		}
		if len(in.Locations) > 0 {
			return strings.Join(append([]string{in.Title}, in.Locations...), "\n")
		}
	case "delete", "move", "read", "search":
		if len(in.Locations) > 0 {
			return strings.Join(in.Locations, "\n")
		}
	case "switch_mode":
		if in.Plan != "" {
			return in.Plan
		}
	}
	return in.Title
}

// editBody returns the path and the changed lines of each diff item.
func editBody(diffs []diffItem) string {
	var out []string
	for _, d := range diffs {
		oldL, newL := splitLines(d.OldText), splitLines(d.NewText)
		start := 0
		for start < len(oldL) && start < len(newL) && oldL[start] == newL[start] {
			start++
		}
		endO, endN := len(oldL), len(newL)
		for endO > start && endN > start && oldL[endO-1] == newL[endN-1] {
			endO--
			endN--
		}
		out = append(out, d.Path)
		for _, l := range oldL[start:endO] {
			out = append(out, "- "+l)
		}
		for _, l := range newL[start:endN] {
			out = append(out, "+ "+l)
		}
	}
	return strings.Join(out, "\n")
}

// splitLines splits s on "\n". An empty s has no lines.
func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}
