package security

import (
	"context"
	"slices"
	"strings"
)

// AutoChecker decides one check case of an auto chat. ok is false when the model gave no
// usable answer. cause then names the class: "timeout", "provider error", or "bad answer".
type AutoChecker interface {
	Check(ctx context.Context, in AutoInput) (allow bool, reason string, ok bool, cause string)
}

// AutoInput holds the facts of one check case.
type AutoInput struct {
	RootSessionID string   // for the usage record
	OwnerWords    []string // oldest first
	Blocked       []string // the earlier blocked actions of this root session, text of the gate
	ChildGoal     string   // empty for a chat session
	Workdir       string   // for a script, a text that describes its scratch folder
	Tool          string   // terminal or execute_code
	Command       string
	Rules         []string // the description of each matched rule
	Outside       []string // the outside sources of the run that the gate counts; empty for a run with none
}

// AutoBlock is one block of auto mode, for the notice to the owner. Req holds the scope, the
// session key, and the subagent label. Preview is the redacted preview of the command. Last
// is true for the last notice before the gate stops the notices of the root session.
type AutoBlock struct {
	Req             ApprovalRequest
	Reason, Preview string
	Last            bool
}

// BlockNoticer is an optional interface of a Prompter. It shows one block of auto mode.
type BlockNoticer interface {
	NoticeBlock(ctx context.Context, n AutoBlock)
}

// inlineRule is the rule of inline code that no rule matches, for example "python3 -u -c".
// Check uses it in an auto chat after outside content. It has the ID of the rule for the
// common form, so the check model and the log see one name.
var inlineRule = func() Pattern {
	i := slices.IndexFunc(DangerousPatterns, func(p Pattern) bool { return p.ID == "script_execution_via_e_c_flag" })
	return DangerousPatterns[i]
}()

// runsInline reports whether a part of p runs code that is not in a file: the inline code of
// an interpreter, or the standard input of a shell or of an interpreter.
func runsInline(p Parsed) bool {
	return slices.ContainsFunc(p.Cmds, func(c SimpleCmd) bool {
		if len(c.Argv) == 0 || c.Data {
			return false
		}
		if _, ok := hasInlineCode(c); ok {
			return true
		}
		name, args := progBase(c), c.Argv[1:]
		if slices.ContainsFunc(args, func(a string) bool { return slices.Contains([]string{"--version", "-V", "-v", "--help", "-h"}, a) }) {
			return false
		}
		switch {
		case name == "source" || name == ".":
			return len(args) > 0 && stdinFile(args[0])
		case chatShells[name]:
			return !shellScript(args)
		case inlineInterpreters[name] || pythonName.MatchString(name):
			i := slices.IndexFunc(args, func(a string) bool { return !strings.HasPrefix(a, "-") })
			return i < 0 || stdinFile(args[i])
		}
		return false
	})
}

// autoRuns reports whether the rule id only says that a script runs. In an auto chat, such a
// rule runs with no check when the run read no outside content. Each other general rule is a
// check rule.
func autoRuns(id string) bool {
	switch id {
	case "shell_command_via_c_lc_flag",
		"script_execution_via_e_c_flag",
		"script_execution_via_heredoc",
		"chmod_x_followed_by_immediate_execution",
		ScriptPatternID:
		return true
	}
	return false
}
