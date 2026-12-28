package security

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/db"
)

// This file is a port of the approval flow in Hermes tools/approval.py
// (check_all_command_guards).

// Scope is the answer of the user to an approval question.
type Scope string

// The answers to an approval question.
const (
	// ScopeOnce allows this command only.
	ScopeOnce Scope = "once"
	// ScopeSession allows the same rule for the rest of the session.
	ScopeSession Scope = "session"
	// ScopeAlways allows the same rule from now on. state.db keeps it.
	ScopeAlways Scope = "always"
	// ScopeDeny refuses the command.
	ScopeDeny Scope = "deny"
	// ScopeTimeout means that the user did not answer in time.
	ScopeTimeout Scope = "timeout"
	// ScopeRedacted sends the call with each finding replaced by its label. Only an MCP send
	// with a finding permits it.
	ScopeRedacted Scope = "redacted"
)

// DefaultApprovalTimeout is the time that the gate waits for an answer when
// Gate.Timeout is zero. The config key is approvals.timeout_s.
const DefaultApprovalTimeout = 600 * time.Second

// ScriptPatternID is the synthetic rule ID of a script that execute_code runs.
const ScriptPatternID = "execute_code"

// scriptDescription is the description of a script that matches no literal rule.
const scriptDescription = "run a Python script on the host"

// ApprovalRequest is one command that the gate checks. Kind is the kind of
// run, for example "chat", "cron", or "subagent". RootKind is the kind of the
// top-level run of a child run. The gate sets PatternID and Description
// before it asks the Prompter.
type ApprovalRequest struct {
	SessionID   string
	SessionKey  string
	Kind        string
	RootKind    string
	ChildName   string
	Command     string
	PatternID   string
	Description string
	// Summary is one short sentence that tells what the command does. It comes
	// from the description argument of the model and is not trusted. The gate
	// does not read it. The UI shows it next to the command.
	Summary string
	// NoAlways hides the "always" answer. A UI that gets "always" for such a request
	// applies "this session". A permission request of a coding agent sets it.
	NoAlways bool
	// NoSession hides the "this session" answer too. A UI applies "once" for a
	// "this session" or an "always" answer. A request whose rule does not say what runs sets it.
	NoSession bool
	// Member is true for a request of a member turn. The zero value means owner.
	// The gate then reads no earlier answer and saves no grant.
	Member bool
	// UserID is the user id of the sender of a member turn. "" means no id. The gate reads it
	// to decide if the smart judge can see the request of a member.
	UserID string
	// Workdir is the resolved workdir of the command. "" means no base folder, and such a
	// request gets no Always answer.
	Workdir string
	// Path is the PATH value of the child environment of the command.
	Path string
	// Scope is the /mode scope of the chat or the topic. "" for a cron run.
	Scope string
	// LogScope is the scope of the log row. A cron run sets it from the origin chat of the job.
	LogScope string
	// Via is the wrapper text of the command, for example "sudo" or "ssh prod".
	Via string
	// GrantKey is the session grant key. The gate sets it.
	GrantKey string
	// Tool is terminal, execute_code, mcp:<server>.<tool>, or acp:<agent>.
	Tool string
	// Server and ToolName are the MCP server and the raw MCP tool name.
	Server, ToolName string
	// Class is the MCP class. "" for other tools.
	Class string
	// HumanOnly and Unread are set by the gate and read by the UIs.
	HumanOnly, Unread bool
	// Secrets holds the bound secret names that the command gets. The prompt shows them.
	// The grant key does not use them.
	Secrets []string
	// StagedCredentials holds the credential files that a "git add" command stages.
	// StageUnchecked is true when the check of the staged files failed.
	StagedCredentials []string
	StageUnchecked    bool
	// PinName, PinPath, and PinHash make the request a pin prompt: the owner allows the
	// program at PinPath with the sha256 PinHash to get the bound secret PinName.
	PinName, PinPath, PinHash string
	// PinPath2 and PinHash2 are the second target of a pin prompt: the interpreter of the
	// program at PinPath and its sha256. Empty means that the prompt has one target.
	PinPath2, PinHash2 string
	// TapOnly is true for a request that only a tap on its card answers. No typed approve
	// answers it. A deny still answers it.
	TapOnly bool
	// JobCard makes the request a card of the cronjob tool. The value is JobCardScript,
	// JobCardDraft, or JobCardTarget. "" means that the request is not such a card.
	JobCard string
	// ACPKind is the kind of a permission request of a coding agent, for example "execute".
	// "" for each other request.
	ACPKind string
	// ClassifyText is the command text for the checks of the gate when it differs from
	// Command: the bridge quotes each item of a command list as one shell word. "" means
	// Command. The card shows Command.
	ClassifyText string
	// HandleNames holds the handles of printed credentials that the command names, for
	// example TMP_SECRET_1. OutsideSources and OutsideHosts tell what outside content the
	// run read. ToolCounts counts each tool name that the run called.
	HandleNames                  []string
	OutsideSources, OutsideHosts []string
	ToolCounts                   map[string]int
	// Outside is the gate mark: the run read outside content, for the rules of the command
	// gate. OutsideSources is the full list for the card and the model guard, and only an MCP
	// request and a pin request have it. OutsideFrom holds the sorted sources that set Outside.
	Outside     bool
	OutsideFrom []string
	// JobName, JobPurpose, and DraftOnly describe the cron job of the run.
	JobName, JobPurpose string
	DraftOnly           bool
	// Findings holds the sensitive data that the scan found in the arguments of an MCP send.
	Findings []Finding
	// ToolCallID is the id of the tool call that asked. The gate copies it from the context
	// when it is empty. The log row keeps it, so the turn trace can join a decision to its
	// call. "" means that no tool call asked, for example for a goal gate command.
	ToolCallID string
	// RootSessionID is the session of the top-level run. "" means that SessionID is the root.
	// The check of an auto chat keeps its state and reads the owner words by this id.
	RootSessionID string
	// ChildGoal is the goal that the model wrote for a subagent, cut to 2000 characters. ""
	// for a chat session. The check of an auto chat gets it as data.
	ChildGoal string
}

// toolCallIDKey is the context key of the tool call id.
type toolCallIDKey struct{}

// WithToolCallID returns ctx with the id of the tool call that runs in it.
func WithToolCallID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, toolCallIDKey{}, id)
}

// ToolCallIDFrom returns the tool call id of ctx, or "" when ctx has none.
func ToolCallIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(toolCallIDKey{}).(string)
	return id
}

// Prompter asks the user about one dangerous command. It is the UI of a
// channel. It must return when ctx ends.
type Prompter interface {
	PromptApproval(ctx context.Context, req ApprovalRequest) (Scope, error)
}

// Judge decides if a dangerous command is risky. Smart mode asks the user
// only about a risky command. sessionID is the session of the command. A judge
// that makes a model call records the usage in that session.
type Judge interface {
	Judge(ctx context.Context, command, description, sessionID string) (risky bool, err error)
}

// ScriptJudge is an optional interface of Gate.Judge. It decides if a script
// is risky. Without it, smart mode sends a script to the user.
type ScriptJudge interface {
	JudgeScript(ctx context.Context, script, description, sessionID string) (risky bool, err error)
}

// BlockedError tells the model why the gate did not let a command run.
type BlockedError struct {
	Reason string
}

// Error returns the reason.
func (e *BlockedError) Error() string { return e.Reason }

func blocked(format string, args ...any) error {
	return &BlockedError{Reason: fmt.Sprintf(format, args...)}
}

// noConsent is the Hermes text that stops the model from a retry of a
// refused command in a different form.
const noConsent = "The user has NOT consented to this action. Do NOT retry this command, " +
	"do NOT rephrase it, and do NOT attempt the same outcome via a different command. " +
	"Stop the current workflow and wait for the user to respond before taking any " +
	"further destructive or irreversible action."

// GatewaySelfBlocked is the text for the model when a command would stop the
// gateway that runs it.
const GatewaySelfBlocked = "BLOCKED (gateway): this command stops or restarts the gateway that runs it. " +
	"The stop waits for this turn, so the command cannot finish. " +
	"Ask the user to send /restart in the chat, or to run \"systemctl --user restart tether\" from a separate shell."

// Gate is the approval gate for shell commands. Mode is "manual", "smart",
// or "off". CronMode is "deny" or "approve". A zero Timeout uses
// DefaultApprovalTimeout. A nil DB keeps "Always" answers for the session
// only. A nil Judge makes smart mode ask the user. AutoCheck decides the check
// cases of an auto chat and OwnerWords gives it the words of the owner. Log is
// optional.
type Gate struct {
	Mode     string
	CronMode string
	// ChatMode is the /mode of a single-owner scope with no stored mode: "guarded" or "auto".
	// "" counts as "guarded".
	ChatMode string
	// SmartMembers lists the user ids of the members whose requests can go to the smart judge.
	SmartMembers []string
	// OwnerPrivateChat reports whether chatID is a private chat of an owner. The app sets it to
	// telegram.Channel.IsOwnerPrivateChat and reads a.Telegram at call time. Nil gives false.
	OwnerPrivateChat func(ctx context.Context, chatID int64) bool
	Timeout          time.Duration
	DB               *db.DB
	Judge            Judge
	// SmartScriptMaxChars is the longest script that goes to the judge. A longer
	// script goes to the user. 0 uses the const SmartScriptMaxChars.
	SmartScriptMaxChars int
	SudoPasswordSet     bool
	// InGateway is true in the gateway process. The gate then blocks a command
	// that stops or restarts the gateway, except in a run that cron started.
	InGateway bool
	// ScriptsDir is the scripts folder of the data folder. The cron block text
	// of CheckScript names it. An empty value gives a general text.
	ScriptsDir string
	Log        *slog.Logger
	// Redactor masks the secrets in the previews of the gate. A command that it changes holds
	// a credential and gets no grant. A nil Redactor masks nothing.
	Redactor *Redactor
	// Guard asks a model about an MCP send of a cron run after outside content. A nil Guard
	// skips the guard.
	Guard SendGuarder
	// AutoCheck decides a check case of an auto chat. A nil AutoCheck gives no answer, which
	// counts as a block.
	AutoCheck AutoChecker
	// OwnerWords returns the words of the owner for a root session, oldest first, and the id of
	// the newest owner message. The app sets it. Nil gives no words.
	OwnerWords func(ctx context.Context, rootSessionID string) (words []string, newest int64, err error)

	grantsOff atomic.Bool
	offCause  string // under mu

	mu       sync.Mutex
	sessions map[string]map[string]bool
	// auto holds the check state of each root session of an auto chat.
	auto autoStates
}

// hasCredential reports whether the redactor masks a part of the command. A variable expansion
// is not a secret, so it does not count.
func (g *Gate) hasCredential(command string) bool {
	if g.Redactor == nil {
		return false
	}
	text := shellExpansion.ReplaceAllString(command, "***")
	if g.Redactor.redactExceptFlags(text) != text {
		return true
	}
	// The flag form counts only in the command view, which drops echo text and comments.
	view := ReadCommand(command).View
	view = shellExpansion.ReplaceAllString(view, "***")
	return redactFlags(view) != view
}

// NewGate returns a gate with the settings of the approvals config block.
func NewGate(cfg config.ApprovalsConfig, d *db.DB) *Gate {
	return &Gate{
		Mode:         cfg.Mode,
		CronMode:     cfg.CronMode,
		ChatMode:     NormalizeMode(cfg.ChatMode),
		SmartMembers: cfg.SmartMembers,
		Timeout:      time.Duration(cfg.TimeoutS) * time.Second,
		DB:           d,
	}
}

// CouldNotReadPatternID is the synthetic rule of a command that the gate could not read.
const CouldNotReadPatternID = "could_not_read"

// blockSentence ends each block text of the gate.
const blockSentence = "Do not retry it with a different spelling or another tool. Tell the owner what you tried to run."

// writeFileHint is the hint for a command that the gate could not read.
const writeFileHint = "Use write_file for large content."

// endBlock returns a *BlockedError. The text is the formatted message, then writeFileHint when
// req.Unread, then blockSentence.
func endBlock(req ApprovalRequest, format string, args ...any) error {
	text := fmt.Sprintf(format, args...)
	if req.Unread {
		text += " " + writeFileHint
	}
	return &BlockedError{Reason: text + " " + blockSentence}
}

// humanOnlyBlocked returns the block text of a human-only request that no owner can answer.
func humanOnlyBlocked(req ApprovalRequest) error {
	return endBlock(req, "BLOCKED (human-only): %s. This action needs the owner to tap Approve each time, "+
		"and no owner can answer here.", req.Description)
}

// childBlocked returns the block text of a subagent whose request needs the owner. The text
// tells the model to report the step, because the parent agent can run it with a card.
func childBlocked(req ApprovalRequest) error {
	return &BlockedError{Reason: fmt.Sprintf("BLOCKED: a subagent cannot ask the owner (%s). "+
		"Do not try this step again. Put the step and its reason in your final report. "+
		"The parent agent can run it.", req.Description)}
}

// anyCore reports whether one pattern of pats is a core hit.
func anyCore(pats []Pattern) bool {
	return slices.ContainsFunc(pats, func(p Pattern) bool { return p.Core })
}

// autoCasePats returns the rules of pats that make a check case of an auto chat: each protected
// rule, and each general rule that does more than run a script. With outside, the run read
// outside content, and the list keeps each rule, also a rule that only says that a script runs.
func autoCasePats(pats []Pattern, outside bool) []Pattern {
	var out []Pattern
	for _, pat := range pats {
		if outside || IsProtectedPatternID(pat.ID) || !autoRuns(pat.ID) {
			out = append(out, pat)
		}
	}
	return out
}

// fullSource reports whether src is the log source of an auto mode: a stored auto row or the
// default auto of a single-owner chat. Old rows have the source mode-full.
func fullSource(src string) bool {
	return src == sourceModeAuto || src == sourceModeFull || src == sourceModeDefault
}

// liveMode returns the mode that applies now, and the log source for the mode "off". A member
// request and a cron request ignore each stored or default auto and follow approvals.mode. Thus
// a cron request never takes the mode of a stored row, and approvals.cron_mode decides. For
// each other request, a stored auto row gives mode-auto, and the default auto of a single-owner
// chat gives mode-default. Each other case follows approvals.mode. An auto chat asks for a
// command that the gate cannot read and for a core hit, sends a check case to the check model,
// and runs each other match.
func (g *Gate) liveMode(ctx context.Context, req ApprovalRequest) (mode, source string) {
	if req.Member || isCron(req) {
		return g.Mode, sourceModeOff
	}
	m, isDefault := g.ModeInfo(ctx, req.Scope)
	switch {
	case m == ModeAuto && !isDefault:
		return "off", sourceModeAuto
	case m == ModeAuto:
		return "off", sourceModeDefault
	}
	return g.Mode, sourceModeOff
}

// Check returns nil when the command may run. Otherwise it returns a *BlockedError with the
// text for the model. The order is the hardline list, the sudo guard, the gateway self-kill
// rules, the human-only rules, the "could not read" step, the live mode, the grants, cron, the
// smart judge, and the question to the owner. An auto chat asks for a command that the gate
// cannot read and for a core hit, sends a check case to the check model, and runs each other
// match. After the run read outside content (req.Outside), a rule that only says that a script
// runs is a check rule too. After the run read outside content, a write to a skill or to a
// memory file is a core hit that asks each time, with no grant and no saved answer. A print of
// state.db after outside content is a core hit too, and a fact about it stays a check case. A
// read of the secrets file that leaves the chat asks each time, with no grant and no saved
// answer. No mode and no earlier answer can skip the floor or lower a human-only rule. A
// human-only request and a request that the gate could not read ask each time, with no grant,
// no saved answer, and no judge. A state.db rule asks each time too. Else the gate checks the
// grant of each protected rule that matches and of the first general rule. After the run read
// outside content, it also checks each rule that only says that a script runs. Such a rule then
// reads no session answer, and its card has the answers Once and Deny. An "Always" answer for
// one general rule covers each general rule of the command. Thus a grant for a protected path
// in one part of a compound command cannot cover a different danger in another part. The gate
// asks about the first rule that has no grant. A protected rule never saves an "Always" answer
// and never reads one, because an older version saved such rows. A member request reads no
// earlier answer and saves none. A protected rule never goes to the smart judge. A member
// request reaches the judge only for a member that SmartMembers lists. The judge gets the
// command with a label in place of each known secret. The gate asks the user.
func (g *Gate) Check(ctx context.Context, req ApprovalRequest, p Prompter) error {
	c := Classify(req.Command, ClassifyOpts{InGateway: g.InGateway, SudoSet: g.SudoPasswordSet, Cron: isCron(req), Workdir: req.Workdir})
	parsed, pats := c.Parsed, c.Patterns
	req.Via = parsed.ViaKey()
	switch c.Stage {
	case StageFloor:
		req.PatternID = c.Patterns[0].ID
		g.record(ctx, req, DecisionBlocked, sourceHardline, "")
		return c.FloorErr
	case StageHumanOnly:
		pat := c.Patterns[0]
		req.PatternID, req.Description = pat.ID, pat.Description
		req.HumanOnly, req.NoSession, req.NoAlways = true, true, true
		return g.humanOnlyAsk(ctx, req, p)
	}
	if staged, ok := stageStep(req); ok {
		return g.humanOnlyAsk(ctx, staged, p)
	}
	if len(pats) == 0 && parsed.Read {
		return nil
	}
	if !parsed.Read {
		req.Unread, req.NoSession, req.NoAlways = true, true, true
		if len(pats) == 0 {
			req.PatternID = CouldNotReadPatternID
			req.Description = "could not read the command: " + parsed.Why
		} else {
			req.PatternID = pats[0].ID
			req.Description = pats[0].Description + " (the gate could not read the full command: " + parsed.Why + ")"
		}
	}
	// After the run read outside content, a write to a skill or to a memory file is a core hit.
	// A print of state.db is a core hit too, and a fact about it stays a check case. onceOnly is
	// true when no earlier answer can cover the request.
	onceOnly := false
	if req.Outside {
		for i := range pats {
			switch {
			case !IsProtectedPatternID(pats[i].ID) || pats[i].Core || pats[i].Fact:
			case IsStateDBPatternID(pats[i].ID):
				// A state.db rule reads no earlier answer, so it does not need onceOnly.
				pats[i].Core = true
			default:
				pats[i].Core, onceOnly = true, true
			}
		}
		// A hit of inline code is core already, so the loop does not see it. No earlier answer
		// covers a command that has such a hit and inline code.
		if slices.ContainsFunc(pats, func(p Pattern) bool { return IsProtectedPatternID(p.ID) && !IsStateDBPatternID(p.ID) }) &&
			(runsInline(parsed) || slices.ContainsFunc(pats, func(p Pattern) bool { return !IsProtectedPatternID(p.ID) && autoRuns(p.ID) })) {
			onceOnly = true
		}
	}
	// No earlier answer covers a read of the secrets file that leaves the chat.
	if slices.ContainsFunc(pats, func(p Pattern) bool { return p.Core && strings.HasPrefix(p.ID, "protected_path_read_") }) {
		onceOnly = true
	}
	// Hermes: approvals.mode=off runs every dangerous command, also in cron.
	mode, offSource := g.liveMode(ctx, req)
	// auto is true for an owner request of an auto chat. liveMode gives no auto source to a
	// cron request.
	auto := fullSource(offSource)
	core := false
	// The check rules of this request. Check computes the list one time, so each later step
	// reads the same list.
	checks := autoCasePats(pats, req.Outside)
	switch {
	case auto && g.Mode == "off":
		// approvals.mode: off is the choice of the owner for the full gate.
		mode, offSource = "off", sourceModeOff
	case auto && !parsed.Read:
		// Such a command can hide a protected path. Go on as in a guarded chat.
		mode, offSource = g.Mode, sourceModeOff
	case auto && anyCore(pats):
		// A core hit keeps the card. The grants apply, and no model decides.
		mode, offSource, core = g.Mode, sourceModeOff, true
		// A core hit of inline code asks with the answer Once only.
		for _, c := range parsed.Cmds {
			if _, ok := hasInlineCode(c); ok {
				req.NoSession, req.NoAlways = true, true
				break
			}
		}
	case auto && len(checks) > 0:
		return g.autoRoute(ctx, req, p, parsed, checks)
	}
	if mode == "off" {
		if parsed.Read {
			req.PatternID = pats[0].ID
		}
		g.record(ctx, req, DecisionAllowed, offSource, "")
		return nil
	}
	var bind *alwaysBind
	pat := Pattern{ID: req.PatternID, Description: req.Description}
	if parsed.Read {
		if !req.Member {
			if b, ok := g.bindAlways(req, parsed); ok {
				bind = &b
			}
		}
		credential := g.hasCredential(req.Command)
		pat = pats[0]
		stateDB := IsStateDBPatternID(pat.ID)
		if !stateDB && !onceOnly && !req.Member && !credential {
			var ok bool
			if pat, ok = g.firstUngranted(ctx, sessionOf(req), pats, req.Via, bind, req.Outside); !ok {
				req.PatternID = pats[0].ID
				g.record(ctx, req, DecisionAllowed, sourceGrant, "")
				return nil
			}
		}
		req.PatternID, req.Description = pat.ID, pat.Description
		req.GrantKey = grantKey(pat.ID, req.Via)
		if credential || g.grantsOff.Load() {
			req.NoSession, req.NoAlways = true, true
		}
		if req.Outside && autoRuns(pat.ID) {
			// A session answer never covers this rule after outside content.
			req.NoSession, req.NoAlways = true, true
		}
		if IsProtectedPatternID(pat.ID) || bind == nil {
			req.NoAlways = true
		}
		if stateDB {
			req.NoSession = true
		}
		if onceOnly {
			// No earlier answer covers this request, and the gate saves no answer of it.
			req.NoSession, req.NoAlways = true, true
		}
		if req.Member {
			req.NoSession, req.NoAlways = true, true
		}
	}

	if isCron(req) {
		if req.Unread {
			g.record(ctx, req, DecisionBlocked, sourceCouldNotRead, "")
			return endBlock(req, "BLOCKED: %s. A cron job has no user present to approve a command that the gate cannot read, "+
				"also with approvals.cron_mode: approve.", req.Description)
		}
		if cronApproves(g.CronMode) {
			g.record(ctx, req, DecisionAllowed, sourceCronMode, "")
			return nil
		}
		g.record(ctx, req, DecisionBlocked, sourceCronMode, "")
		return endBlock(req, "BLOCKED: Command flagged as dangerous (%s) but cron jobs run without a user "+
			"present to approve it. Find an alternative approach that avoids this command. "+
			"To allow dangerous commands in cron jobs, set approvals.cron_mode: approve in config.yaml.",
			pat.Description)
	}
	if mode == "smart" && g.Judge != nil && !IsProtectedPatternID(pat.ID) && !core && !req.Unread &&
		(!req.Member || g.smartMember(req.UserID)) {
		// The judge gets the label of a known secret, as the check model does.
		risky, err := g.Judge.Judge(ctx, g.Redactor.RedactExact(req.Command), pat.Description, req.SessionID)
		if err != nil {
			g.logf("approval: the smart judge failed, so the gate asks the user", "pattern", pat.ID, "err", err)
		}
		if err == nil && !risky {
			// A smart approval covers this command only, as in Hermes. A pattern
			// grant would let one safe command skip the review of later commands.
			g.record(ctx, req, DecisionAllowed, sourceSmart, "")
			return nil
		}
	}
	return g.ask(ctx, req, p, bind)
}

// autoRoute handles a check case of an auto chat: a grant that covers each rule of checks runs
// the command, and each other case goes to the check model. checks is the list that Check
// computed. It is not empty.
func (g *Gate) autoRoute(ctx context.Context, req ApprovalRequest, p Prompter, parsed Parsed, checks []Pattern) error {
	req.PatternID, req.Description = checks[0].ID, checks[0].Description
	var bind *alwaysBind
	if b, ok := g.bindAlways(req, parsed); ok {
		bind = &b
	}
	if !g.hasCredential(req.Command) && g.autoGranted(ctx, sessionOf(req), checks, req.Via, bind, req.Outside) {
		g.record(ctx, req, DecisionAllowed, sourceGrant, "")
		return nil
	}
	return g.autoCheck(ctx, req, p, checks)
}

// Floor runs the checks that no mode and no earlier answer can skip: the
// hardline list, the sudo guard, and the gateway self-stop rules.
func (g *Gate) Floor(req ApprovalRequest) error {
	_, err := g.FloorLabel(req, g.SudoPasswordSet)
	return err
}

// FloorLabel runs the same checks as Floor. Returns the short label for a progress line and a
// log line. The ACP bridge calls it with sudoPasswordSet false, because the adapter does not
// get SUDO_PASSWORD.
func (g *Gate) FloorLabel(req ApprovalRequest, sudoPasswordSet bool) (label string, err error) {
	_, label, err = g.floorMatch(req, sudoPasswordSet)
	return label, err
}

// floorRule is floorMatch with a command that the caller already read.
func (g *Gate) floorRule(req ApprovalRequest, sudoPasswordSet bool, p Parsed) (rule, label string, err error) {
	pat, label, err := floorBlock(req.Command, p, sudoPasswordSet, g.InGateway && !isCron(req))
	return pat.ID, label, err
}

// maxStageNames is the most paths that the text of the stage step names.
const maxStageNames = 20

// stageStep returns the request with the rule ID, the text, and the human-only flags when the
// request has staged credential files or an unchecked stage command.
func stageStep(req ApprovalRequest) (ApprovalRequest, bool) {
	switch {
	case len(req.StagedCredentials) > 0:
		names := req.StagedCredentials
		if len(names) > maxStageNames {
			names = names[:maxStageNames]
		}
		req.Description = "staging of credential files: " + strings.Join(names, ", ")
	case req.StageUnchecked:
		req.Description = "staging of files. Tether Agent could not check which files this command stages"
	default:
		return req, false
	}
	req.PatternID = HumanOnlyStageCredential
	req.HumanOnly, req.NoSession, req.NoAlways = true, true, true
	return req, true
}

// humanOnlyAsk handles a human-only request: only a present owner can answer it.
func (g *Gate) humanOnlyAsk(ctx context.Context, req ApprovalRequest, p Prompter) error {
	source := ""
	switch {
	case isCron(req):
		source = sourceHumanOnly
	case req.Member:
		source = sourceMember
	case p == nil:
		source = sourceNoPrompter
	default:
		return g.ask(ctx, req, p, nil)
	}
	g.record(ctx, req, DecisionBlocked, source, "")
	return humanOnlyBlocked(req)
}

// ask puts the question to the user and applies the answer.
func (g *Gate) ask(ctx context.Context, req ApprovalRequest, p Prompter, b *alwaysBind) error {
	pol := askPolicy{maxScope: ScopeAlways}
	if b != nil {
		pol.saveAlways = func() error { return g.saveAlways(ctx, req.PatternID, *b) }
	}
	out := g.askOwner(ctx, req, p, pol)
	switch out.reason {
	case askNoPrompter:
		return blocked("BLOCKED: Command flagged as dangerous (%s), and no user is present to approve it. "+
			"Find an alternative approach that avoids this command.", req.Description)
	case askScriptDenied:
		return out.err
	case askStopped:
		return blocked("BLOCKED: the approval request for %s stopped (%v). Do NOT retry.", req.Description, out.err)
	case askTimeout:
		return blocked("BLOCKED: approval denied (timeout): %s. The user did not answer in time. %s "+
			"Silence is not consent.", req.Description, noConsent)
	case askPromptError:
		return blocked("BLOCKED: Failed to send the approval request to the user (%v). Do NOT retry.", out.err)
	case askReadOnlyAfterWait:
		return blocked("BLOCKED: The mode of this topic changed to read-only while the approval waited.")
	case askOwnerDeny:
		return endBlock(req, "BLOCKED by user: %s. %s", req.Description, noConsent)
	case askChild:
		return childBlocked(req)
	}
	return nil
}

// sessionKey returns the key of the session grant of req.
func sessionKey(req ApprovalRequest) string {
	if req.GrantKey != "" {
		return req.GrantKey
	}
	return req.PatternID
}

// AskACP asks the user about one permission request of a coding agent. It
// does not use the danger patterns, approvals.mode, smart mode, the Judge, or
// approvals.cron_mode. It asks each time, except when the session memory of
// the gate has a "this session" answer for req.PatternID. It never reads or
// writes approval_grants. A request with HumanOnly is blocked in a cron run,
// in a member turn, and with no Prompter. In each other case it asks each time.
// The gate puts the rule ID and the description of the human-only rule on it.
// The returns are:
//   - once or session: (ScopeOnce or ScopeSession, nil).
//   - deny: (ScopeDeny, nil).
//   - no answer in the gate timeout: (ScopeTimeout, nil).
//   - the end of ctx: (ScopeTimeout, ctx.Err()).
//   - an error of p: (ScopeDeny, err).
//   - a nil p: (ScopeDeny, nil).
//   - a ctx from WithNoPrompt: (ScopeDeny, nil), with no prompt.
//
// An "always" answer becomes ScopeSession. With req.NoSession, a "this
// session" or "always" answer becomes ScopeOnce, and the gate saves nothing. A
// member request reads no earlier answer and saves none. When the card has a
// "this session" answer, the gate adds one sentence to the description that
// tells what the answer permits.
func (g *Gate) AskACP(ctx context.Context, req ApprovalRequest, p Prompter) (Scope, error) {
	if staged, ok := stageStep(req); ok {
		req = staged
	} else if req.HumanOnly {
		req.NoSession, req.NoAlways = true, true
		// The card text of a command list can hide the rule, so the gate reads ClassifyText
		// when it is set. With no rule, the request keeps the pattern id and the description
		// of the bridge.
		text := req.ClassifyText
		if text == "" {
			text = req.Command
		}
		c := Classify(text, ClassifyOpts{Cron: isCron(req), Workdir: req.Workdir, RelativeUnknown: true})
		if c.Stage == StageHumanOnly {
			req.PatternID, req.Description = c.Patterns[0].ID, c.Patterns[0].Description
		}
	}
	if req.HumanOnly {
		source := ""
		switch {
		case isCron(req):
			source = sourceHumanOnly
		case req.Member:
			source = sourceMember
		case p == nil:
			source = sourceNoPrompter
		}
		if source != "" {
			g.record(ctx, req, DecisionBlocked, source, "")
			return ScopeDeny, nil
		}
	}
	req.NoAlways = true
	req.GrantKey = req.PatternID
	if req.Member || g.grantsOff.Load() {
		req.NoSession = true
	}
	if !req.NoSession {
		// The description goes to each card and to the log row, so each surface shows the scope.
		sentence := acpSessionSentence(req)
		switch d := strings.TrimSpace(req.Description); {
		case d == "":
			req.Description = sentence
		case strings.HasSuffix(d, "."):
			req.Description = d + " " + sentence
		default:
			req.Description = d + ". " + sentence
		}
	}
	session := sessionOf(req)
	out := g.askOwner(ctx, req, p, askPolicy{maxScope: ScopeSession, preCheck: func() (Scope, bool) {
		if req.NoSession || !g.sessionApproved(session, req.PatternID) {
			return ScopeDeny, false
		}
		g.record(ctx, req, DecisionAllowed, sourceGrant, "")
		return ScopeSession, true
	}})
	switch out.reason {
	case askPreCheck:
		return ScopeSession, nil
	case askStopped:
		return ScopeTimeout, out.err
	case askTimeout:
		return ScopeTimeout, nil
	case askPromptError:
		return ScopeDeny, out.err
	case askAllowed:
		return out.scope, nil
	}
	return ScopeDeny, nil
}

// acpSessionSentence returns the sentence that tells the owner what a "this session" answer to
// req permits. The grant key of such a request is its pattern id,
// acp:<agent>:<ACP session>:<kind>, with :<program> at the end for a command. The key holds no
// folder and no path, so the answer covers each later request of the kind.
func acpSessionSentence(req ApprovalRequest) string {
	parts := strings.SplitN(req.PatternID, ":", 5)
	agent := strings.TrimPrefix(req.Tool, "acp:")
	if len(parts) > 1 && parts[0] == "acp" {
		agent = parts[1]
	}
	agent = CleanSummary(agent)
	switch req.ACPKind {
	case "edit", "delete", "move", "read", "search":
		sentence := "Session permits each later file " + req.ACPKind + " of " + agent
		// filepath.Base gives "." for an empty path, so test the path first.
		if req.Workdir != "" {
			if folder := CleanSummary(filepath.Base(req.Workdir)); folder != "" {
				sentence += " in " + folder
			}
		}
		return sentence + "."
	case "execute":
		if len(parts) == 5 {
			return "Session permits each later " + CleanSummary(parts[4]) + " command of " + agent + "."
		}
	}
	return "Session permits each later request of this kind of " + agent + "."
}

func (g *Gate) logf(msg string, args ...any) {
	if g.Log != nil {
		g.Log.Warn(msg, args...)
	}
}

// isCron reports whether req comes from a cron run or from a child of a cron
// run. No user is present in either run. Hermes sets HERMES_CRON_SESSION for
// the full process, so the children of a cron job also follow cron_mode.
func isCron(req ApprovalRequest) bool {
	return req.Kind == "cron" || req.RootKind == "cron"
}

// cronApproves reports whether approvals.cron_mode runs dangerous commands. Only "approve"
// does, after the gate trims the value and makes it lower case. load.go accepts only "deny"
// and "approve", so any other value denies.
func cronApproves(mode string) bool {
	return strings.ToLower(strings.TrimSpace(mode)) == "approve"
}

// smartMember reports whether SmartMembers lists userID. An empty id gives false.
func (g *Gate) smartMember(userID string) bool {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return false
	}
	return slices.ContainsFunc(g.SmartMembers, func(m string) bool { return strings.TrimSpace(m) == userID })
}
