package security

import "context"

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

// autoRuns reports whether the rule id only says that a script runs. In an auto chat, such a
// rule runs with no check. Each other general rule is a check rule.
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
