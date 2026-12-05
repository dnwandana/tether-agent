package tools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
)

// defaultMaxOutputBytes is the in-memory capture limit of one command. The
// agent loop truncates the result further and spills the full capture.
const defaultMaxOutputBytes = 8 << 20

// tailReadBytes is the size of the output tail that a TailRegistry reads.
const tailReadBytes = 4 << 10

// waitDelay is the time that Exec waits for the output pipes to close after
// bash exits. A child that bash left in the background can hold the pipes open.
const waitDelay = 2 * time.Second

// TerminalTool is the terminal tool.
type TerminalTool struct {
	// DefaultTimeout applies when the call gives no timeout_s.
	DefaultTimeout time.Duration
	// DotEnv holds the .env values. ChildEnv removes these names from the child.
	DotEnv map[string]string
	// Passthrough returns the secret names that the child may keep. It may be nil.
	Passthrough func(env *Env) []string
	// SpillDir is the folder for the logs of background commands (cache/spill).
	SpillDir string
	// MaxOutputBytes limits the captured output. Zero uses 8 MiB. Exec keeps
	// the head and the tail and drops the middle.
	MaxOutputBytes int
	// InGateway is true in the gateway process. The child then gets GatewayEnv,
	// except in a run that cron started.
	InGateway bool
	// Procs records the background processes of each session. Nil records nothing.
	Procs *ProcRegistry
	// Bound maps each bound secret name to its command prefixes (exec_secrets). Nil binds no name.
	Bound map[string][]string
	// Store holds the .env values. A bound value comes from it only. Nil uses DotEnv and gives
	// no bound secret.
	Store *security.DotEnvStore
	// Pins holds the programs that the owner allowed for each bound secret. Nil allows no program.
	Pins *security.PinStore
	// Marks records the bound secrets that got an auth failure. Nil records nothing.
	Marks SecretMarks
	// Handles holds the handles of credentials that a result printed. A command that names
	// a handle gets its value. Nil gives no handle.
	Handles *security.Handles
}

// GatewayEnv is the environment line that a child of the gateway gets. A script
// can restart the gateway out of sight of the block rules, and "tether update"
// reads this variable to refuse.
const GatewayEnv = "TETHER_GATEWAY=1"

type execArgs struct {
	Command    string `json:"command"`
	TimeoutS   int    `json:"timeout_s"`
	Workdir    string `json:"workdir"`
	Background bool   `json:"background"`
	// Description is the summary for the approval message. It is model text, so
	// Run cleans it before the gate gets it.
	Description string `json:"description"`
}

// Name returns "terminal".
func (t *TerminalTool) Name() string { return "terminal" }

// Toolset returns the terminal toolset.
func (t *TerminalTool) Toolset() string { return SetTerminal }

// ParallelSafe returns false, because commands can change shared state.
func (t *TerminalTool) ParallelSafe() bool { return false }

// Schema returns the tool schema for the model.
func (t *TerminalTool) Schema() provider.ToolSchema {
	return provider.ToolSchema{
		Name: "terminal",
		Description: "Run a shell command with bash -c on the host. The result is stdout and stderr together, " +
			"followed by the exit code when it is not 0. Set background to true for servers and long jobs: " +
			"the tool then returns the pid and a log path at once. Read the log with read_file and stop the process with kill.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "command": {"type": "string", "description": "The shell command to run."},
    "timeout_s": {"type": "integer", "description": "The timeout in seconds. The default is ` + strconv.Itoa(int(t.defaultTimeout().Seconds())) + `."},
    "workdir": {"type": "string", "description": "The working folder. A relative path starts at the session working folder."},
    "background": {"type": "boolean", "description": "Start the command in the background and return its pid and log path at once."},
    "description": {"type": "string", "description": "One short sentence for the user that tells what the command does, for example \"Check that 6 Solana addresses use only base58 characters.\" The approval message shows it."}
  },
  "required": ["command"]
}`),
	}
}

func (t *TerminalTool) defaultTimeout() time.Duration {
	if t.DefaultTimeout > 0 {
		return t.DefaultTimeout
	}
	return 120 * time.Second
}

// Run runs the command of the call.
func (t *TerminalTool) Run(ctx context.Context, raw json.RawMessage, env *Env) (string, error) {
	var a execArgs
	if err := decodeArgs(raw, &a); err != nil {
		return "", err
	}
	if strings.TrimSpace(a.Command) == "" {
		return "", toolErr("command is required")
	}
	// The gate runs before each start, also in background mode. With no gate, the
	// command does not run (fail closed).
	if env == nil || env.Gate == nil {
		return "", toolErr("approval gate missing: terminal cannot run a command without the approval gate")
	}
	// Resolve the folder and the PATH one time, so the gate and the run use the same values.
	dir, err := resolveWorkdir(env, a.Workdir)
	if err != nil {
		return "", err
	}
	plan := t.planSecrets(env, a.Command)
	check := CommandCheck{
		Command: a.Command, Workdir: dir, Path: envPath(t.childEnv(env, nil)),
		Summary: security.CleanSummary(a.Description), Secrets: plan.names(),
	}
	check.StagedCredentials, check.StageUnchecked = StagedCredentials(ctx, security.ReadCommand(a.Command), dir)
	if err := env.Gate.CheckCommand(ctx, env, check); err != nil {
		return "", toolErr("%s", err.Error())
	}
	// The pin check runs after the gate, so a denied command never asks for a pin.
	bound, given, lines := t.giveSecrets(ctx, env, plan, a.Command, dir, check.Path)
	if a.Background {
		out, err := t.startBackground(env, a.Command, dir, bound, given)
		if err != nil {
			return "", err
		}
		return withLines(out, lines), nil
	}
	timeout := t.defaultTimeout()
	if a.TimeoutS > 0 {
		timeout = time.Duration(a.TimeoutS) * time.Second
	}
	out, code, err := t.execIn(ctx, env, a.Command, dir, timeout, bound)
	if err != nil {
		return out, err
	}
	if note := t.afterRun(ctx, given, code, out); note != "" {
		lines = append(lines, note)
	}
	return withLines(out, lines), nil
}

// Exec runs command with bash -c in its own process group and waits for it.
// The output is stdout and stderr in one buffer, followed by
// "[exit code: N]" when N is not 0. A timeout kills the whole process group
// and adds "[timed out after Ns]". The exit code is -1 after a timeout or a
// signal. Exec returns an error when the command cannot start or when ctx
// ends before the command.
func (t *TerminalTool) Exec(ctx context.Context, env *Env, command, workdir string, timeout time.Duration) (output string, exitCode int, err error) {
	dir, err := resolveWorkdir(env, workdir)
	if err != nil {
		return "", -1, err
	}
	return t.execIn(ctx, env, command, dir, timeout, nil)
}

// execIn runs command in dir, which resolveWorkdir already resolved, and gives it the values
// of bound. See Exec.
func (t *TerminalTool) execIn(ctx context.Context, env *Env, command, dir string, timeout time.Duration, bound map[string]string) (output string, exitCode int, err error) {
	buf := newCapBuffer(t.MaxOutputBytes)
	cmd := exec.Command("bash", "-c", command)
	cmd.Dir = dir
	cmd.Env = t.childEnv(env, bound)
	cmd.Stdout = buf
	cmd.Stderr = buf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = waitDelay
	if err := cmd.Start(); err != nil {
		return "", -1, toolErr("cannot start bash: %v", err)
	}
	pgid := cmd.Process.Pid
	// A reader of the tail sees the output while the command runs. The read is a short
	// copy under the buffer lock, and execIn itself starts no timer for it.
	if env != nil && env.Tail != nil {
		stop := env.Tail.Start(func() ([]byte, bool) { return buf.TailBytes(tailReadBytes) })
		defer stop()
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	if timeout <= 0 {
		timeout = t.defaultTimeout()
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	var waitErr error
	timedOut := false
	select {
	case waitErr = <-done:
	case <-timer.C:
		timedOut = true
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		waitErr = <-done
	case <-ctx.Done():
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		<-done
		return buf.String(), -1, fmt.Errorf("command stopped: %w", ctx.Err())
	}

	var notes []string
	exitCode = 0
	if cmd.ProcessState != nil {
		exitCode = cmd.ProcessState.ExitCode()
	}
	switch {
	case timedOut:
		exitCode = -1
		notes = append(notes, fmt.Sprintf("[timed out after %s]", formatSeconds(timeout)))
	case exitCode == -1:
		if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			notes = append(notes, fmt.Sprintf("[killed by signal %s]", ws.Signal()))
		} else if waitErr != nil && !errors.Is(waitErr, exec.ErrWaitDelay) {
			notes = append(notes, fmt.Sprintf("[wait failed: %v]", waitErr))
		}
	case exitCode != 0:
		notes = append(notes, fmt.Sprintf("[exit code: %d]", exitCode))
	}
	return captureText(buf, notes...), exitCode, nil
}

// startBackground starts command in a new session with its output in
// SpillDir/bg-<pid>.log, and returns the pid and the log path as JSON. A
// goroutine reaps the process and records its exit in Procs. dir is a resolved workdir. It gives
// the command the values of bound. When given is not empty, the reap goroutine calls afterRun
// with the exit code and the last 4 KB of the log.
func (t *TerminalTool) startBackground(env *Env, command, dir string, bound map[string]string, given []string) (string, error) {
	spill := t.SpillDir
	if spill == "" && env != nil && env.DataDir != "" {
		spill = filepath.Join(env.DataDir, "cache", "spill")
	}
	if spill == "" {
		return "", toolErr("background mode needs a spill folder, and none is configured")
	}
	if err := os.MkdirAll(spill, 0o700); err != nil {
		return "", toolErr("cannot create the spill folder %s: %v", spill, err)
	}
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	tmpPath := filepath.Join(spill, "bg-start-"+hex.EncodeToString(rnd[:])+".log")
	logFile, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", toolErr("cannot create the log file: %v", err)
	}
	// The child gets its own copy of the log descriptor and no other parent
	// descriptor, so it never holds the stdout or stderr of the agent open.
	cmd := exec.Command("bash", "-c", command)
	cmd.Dir = dir
	cmd.Env = t.childEnv(env, bound)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	startErr := cmd.Start()
	logFile.Close()
	if startErr != nil {
		os.Remove(tmpPath)
		return "", toolErr("cannot start bash: %v", startErr)
	}
	pid := cmd.Process.Pid
	logPath := filepath.Join(spill, fmt.Sprintf("bg-%d.log", pid))
	if err := os.Rename(tmpPath, logPath); err != nil {
		logPath = tmpPath
	}
	if t.Procs != nil {
		sessionID := ""
		if env != nil {
			sessionID = env.SessionID
		}
		t.Procs.Add(sessionID, pid, command, logPath, time.Now())
	}
	go func() {
		_ = cmd.Wait()
		code := -1
		if cmd.ProcessState != nil {
			code = cmd.ProcessState.ExitCode()
		}
		if len(given) > 0 {
			t.afterRun(context.Background(), given, code, tailFile(logPath, authTailBytes))
		}
		if t.Procs != nil {
			t.Procs.Exit(pid, code, time.Now())
		}
	}()
	b, _ := json.Marshal(struct {
		PID     int    `json:"pid"`
		LogPath string `json:"log_path"`
	}{pid, logPath})
	return string(b), nil
}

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
	return g.Gate.CheckScript(ctx, req, g.Prompter)
}

// AskPermission asks the user about one permission request of a coding agent through
// Gate.AskACP. It sets the session fields of req from env. It does not set ChildName,
// because a coding agent is not a delegate_task child.
func (g GateApprover) AskPermission(ctx context.Context, env *Env, req security.ApprovalRequest) (security.Scope, error) {
	if g.Gate == nil {
		return security.ScopeDeny, errors.New("approval gate missing: the coding agent cannot get an approval without the approval gate")
	}
	req.Tool = "acp:" + acpAgent(req.PatternID)
	applyEnv(&req, env, false)
	if strings.HasSuffix(req.PatternID, ":execute") {
		dir := req.Workdir
		if dir == "" && env != nil {
			dir = env.WorkDir
		}
		req.StagedCredentials, req.StageUnchecked = StagedCredentials(ctx, security.ReadCommand(req.Command), dir)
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
		HandleNames: r.Handles, OutsideSources: r.Sources,
	}
	applyEnv(&req, env, true)
	return g.Gate.AskPin(ctx, req, g.ownerOr())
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

// ModeCheck returns the /mode value of scope from the gate, and the query error. A nil gate
// gives "" (guarded) and no error.
func (g GateApprover) ModeCheck(ctx context.Context, scope string) (string, error) {
	if g.Gate == nil {
		return "", nil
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

// SessionResetter is an Approver that can remove the session answers of a run.
type SessionResetter interface {
	ResetSession(sessionID string)
}

// applyEnv sets the session fields of req from env. child true also sets ChildName. A nil env
// changes nothing.
func applyEnv(req *security.ApprovalRequest, env *Env, child bool) {
	if env == nil {
		return
	}
	req.SessionID, req.SessionKey, req.Kind, req.RootKind = env.SessionID, env.SessionKey, env.Kind, env.RootKind
	req.Member = env.Member
	req.Scope, req.LogScope = env.ModeScope, env.LogScope
	if child {
		req.ChildName = childName(env)
	}
}

// childName returns the child name in env.Values. Parallel-safe tools can change
// env.Values at the same time, so the read holds valuesMu.
func childName(env *Env) string {
	valuesMu.Lock()
	defer valuesMu.Unlock()
	name, _ := env.Values[childNameKey].(string)
	return name
}

// childNameKey is the Env.Values key of the child name (agent.ChildNameKey).
const childNameKey = "child_name"

// childEnv returns the environment for a child process, without secrets, plus the values of bound.
func (t *TerminalTool) childEnv(env *Env, bound map[string]string) []string {
	var pass []string
	if t.Passthrough != nil {
		pass = t.Passthrough(env)
	}
	dotenv := t.DotEnv
	if t.Store != nil {
		dotenv = t.Store.Snapshot()
	}
	out := security.ChildEnvBound(os.Environ(), dotenv, pass, bound)
	if t.InGateway && env.RunRootKind() != "cron" {
		out = append(out, GatewayEnv)
	}
	return out
}

// acpAgent returns the agent name of an "acp:<agent>:<session>:<kind>" pattern ID.
func acpAgent(patternID string) string {
	parts := strings.Split(patternID, ":")
	if len(parts) > 1 {
		return parts[1]
	}
	return ""
}

// envPath returns the value of the last "PATH=" entry of environ.
func envPath(environ []string) string {
	path := ""
	for _, e := range environ {
		if v, ok := strings.CutPrefix(e, "PATH="); ok {
			path = v
		}
	}
	return path
}

// resolveWorkdir returns the clean, absolute folder for a command. A relative workdir
// starts at env.WorkDir. An empty workdir is env.WorkDir, or "" when env has no base folder.
func resolveWorkdir(env *Env, workdir string) (string, error) {
	var dir string
	if workdir == "" {
		if env == nil || env.WorkDir == "" {
			return "", nil
		}
		dir = filepath.Clean(env.WorkDir)
		if abs, err := filepath.Abs(dir); err == nil {
			dir = abs
		}
	} else {
		dir = resolvePath(env, expandHome(workdir))
	}
	info, err := os.Stat(dir)
	if err != nil {
		return "", toolErr("workdir %s does not exist", dir)
	}
	if !info.IsDir() {
		return "", toolErr("workdir %s is not a folder", dir)
	}
	return dir, nil
}

// appendNote adds note on its own line.
func appendNote(b *strings.Builder, note string) {
	if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
		b.WriteByte('\n')
	}
	b.WriteString(note)
}

// captureText returns the text of a finished command: the kept output, each note on its own
// line, and "[no output]" when both are empty.
func captureText(buf *capBuffer, notes ...string) string {
	var b strings.Builder
	b.Grow(buf.Len() + 64)
	buf.appendTo(&b)
	for _, n := range notes {
		appendNote(&b, n)
	}
	if b.Len() == 0 {
		b.WriteString("[no output]")
	}
	return b.String()
}

// failNoteLines is the number of non-empty lines at the end of a terminal result that
// CommandFailed checks. execIn adds the note of a failed command at the end of the output,
// and the notes of the secrets can come after it.
const failNoteLines = 3

// CommandFailed reports whether the last lines of the result text of a terminal call have
// a note of a failed command: an exit code that is not 0, a timeout, or a kill by a signal.
// It checks only the last failNoteLines non-empty lines, so a note line in the output of
// the command itself, for example in a printed log, does not count. An error result is a
// failure too, but the caller checks that.
func CommandFailed(text string) bool {
	rest := text
	for checked := 0; checked < failNoteLines && rest != ""; {
		i := strings.LastIndexByte(rest, '\n')
		line := strings.TrimSpace(rest[i+1:])
		rest = rest[:max(i, 0)]
		if line == "" {
			continue
		}
		checked++
		if failNote(line) {
			return true
		}
	}
	return false
}

// failNote reports whether line is the note of a failed command.
func failNote(line string) bool {
	if rest, ok := strings.CutPrefix(line, "[exit code: "); ok {
		num, ok := strings.CutSuffix(rest, "]")
		if !ok {
			return false
		}
		v, err := strconv.Atoi(num)
		return err == nil && v != 0
	}
	return strings.HasSuffix(line, "]") &&
		(strings.HasPrefix(line, "[timed out after ") || strings.HasPrefix(line, "[killed by signal "))
}

// formatSeconds returns d as whole seconds, for example "1s".
func formatSeconds(d time.Duration) string {
	return strconv.FormatInt(int64(d.Round(time.Second)/time.Second), 10) + "s"
}

// capBuffer is a thread-safe writer that keeps the first and the last bytes
// of the output and counts the dropped bytes between them.
type capBuffer struct {
	mu      sync.Mutex
	headMax int
	tailMax int
	head    []byte
	tail    []byte // ring buffer
	tailPos int
	tailLen int
	dropped int64
}

func newCapBuffer(max int) *capBuffer {
	if max <= 0 {
		max = defaultMaxOutputBytes
	}
	return &capBuffer{headMax: max / 2, tailMax: max - max/2}
}

// Write keeps p in the head until the head is full, then in the tail ring. The ring part
// goes in with at most two copy calls, and the drop count is the same as for one step for each byte.
func (c *capBuffer) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(p)
	if room := c.headMax - len(c.head); room > 0 {
		k := min(room, len(p))
		c.head = append(c.head, p[:k]...)
		p = p[k:]
	}
	if len(p) == 0 || c.tailMax == 0 {
		c.dropped += int64(len(p))
		return n, nil
	}
	if c.tail == nil {
		c.tail = make([]byte, c.tailMax)
	}
	if len(p) > c.tailMax {
		c.dropped += int64(len(p) - c.tailMax)
		p = p[len(p)-c.tailMax:]
	}
	c.dropped += int64(max(0, c.tailLen+len(p)-c.tailMax))
	c.tailLen = min(c.tailLen+len(p), c.tailMax)
	// One copy fills the ring up to its end. A second copy wraps the rest to the start.
	m := copy(c.tail[c.tailPos:], p)
	copy(c.tail, p[m:])
	c.tailPos = (c.tailPos + len(p)) % c.tailMax
	return n, nil
}

// TailBytes returns a copy of the last n bytes of the kept output. The bool is true when
// bytes come before the returned bytes. After a drop, only the ring gives bytes, because
// a gap lies between the head and the ring. It copies only the returned bytes, because it
// runs under the lock that Write also takes.
func (c *capBuffer) TailBytes(n int) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	kept := c.tailLen
	if c.dropped == 0 {
		kept += len(c.head)
	}
	k := max(min(n, kept), 0)
	mid := k < kept || c.dropped > 0
	if k == 0 {
		return nil, mid
	}
	out := make([]byte, k)
	// The ring gives the last bytes. The head gives the rest, and only with no drop.
	fromRing := min(k, c.tailLen)
	fromHead := k - fromRing
	copy(out, c.head[len(c.head)-fromHead:])
	if fromRing > 0 {
		// The ring ends before tailPos, so its last fromRing bytes start here.
		start := (c.tailPos - fromRing + c.tailMax) % c.tailMax
		m := copy(out[fromHead:], c.tail[start:min(start+fromRing, c.tailMax)])
		copy(out[fromHead+m:], c.tail[:fromRing-m])
	}
	return out, mid
}

// String returns the kept output, with a note in place of the dropped bytes.
func (c *capBuffer) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var b strings.Builder
	b.Grow(c.lenLocked())
	c.appendLocked(&b)
	return b.String()
}

// appendTo adds the text of String to b. Its name is not WriteTo, because go vet requires the
// io.WriterTo signature for that name.
func (c *capBuffer) appendTo(b *strings.Builder) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.appendLocked(b)
}

// Len returns the length of the text that String gives.
func (c *capBuffer) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lenLocked()
}

// droppedNote returns the note for the dropped bytes.
func (c *capBuffer) droppedNote() string {
	return fmt.Sprintf("\n[… %d bytes of output omitted …]\n", c.dropped)
}

// lenLocked is Len for a caller that holds c.mu.
func (c *capBuffer) lenLocked() int {
	n := len(c.head) + c.tailLen
	if c.dropped > 0 {
		n += len(c.droppedNote())
	}
	return n
}

// appendLocked is appendTo for a caller that holds c.mu.
func (c *capBuffer) appendLocked(b *strings.Builder) {
	b.Write(c.head)
	if c.dropped > 0 {
		b.WriteString(c.droppedNote())
	}
	if c.tailLen > 0 {
		start := (c.tailPos - c.tailLen + c.tailMax) % c.tailMax
		if start+c.tailLen <= c.tailMax {
			b.Write(c.tail[start : start+c.tailLen])
		} else {
			b.Write(c.tail[start:])
			b.Write(c.tail[:c.tailLen-(c.tailMax-start)])
		}
	}
}
