package tools

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/dnwandana/tether-agent/internal/security"
)

// Gate is the approval gate of a tool call. Env.Gate holds it. Use GateOf to read it.
type Gate interface {
	CheckCommand(ctx context.Context, env *Env, c CommandCheck) error
	CheckScript(ctx context.Context, env *Env, code, summary string) error
	AskPermission(ctx context.Context, env *Env, req security.ApprovalRequest) (security.Scope, error)
	CheckMCP(ctx context.Context, env *Env, call security.MCPCall) (json.RawMessage, error)
	AskPin(ctx context.Context, env *Env, r PinRequest) (bool, error)
	AskJobChange(ctx context.Context, env *Env, r JobChangeRequest) (bool, error)
	ACPFloor(env *Env, command string) (string, error)
	ModeCheck(ctx context.Context, scope string) (string, error)
	ResetSession(sessionID string)
}

// NopGate is the Gate that refuses each check. GateOf returns it when a call has no gate.
type NopGate struct{}

// CheckCommand refuses the command.
func (NopGate) CheckCommand(context.Context, *Env, CommandCheck) error { return errNoGate }

// CheckScript refuses the script.
func (NopGate) CheckScript(context.Context, *Env, string, string) error { return errNoGate }

// AskPermission denies the permission request.
func (NopGate) AskPermission(context.Context, *Env, security.ApprovalRequest) (security.Scope, error) {
	return security.ScopeDeny, errNoGate
}

// CheckMCP refuses the MCP call.
func (NopGate) CheckMCP(context.Context, *Env, security.MCPCall) (json.RawMessage, error) {
	return nil, errNoGate
}

// AskPin returns security.ErrNoPrompter, because no one can answer.
func (NopGate) AskPin(context.Context, *Env, PinRequest) (bool, error) {
	return false, security.ErrNoPrompter
}

// AskJobChange returns security.ErrNoPrompter, because no one can answer.
func (NopGate) AskJobChange(context.Context, *Env, JobChangeRequest) (bool, error) {
	return false, security.ErrNoPrompter
}

// ACPFloor refuses the command.
func (NopGate) ACPFloor(*Env, string) (string, error) { return "approval gate missing", errNoGate }

// ModeCheck returns errNoGate, so the read-only check refuses.
func (NopGate) ModeCheck(context.Context, string) (string, error) { return "", errNoGate }

// ResetSession does nothing.
func (NopGate) ResetSession(string) {}

// GateOf returns the gate of env, or NopGate for a nil env or a nil gate.
func GateOf(env *Env) Gate {
	if env == nil || env.Gate == nil {
		return NopGate{}
	}
	return env.Gate
}

var (
	_ Gate = GateApprover{}
	_ Gate = NopGate{}
)

// GateApprover is the Approver of the terminal tool. It checks each command with Gate and asks
// the user through Prompter. A nil Prompter blocks each dangerous command.
type GateApprover struct {
	Gate     *security.Gate
	Prompter security.Prompter
	// OwnerPrompter asks the owner in a private chat. The pin prompt, the handle prompt, and
	// an MCP send prompt with a scan finding use it, because a group must not see them. Nil
	// uses Prompter.
	OwnerPrompter security.Prompter
}

// ownerOr returns OwnerPrompter, or Prompter when it is nil.
func (g GateApprover) ownerOr() security.Prompter {
	if g.OwnerPrompter != nil {
		return g.OwnerPrompter
	}
	return g.Prompter
}

// findingRouter sends a prompt with a scan finding to the owner, and each other prompt to the
// chat of the turn.
type findingRouter struct{ chat, owner security.Prompter }

// PromptApproval sends a request with a finding to the owner, and each other request to the chat.
func (r findingRouter) PromptApproval(ctx context.Context, req security.ApprovalRequest) (security.Scope, error) {
	p := r.chat
	if len(req.Findings) > 0 {
		p = r.owner
	}
	if p == nil {
		return security.ScopeDeny, security.ErrNoPrompter
	}
	return p.PromptApproval(ctx, req)
}

// CheckCommand builds the approval request from env and returns nil when command may
// run. Otherwise it returns the reason for the model.
func (g GateApprover) CheckCommand(ctx context.Context, env *Env, c CommandCheck) error {
	if g.Gate == nil {
		return errors.New("approval gate missing: the command cannot run without the approval gate")
	}
	req := security.ApprovalRequest{
		Command: c.Command, Summary: c.Summary, Workdir: c.Workdir, Path: c.Path, Tool: "terminal",
		Secrets: c.Secrets, StagedCredentials: c.StagedCredentials, StageUnchecked: c.StageUnchecked,
	}
	applyEnv(&req, env, true)
	return g.Gate.Check(ctx, req, g.Prompter)
}

// CheckScript builds the approval request from env and returns nil when the script code may
// run. Otherwise it returns the reason for the model.
func (g GateApprover) CheckScript(ctx context.Context, env *Env, code, summary string) error {
	if g.Gate == nil {
		return errors.New("approval gate missing: the script cannot run without the approval gate")
	}
	req := security.ApprovalRequest{Command: code, Summary: summary, Tool: "execute_code"}
	applyEnv(&req, env, true)
	// A script can fetch and act in one call, and the mark of the run comes only after the call.
	if from := scriptSources(code); len(from) > 0 {
		req.OutsideFrom = append(req.OutsideFrom, from...)
		slices.Sort(req.OutsideFrom)
		req.OutsideFrom = slices.Compact(req.OutsideFrom)
		req.Outside = true
	}
	return g.Gate.CheckScript(ctx, req, g.Prompter)
}

// scriptNetworkSource is the outside source of a script that names a network module. It is
// the source that runPython gives the run.
const scriptNetworkSource = "execute_code:network"

// scriptWordRe finds each identifier of a script.
var scriptWordRe = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)

// scriptSources returns the sorted outside sources that the text of a script names:
// scriptNetworkSource for a network module or program, and the name of each outside tool of
// the tether_tools module. The text is advice, because a script can build a name at run time.
func scriptSources(code string) []string {
	var out []string
	if scriptNetworkRe.MatchString(code) {
		out = append(out, scriptNetworkSource)
	}
	// A script that does not name the module cannot call a tool.
	if strings.Contains(code, "tether_tools") {
		for _, word := range scriptWordRe.FindAllString(code, -1) {
			if IsOutsideTool(word) {
				out = append(out, word)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// AskPermission asks the user about one permission request of a coding agent through
// Gate.AskACP. It sets the session fields of req from env. It does not set ChildName,
// because a coding agent is not a delegate_task child. For a request of the kind execute, it
// checks which credential files the command stages. The check reads ClassifyText when it is
// set, because the card text of a command list can hide the inner command.
func (g GateApprover) AskPermission(ctx context.Context, env *Env, req security.ApprovalRequest) (security.Scope, error) {
	if g.Gate == nil {
		return security.ScopeDeny, errors.New("approval gate missing: the coding agent cannot get an approval without the approval gate")
	}
	req.Tool = "acp:" + acpAgent(req.PatternID)
	applyEnv(&req, env, false)
	if req.ACPKind == "execute" {
		dir := req.Workdir
		if dir == "" && env != nil {
			dir = env.WorkDir
		}
		text := req.ClassifyText
		if text == "" {
			text = req.Command
		}
		req.StagedCredentials, req.StageUnchecked = security.StagedCredentials(ctx, security.ReadCommand(text), dir)
	}
	return g.Gate.AskACP(ctx, req, g.Prompter)
}

// CheckMCP builds the approval request of an MCP call from env and returns nil when the call
// may run. Otherwise it returns the reason for the model. Each UI escapes the summary. The
// first result is the argument object that the gate chose, or nil for the arguments of the model.
func (g GateApprover) CheckMCP(ctx context.Context, env *Env, call security.MCPCall) (json.RawMessage, error) {
	if g.Gate == nil {
		return nil, errors.New("approval gate missing: the MCP call cannot run without the approval gate")
	}
	summary := security.CleanSummary(call.Summary)
	if r := []rune(summary); len(r) > mcpSummaryRunes {
		summary = string(r[:mcpSummaryRunes-1]) + "…"
	}
	req := security.ApprovalRequest{
		Summary: summary, Tool: "mcp:" + call.Server + "." + call.Tool,
		Server: call.Server, ToolName: call.Tool, Class: call.Class,
	}
	applyEnv(&req, env, true)
	if env != nil {
		req.JobName, req.JobPurpose, req.DraftOnly = env.JobName, env.JobPurpose, env.DraftOnly
		f := Outside(env)
		req.OutsideSources, req.OutsideHosts, req.ToolCounts = f.Sources, f.Hosts, f.ToolCounts
	}
	p := g.Prompter
	if g.OwnerPrompter != nil && g.OwnerPrompter != g.Prompter {
		p = findingRouter{chat: g.Prompter, owner: g.OwnerPrompter}
	}
	return g.Gate.CheckMCP(ctx, req, call, p)
}

// AskPin builds the pin request from env and r and asks through Gate.AskPin. A nil Gate fails
// closed with an error. A nil Prompter gives security.ErrNoPrompter.
func (g GateApprover) AskPin(ctx context.Context, env *Env, r PinRequest) (bool, error) {
	if g.Gate == nil {
		return false, errors.New("approval gate missing: the secret cannot go to the command without the approval gate")
	}
	req := security.ApprovalRequest{
		Command: r.Command, PinName: r.Name, PinPath: r.Path, PinHash: r.SHA256,
		PinPath2: r.InterpPath, PinHash2: r.InterpSHA256,
		HandleNames: r.Handles, OutsideSources: r.Sources,
	}
	applyEnv(&req, env, true)
	return g.Gate.AskPin(ctx, req, g.ownerOr())
}

// AskJobChange builds the job card from env and r and asks through Gate.AskJobChange. The card
// goes to the owner prompter. A nil Gate fails closed with an error. A nil Prompter gives
// security.ErrNoPrompter.
func (g GateApprover) AskJobChange(ctx context.Context, env *Env, r JobChangeRequest) (bool, error) {
	if g.Gate == nil {
		return false, errors.New("approval gate missing: the job change cannot go on without the approval gate")
	}
	req := security.ApprovalRequest{Command: r.Body, JobCard: r.Card}
	applyEnv(&req, env, true)
	return g.Gate.AskJobChange(ctx, req, g.ownerOr())
}

// mcpSummaryRunes is the longest summary of an MCP call, with the final "…".
const mcpSummaryRunes = 120

// ACPFloor checks command against the floor of the gate. It passes false for the sudo
// password flag, because the adapter does not get SUDO_PASSWORD. Kind and RootKind make the
// floor skip the self-stop rule in a cron run, as for terminal.
func (g GateApprover) ACPFloor(env *Env, command string) (label string, err error) {
	if g.Gate == nil {
		return "approval gate missing", errors.New("approval gate missing: the coding agent cannot get an approval without the approval gate")
	}
	req := security.ApprovalRequest{Command: command, Tool: "acp"}
	applyEnv(&req, env, false)
	return g.Gate.CheckACPFloor(context.Background(), req, false)
}

// errNoGate is the error of ModeCheck when there is no approval gate.
var errNoGate = errors.New("tools: no approval gate")

// ModeCheck returns the /mode value of scope from the gate, and the query error. A nil gate
// gives errNoGate, so the read-only check refuses.
func (g GateApprover) ModeCheck(ctx context.Context, scope string) (string, error) {
	if g.Gate == nil {
		return "", errNoGate
	}
	return g.Gate.ModeCheck(ctx, scope)
}

// ResetSession removes the "This session" answers of sessionID from the gate. A run with
// its own session calls it when the run ends, so the gate does not keep the answers.
func (g GateApprover) ResetSession(sessionID string) {
	if g.Gate != nil {
		g.Gate.ResetSession(sessionID)
	}
}

// applyEnv sets the session fields, the user id, the root session, and the child goal of
// req from env. child true also sets ChildName. It sets the outside mark from the gate
// sources of the run. A nil env changes nothing.
func applyEnv(req *security.ApprovalRequest, env *Env, child bool) {
	if env == nil {
		return
	}
	req.SessionID, req.SessionKey, req.Kind, req.RootKind = env.SessionID, env.SessionKey, env.Kind, env.RootKind
	req.Member = env.Member
	req.UserID = env.UserID
	req.Scope, req.LogScope = env.ModeScope, env.LogScope
	req.RootSessionID, req.ChildGoal = env.RunRootSession(), env.ChildGoal
	req.OutsideFrom = GateSources(Outside(env))
	req.Outside = len(req.OutsideFrom) > 0
	if child {
		req.ChildName = childName(env)
	}
}

// childName returns the child name of env. A nil env gives an empty name.
func childName(env *Env) string {
	if env == nil {
		return ""
	}
	return env.ChildName
}
