// Package tools holds the tool interface, the registry with safe dispatch,
// the toolset policy, and the core tools.
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dnwandana/tether-agent/internal/ctxmgr"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
)

// ErrToolError marks an error whose message is meant for the model. Dispatch
// returns the message of such an error without the "tool <name> failed" prefix.
var ErrToolError = errors.New("tool error")

// toolErr returns an error that wraps ErrToolError with a message for the model.
func toolErr(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrToolError, fmt.Sprintf(format, args...))
}

// Tool is one tool that the model can call.
type Tool interface {
	Name() string
	Toolset() string
	Schema() provider.ToolSchema
	ParallelSafe() bool
	Run(ctx context.Context, args json.RawMessage, env *Env) (string, error)
}

// TailRegistry receives each running foreground terminal call that can show its output.
// Start gets a read function: it returns the last bytes of the output, at most 4 KB, and
// true when the bytes start in the middle of the output. The terminal tool calls stop when
// the command ends.
type TailRegistry interface {
	Start(read func() ([]byte, bool)) (stop func())
}

// ChildTimeFunc registers the elapsed time of a tool call of a foreground delegate_task
// child. batch and child name the child, and tool names the tool of the call. The caller
// calls stop when the call ends. It must be safe for concurrent use.
type ChildTimeFunc func(batch uint64, child, tool string) (stop func())

// ToolTimeFunc shows the elapsed time of a running foreground tool call of the main agent.
// tool is the name of the tool. Dispatch calls stop when the call ends. The function and each
// stop must be safe for concurrent use, because a parallel round calls them from several
// goroutines.
type ToolTimeFunc func(tool string) (stop func())

// Env is the per-call context of a tool.
type Env struct {
	SessionID  string
	SessionKey string
	Kind       string
	// RootKind is the kind of the top-level run of a child run, for example "cron" for
	// a child of a cron job. It is empty for a top-level run. Use RunRootKind to read it.
	RootKind string
	Channel  string
	WorkDir  string
	DataDir  string
	Log      *slog.Logger
	Ask      Asker
	Gate     Gate
	Progress ProgressFunc
	// Tail shows the output of a running foreground terminal call. Nil shows no output.
	// Only a turn whose sink shows a tail sets it.
	Tail TailRegistry
	// ChildTime shows the elapsed time of a tool call of a foreground child. Nil
	// shows no time.
	ChildTime ChildTimeFunc
	// ToolTime shows the elapsed time of a running tool call. Nil shows no time. Dispatch
	// calls it only for a tool with TimerShow. Only a turn whose sink shows the time sets it.
	ToolTime ToolTimeFunc
	// Session is the state of the session that lives across turns. Use session() to read
	// it. It is created on first use.
	Session *SessionState
	// Turn is the state of the current turn. Use turn() to read it. ResetTurn clears it
	// in place.
	Turn *TurnState
	// Depth is the depth of the run: 0 for a top-level run, 1 for a child of a top-level
	// run. RunChild sets it before RunTurn, and turnSetup does not touch it.
	Depth int
	// ChildName is the name of the child of the run. It is empty for a top-level run.
	// RunChild sets it before RunTurn, and turnSetup does not touch it.
	ChildName string
	// Todo holds the todo limits of the session. A zero field uses the const.
	Todo TodoLimits
	// ScriptCall is true for a call from an execute_code script. The script reads a
	// successful result as data, so the result gets no note.
	ScriptCall bool
	// ScriptOutside is the outside flag of an execute_code script. The Env copy of each
	// script call holds it, and MarkOutside sets it. Nil for each other call.
	ScriptOutside *atomic.Bool
	// Member is true for the tool context of a member turn. The zero value means owner,
	// so each Env of a member turn must set it.
	Member bool
	// ModeScope is the /mode scope of the chat or the topic of the turn. "" for a cron run.
	ModeScope string
	// LogScope is the scope of the approval log rows. A cron run sets it from the origin chat
	// of its job.
	LogScope string
	// UserID is the user of the inbound message of the turn. A goal turn, an enqueued turn,
	// and a cron run have no user.
	UserID string
	// RootSessionID is the session of the top-level run of a child run. It is empty for a
	// top-level run. Use RunRootSession to read it.
	RootSessionID string
	// ChildGoal is the goal of a subagent run, cut to 2000 characters. The model wrote it, so
	// it gives no permission. It is empty for a top-level run. RunChild sets it.
	ChildGoal string
	// JobName and JobPurpose are the name and the raw prompt of the cron job of the run.
	JobName, JobPurpose string
	// DraftOnly is true for the run of a draft-only cron job and for each of its children.
	DraftOnly bool
	// OwnerForm is true only for a call that the owner sent from the dashboard job form. The
	// cronjob tool then asks nothing.
	OwnerForm bool
	// CheckpointTurn is the checkpoint turn of the run. A foreground child gets the turn of its
	// parent. "" takes no checkpoint.
	CheckpointTurn string
}

// session returns the SessionState of e, and creates it on the first call.
func (e *Env) session() *SessionState {
	stateMu.Lock()
	defer stateMu.Unlock()
	if e.Session == nil {
		e.Session = NewSessionState(e.Todo)
	}
	return e.Session
}

// RunRootKind returns the kind of the top-level run of env: RootKind, or Kind for a
// top-level run.
func (e *Env) RunRootKind() string {
	if e == nil {
		return ""
	}
	if e.RootKind != "" {
		return e.RootKind
	}
	return e.Kind
}

// RunRootSession returns the session of the top-level run of env: RootSessionID, or
// SessionID for a top-level run. A nil env gives "".
func (e *Env) RunRootSession() string {
	if e == nil {
		return ""
	}
	if e.RootSessionID != "" {
		return e.RootSessionID
	}
	return e.SessionID
}

// Question is a question to the user.
type Question struct {
	Text    string
	Choices []string
	Multi   bool
	Timeout time.Duration
}

// Answer is the answer of the user to a Question.
type Answer struct {
	Text    string
	Choices []string
}

// Asker asks the user a question on the channel of the session.
type Asker interface {
	Ask(ctx context.Context, q Question) (Answer, error)
}

// CommandCheck is one shell command for the approval gate. Workdir is the resolved, clean,
// absolute workdir, or "" for no base folder. Path is the PATH value of the child
// environment. Summary is the cleaned description of the model, or "". Secrets holds the
// bound names that the command can get. StagedCredentials holds the credential files that a
// "git add" command stages. StageUnchecked is true when the check of the staged files failed.
type CommandCheck struct {
	Command, Workdir, Path, Summary string
	Secrets                         []string
	StagedCredentials               []string
	StageUnchecked                  bool
}

// PinRequest asks the owner to allow one program for a bound secret, or to allow the
// printed credentials that a command names after the turn read outside content. Name, Path,
// and SHA256 describe the program. Handles and Sources describe the credentials.
// InterpPath and InterpSHA256 describe the "#!" interpreter of the program, when the
// interpreter has no pin too. They are empty for a request with one target.
type PinRequest struct {
	Name, Path, SHA256, Command string
	InterpPath, InterpSHA256    string
	Handles                     []string
	Sources                     []string
}

// JobChangeRequest asks the owner to allow a change of a cron job that needs a card.
type JobChangeRequest struct {
	// Card is security.JobCardScript, security.JobCardDraft, or security.JobCardTarget.
	Card string
	// Body is the text of the code block of the card.
	Body string
}

// SecretQuestion asks the owner for the value of one bound secret. Commands holds the
// bound command prefixes. Reason is the cleaned reason of the model.
type SecretQuestion struct {
	Name     string
	Commands []string
	Reason   string
}

// SecretAsker is an optional interface of Env.Ask. The UI saves the value itself. The
// value never comes back to the tool.
type SecretAsker interface {
	AskSecret(ctx context.Context, q SecretQuestion) (saved bool, err error)
}

// SecretMarks records the bound secrets that got an auth failure.
type SecretMarks interface {
	Mark(ctx context.Context, name string, at time.Time) error
	Clear(ctx context.Context, name string) error
}

// Result is the result of one tool call for the model.
type Result struct {
	Text    string
	IsError bool
	// Outside is true when Text comes from outside the machine. The agent puts it into the
	// untrusted block.
	Outside bool
	// Note is a note of Tether Agent that goes after the untrusted block of an outside result.
	// It is set only when Outside is true. For other results, the note is in Text.
	Note string
	// CheckpointDur is the time of the checkpoint before the call. The duration of the call
	// leaves it out.
	CheckpointDur time.Duration
}

// OutsideRunner is a tool that also reports whether its result holds outside content.
// Dispatch calls RunOutside in place of Run. When the bool is true, Dispatch marks the
// result as outside, also an error result.
type OutsideRunner interface {
	RunOutside(ctx context.Context, args json.RawMessage, env *Env) (string, bool, error)
}

// OutsideNoteRunner is an OutsideRunner that also returns the lines of Tether Agent apart from
// the text of the result. Dispatch calls RunOutsideNote in place of RunOutside. When outside
// is true, text goes into the untrusted block and note follows the block. When outside is
// false, note is empty and text is the full result.
type OutsideNoteRunner interface {
	RunOutsideNote(ctx context.Context, args json.RawMessage, env *Env) (text, note string, outside bool, err error)
}

// RemoteError is an error whose text comes from outside: an MCP error result, an HTTP error
// status, or a page script error. Its text goes into the untrusted block.
type RemoteError struct{ Text string }

// Error returns the remote text.
func (e *RemoteError) Error() string { return e.Text }

// Checkpointer takes a file checkpoint before a tool call that can change files. app sets it,
// so tools does not import the checkpoint package. Before logs its own errors and never stops
// the call. paths holds the resolved path of a write_file or patch call, and nil for any other
// tool.
type Checkpointer interface {
	Before(ctx context.Context, env *Env, tool string, args json.RawMessage, paths []string)
}

// Registry holds the tools by name. It is safe for concurrent use: /reload-mcp
// changes the MCP tools while turns read the registry.
type Registry struct {
	mu    sync.RWMutex
	tools map[string]Tool
	cp    Checkpointer
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{tools: map[string]Tool{}}
}

// SetCheckpointer sets the checkpointer that Dispatch calls before each call with a
// checkpoint turn. nil turns the checkpoints off.
func (r *Registry) SetCheckpointer(c Checkpointer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cp = c
}

// checkpoint calls the checkpointer and returns its time. It does nothing when the call has
// no checkpoint turn or the registry has no checkpointer. A panic in the checkpointer is
// logged, and the call goes on.
func (r *Registry) checkpoint(ctx context.Context, env *Env, name string, args json.RawMessage) (d time.Duration) {
	if env.CheckpointTurn == "" {
		return 0
	}
	r.mu.RLock()
	c := r.cp
	r.mu.RUnlock()
	if c == nil {
		return 0
	}
	start := time.Now()
	defer func() {
		d = time.Since(start)
		if p := recover(); p != nil {
			log := env.Log
			if log == nil {
				log = slog.Default()
			}
			log.Warn("tools: the checkpoint failed, so the call runs with no checkpoint", "tool", name, "panic", fmt.Sprint(p))
		}
	}()
	var paths []string
	if name == "write_file" || name == "patch" {
		var a struct {
			Path string `json:"path"`
		}
		if json.Unmarshal(args, &a) == nil && a.Path != "" {
			paths = []string{resolvePath(env, a.Path)}
		}
	}
	c.Before(ctx, env, name, args, paths)
	return d
}

// Register adds t. It panics on a duplicate name, because a duplicate at
// startup is a programming error. Use Replace for a name that can exist.
func (r *Registry) Register(t Tool) {
	name := t.Name()
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.tools[name]; ok {
		panic(fmt.Sprintf("tools: tool %q is registered two times", name))
	}
	r.tools[name] = t
}

// Unregister removes the tool with the given name. It reports whether the tool
// was in the registry.
func (r *Registry) Unregister(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.tools[name]
	delete(r.tools, name)
	return ok
}

// Replace removes the tools named in remove and then adds the tools in add, in
// one step. A reader sees the old set or the new set, never a part of the
// change. Replace does not add a tool whose name is still in the registry. It
// returns the names of these tools, in the order of add.
func (r *Registry) Replace(remove []string, add []Tool) (skipped []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, name := range remove {
		delete(r.tools, name)
	}
	for _, t := range add {
		name := t.Name()
		if _, ok := r.tools[name]; ok {
			skipped = append(skipped, name)
			continue
		}
		r.tools[name] = t
	}
	return skipped
}

// Get returns the tool with the given name.
func (r *Registry) Get(name string) (Tool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.tools[name]
	return t, ok
}

// All returns all tools, sorted by name. The slice is a copy, so a later
// change of the registry does not change it.
func (r *Registry) All() []Tool {
	r.mu.RLock()
	out := make([]Tool, 0, len(r.tools))
	for _, t := range r.tools {
		out = append(out, t)
	}
	r.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out
}

// Dispatch runs the tool name with args. A nil visible map makes no tool
// visible. Dispatch never panics. Each failure becomes an error Result with
// a text that names the cause. The text is always valid UTF-8.
func (r *Registry) Dispatch(ctx context.Context, name string, args json.RawMessage, env *Env, visible map[string]bool) (res Result) {
	// The lock covers only the lookup. A long tool call does not block a reload.
	t, ok := r.Get(name)
	if !ok {
		return Result{Text: fmt.Sprintf("unknown tool %q", name), IsError: true}
	}
	if !visible[name] {
		return Result{Text: fmt.Sprintf("tool %q is not available in this session", name), IsError: true}
	}
	if len(strings.TrimSpace(string(args))) == 0 {
		args = json.RawMessage(`{}`)
	}
	if !json.Valid(args) {
		return Result{Text: fmt.Sprintf("tool %s: invalid JSON arguments", name), IsError: true}
	}
	if env == nil {
		env = &Env{}
	}
	// The time of the checkpoint stays in the result, also when the panic result replaces it.
	// This defer runs after the recover below, because it is registered first.
	var cpDur time.Duration
	defer func() { res.CheckpointDur = cpDur }()
	defer func() {
		if p := recover(); p != nil {
			log := env.Log
			if log == nil {
				log = slog.Default()
			}
			log.Error("tool panic", "tool", name, "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
			res = Result{Text: fmt.Sprintf("tool %s failed: internal error", name), IsError: true}
		}
	}()
	if env.ModeScope != "" && !ReadOnlyAllowed(t, args) {
		mode, err := GateOf(env).ModeCheck(ctx, env.ModeScope)
		if err != nil {
			// Closed toward read-only: refuse and log one line.
			if env.Log != nil {
				env.Log.Warn("tools: cannot read the mode, so the call is refused", "scope", env.ModeScope, "err", err)
			}
		}
		if err != nil || mode == security.ModeReadOnly {
			return Result{Text: readOnlyRefusal(t, args), IsError: true}
		}
	}
	// The run hides these tools. This check is a second barrier for a caller that did not hide them.
	if env.DraftOnly && !DraftOnlyAllowed(t) {
		return Result{Text: draftOnlyRefusal(name), IsError: true}
	}
	// The check runs under the recover. A panic result replaces the whole
	// result, so it gets no note.
	note := argsNote(name, t, args, env)
	// The checkpoint runs after the read-only check and before the tool. The approval gate of
	// a command runs inside t.Run, so a denied command leaves one unused checkpoint.
	cpDur = r.checkpoint(ctx, env, name, args)
	// The time covers the whole call, also an approval wait inside the tool. execute_code runs
	// through RunOutsideNote, so the start comes before the three-way branch.
	if env.ToolTime != nil && TimerOf(name) == TimerShow {
		defer env.ToolTime(name)()
	}
	var (
		out     string
		err     error
		flagged bool
		// hostNote holds the lines that the host wrote, apart from the text of the tool.
		hostNote string
	)
	if nr, ok := t.(OutsideNoteRunner); ok {
		out, hostNote, flagged, err = nr.RunOutsideNote(ctx, args, env)
	} else if or, ok := t.(OutsideRunner); ok {
		out, flagged, err = or.RunOutside(ctx, args, env)
	} else {
		out, err = t.Run(ctx, args, env)
	}
	countTool(env, name)
	noteOutside(name, t, args, env, err)
	var remote *RemoteError
	outside := flagged || (!env.ScriptCall && IsOutsideTool(name) && (err == nil || errors.As(err, &remote)))
	if err != nil {
		text := errorText(name, err)
		if outside {
			return Result{Text: ctxmgr.SanitizeUTF8(text), IsError: true, Outside: true, Note: withNote(hostNote, note)}
		}
		return Result{Text: ctxmgr.SanitizeUTF8(withNote(text, note)), IsError: true}
	}
	if env.ScriptCall {
		note = ""
	}
	if outside {
		return Result{Text: ctxmgr.SanitizeUTF8(out), Outside: true, Note: withNote(hostNote, note)}
	}
	return Result{Text: ctxmgr.SanitizeUTF8(withNote(withNote(out, hostNote), note))}
}

// argsNote checks the top-level keys of args against the schema of t. For
// unknown keys, it writes a Warn line with the key names and returns the note
// for the model. The Warn line never holds an argument value.
func argsNote(name string, t Tool, args json.RawMessage, env *Env) string {
	unknown, known, ok := unknownArgs(args, t.Schema().Parameters)
	if !ok || len(unknown) == 0 {
		return ""
	}
	log := env.Log
	if log == nil {
		log = slog.Default()
	}
	log.Warn("tools: the call has unknown arguments", "tool", name, "keys", strings.Join(unknown, ","))
	return unknownArgsNote(unknown, known)
}

// withNote adds note to text after one blank line. An empty text gets the note
// alone.
func withNote(text, note string) string {
	switch {
	case note == "":
		return text
	case text == "":
		return note
	}
	return text + "\n\n" + note
}

// errorText returns the model text for err from the tool name.
func errorText(name string, err error) string {
	msg := err.Error()
	if errors.Is(err, ErrToolError) {
		msg = strings.TrimPrefix(msg, ErrToolError.Error()+": ")
		if strings.TrimSpace(msg) == "" || msg == ErrToolError.Error() {
			msg = fmt.Sprintf("tool %s failed", name)
		}
		return ctxmgr.SanitizeUTF8(msg)
	}
	if strings.TrimSpace(msg) == "" {
		msg = "unknown error"
	}
	return ctxmgr.SanitizeUTF8(fmt.Sprintf("tool %s failed: %s", name, msg))
}

// decodeArgs decodes the JSON arguments of a call into v. A bad shape is an
// error for the model.
func decodeArgs(raw json.RawMessage, v any) error {
	if len(strings.TrimSpace(string(raw))) == 0 {
		raw = json.RawMessage(`{}`)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return toolErr("invalid arguments: %v", err)
	}
	return nil
}
