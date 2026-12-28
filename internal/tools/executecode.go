package tools

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"text/template"
	"time"
	"unicode/utf8"

	"github.com/dnwandana/tether-agent/internal/hostos"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
)

// The defaults of execute_code. They follow the limits of the Hermes tool of the same name.
const (
	defaultScriptTimeoutS = 300
	defaultScriptStdout   = 50000
	// scriptStderrMax limits the stderr text that a failed script returns.
	scriptStderrMax = 10000
	// maxSockPath keeps the socket path below the sun_path limit (104 bytes on macOS).
	maxSockPath = 100
	// defaultMaxPauseS limits the paused time of one script, in seconds. It is the default of
	// approvals.timeout_s.
	defaultMaxPauseS = 600
	// clockRecheck is the shortest wait of the clock loop of a script.
	clockRecheck = 100 * time.Millisecond
)

//go:embed tether_tools.py.tmpl
var tetherToolsTmpl string

var stubTemplate = template.Must(template.New("tether_tools.py").Parse(tetherToolsTmpl))

// ExecuteCodeTool is the execute_code tool, like the Hermes tool of the same name. It runs a Python
// script that can call some tools through the tether_tools module. Only the stdout of the
// script returns to the model.
type ExecuteCodeTool struct {
	Reg *Registry
	// ScratchRoot is the folder for the scratch folders of the runs (<data>/cache).
	ScratchRoot string
	// TimeoutS is the maximum run time (300). MaxCalls limits the tool calls of one script
	// (50). MaxStdout limits the returned stdout in bytes (50,000). Zero uses the default.
	TimeoutS, MaxCalls, MaxStdout int
	// MaxStderrChars limits the stderr text of a failed script. Zero uses scriptStderrMax.
	MaxStderrChars int
	// Concurrency limits the tool calls of one script that run at the same time. Zero or less
	// means 4. app passes max(agent.tool_concurrency, 1).
	Concurrency int
	// MaxPauseS limits the time, in seconds, that the approval prompts of one script do not count
	// against the timeout. Zero or less means 600. app passes approvals.timeout_s.
	MaxPauseS int
	// Callable is code_execution.callable: CallableCore or CallableAll. Empty means CallableCore.
	Callable string
	// CodeCalls gets one row for each tool call of a script. Nil writes no row.
	CodeCalls CodeCallLog
	// Redactor masks the known secrets in the args of a row. app gives it the redactor of
	// the approval gate.
	Redactor *security.Redactor
	// Python is the python3 program (exec.LookPath("python3")). Empty refuses each call.
	Python string
	// DotEnv holds the .env values. The script gets no secret.
	DotEnv map[string]string
	// Passthrough returns the secret names that the script may keep. It may be nil.
	Passthrough func(env *Env) []string
	// InGateway is true in the gateway process. The script then gets GatewayEnv,
	// except in a run that cron started.
	InGateway bool
}

type executeCodeArgs struct {
	Code     string `json:"code"`
	TimeoutS int    `json:"timeout_s"`
	// Description is the summary for the approval message. It is model text, so
	// Run cleans it before the gate gets it.
	Description string `json:"description"`
}

const callableAllNote = "The MCP tools of this session are callable too. In a function name, each character that Python does not accept becomes '_'."

// callableText returns the sentence of the description that lists the callable tools. It reads
// only the two slices in their declared order, because the schema bytes are part of the cached
// prompt prefix.
func (t ExecuteCodeTool) callableText() string {
	names := coreCallableOrder
	if t.Callable == CallableAll {
		names = slices.Concat(coreCallableOrder, allCallableOrder)
	}
	text := "The callable tools are " + strings.Join(names, ", ") + ", when they are available in this session."
	if t.Callable == CallableAll {
		text += " " + callableAllNote
	}
	return text
}

// Name returns "execute_code".
func (t ExecuteCodeTool) Name() string { return "execute_code" }

// Toolset returns the code_execution toolset.
func (t ExecuteCodeTool) Toolset() string { return SetCodeExecution }

// ParallelSafe returns false, because a script can change shared state.
func (t ExecuteCodeTool) ParallelSafe() bool { return false }

// Schema returns the tool schema for the model.
func (t ExecuteCodeTool) Schema() provider.ToolSchema {
	timeout := positiveOr(t.TimeoutS, defaultScriptTimeoutS)
	return provider.ToolSchema{
		Name: "execute_code",
		Description: "Run a Python script that calls tools in a loop, and get back only what the script prints. " +
			"Use it for mechanical multi-step work: many fetches, file edits in a loop, or filtering large tool output. " +
			"The intermediate tool results never enter your context.\n\n" +
			"Import the tools from the tether_tools module, for example:\n" +
			"  from tether_tools import web_fetch, ToolError\n" +
			"  page = web_fetch(urls=['https://example.com'])\n" +
			"Each function takes the same arguments as the tool, returns the result text, and raises ToolError " +
			"when the call fails. " + t.callableText() + "\n\n" +
			"Helpers: call(tool, **args) parses a JSON result, attempt(tool, **args) returns a ToolResult and never raises, " +
			"and parallel([(tool, args), ...]) runs independent calls at the same time.\n\n" +
			fmt.Sprintf("LIMITS: %d s, %d tool calls (up to %d at a time), and %d bytes of stdout. The time at an approval prompt does not count. The script runs in a scratch folder "+
				"without secrets in its environment. Print only the result that you need.",
				timeout, positiveOr(t.MaxCalls, defaultRPCMaxCalls), positiveOr(t.Concurrency, defaultRPCConcurrency), positiveOr(t.MaxStdout, defaultScriptStdout)),
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "code": {"type": "string", "description": "The Python 3 script."},
    "timeout_s": {"type": "integer", "description": "The timeout in seconds. The maximum and the default is ` + fmt.Sprint(timeout) + `."},
    "description": {"type": "string", "description": "One short sentence for the user that tells what the script does, for example \"Check that 6 Solana addresses use only base58 characters.\" The approval message shows it."}
  },
  "required": ["code"]
}`),
	}
}

// timeout returns the run time limit for the requested timeout_s. A value above TimeoutS
// is clamped.
func (t ExecuteCodeTool) timeout(requested int) time.Duration {
	limit := positiveOr(t.TimeoutS, defaultScriptTimeoutS)
	if requested <= 0 || requested > limit {
		requested = limit
	}
	return time.Duration(requested) * time.Second
}

// RunOutside runs RunOutsideNote and joins the text and the note into one text.
func (t ExecuteCodeTool) RunOutside(ctx context.Context, raw json.RawMessage, env *Env) (string, bool, error) {
	text, note, outside, err := t.RunOutsideNote(ctx, raw, env)
	if note != "" {
		text += "\n" + note
	}
	return text, outside, err
}

// RunOutsideNote checks the script with the approval gate and runs it. outside is true when an
// inner call read outside content, or when the script text names a network module. Then text
// holds only what the script wrote, and note holds the lines of the host.
func (t ExecuteCodeTool) RunOutsideNote(ctx context.Context, raw json.RawMessage, env *Env) (text, note string, outside bool, err error) {
	var a executeCodeArgs
	if err := decodeArgs(raw, &a); err != nil {
		return "", "", false, err
	}
	if strings.TrimSpace(a.Code) == "" {
		return "", "", false, toolErr("code is required")
	}
	if t.Python == "" {
		return "", "", false, toolErr("python3 is not installed, so execute_code cannot run. Use the tools directly")
	}
	// A script can start processes without the terminal tool, so the gate checks the whole
	// script text with one approval for each script. With no gate, the script does not run (fail closed). The script gate gets no workdir,
	// because the run folder is made after the gate and has a random name.
	if env == nil || env.Gate == nil {
		return "", "", false, toolErr("approval gate missing: execute_code cannot run a script without the approval gate")
	}
	if err := GateOf(env).CheckScript(ctx, env, a.Code, security.CleanSummary(a.Description)); err != nil {
		return "", "", false, toolErr("%s", err.Error())
	}

	if err := os.MkdirAll(t.ScratchRoot, 0o700); err != nil {
		return "", "", false, toolErr("cannot create the scratch root %s: %v", t.ScratchRoot, err)
	}
	dir, err := os.MkdirTemp(t.ScratchRoot, "rs-")
	if err != nil {
		return "", "", false, toolErr("cannot create the scratch folder: %v", err)
	}
	defer os.RemoveAll(dir)

	_, names := TurnTools(env)
	allowed := CodeCallable(t.Callable, names)
	stub, err := t.stubModule(allowed)
	if err != nil {
		return "", "", false, toolErr("cannot write the tether_tools module: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tether_tools.py"), stub, 0o600); err != nil {
		return "", "", false, toolErr("cannot write the tether_tools module: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.py"), []byte(a.Code), 0o600); err != nil {
		return "", "", false, toolErr("cannot write the script: %v", err)
	}

	sockDir, cleanup, err := socketDir(dir)
	if err != nil {
		return "", "", false, toolErr("cannot create the socket folder: %v", err)
	}
	defer cleanup()
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	srv := &RPCServer{Reg: t.Reg, Env: env, Visible: names, Allowed: allowed, MaxCalls: t.MaxCalls, Concurrency: t.Concurrency, Ctx: sctx, CodeCalls: t.CodeCalls, Redactor: t.Redactor}
	sock, stop, err := srv.Listen(sockDir)
	if err != nil {
		return "", "", false, toolErr("%v", err)
	}
	defer stop()

	out, err := t.runPython(ctx, env, dir, sock, t.timeout(a.TimeoutS), srv, cancel, scriptNetworkRe.MatchString(a.Code))
	// Stop first, so that each inner call in progress ends before the flag is read.
	stop()
	flag := srv.outside.Load()
	if err != nil {
		return "", "", flag, err
	}
	text, note = out.render(flag)
	return text, note, flag, nil
}

// Run runs the script like RunOutside and drops the outside flag.
func (t ExecuteCodeTool) Run(ctx context.Context, args json.RawMessage, env *Env) (string, error) {
	out, _, err := t.RunOutside(ctx, args, env)
	return out, err
}

// socketDir returns the folder for the socket. When dir would give a socket path that is
// too long for a Unix socket, it makes a private folder under /tmp. cleanup removes that
// folder.
func socketDir(dir string) (string, func(), error) {
	if len(filepath.Join(dir, rpcSockName)) <= maxSockPath {
		return dir, func() {}, nil
	}
	short, err := os.MkdirTemp("/tmp", "tether-rs-")
	if err != nil {
		return "", nil, err
	}
	return short, func() { os.RemoveAll(short) }, nil
}

// scriptNetworkRe finds a script that names a network module or program in plain text. The
// rule is advice for the owner, because a script can build an import at run time.
var scriptNetworkRe = regexp.MustCompile(`\b(?:urllib3?|requests|httpx|aiohttp|httplib2|pycurl|xmlrpc|http\.client|http\s+import\s+client|socket|websockets|open_connection|ftplib|smtplib|curl|wget)\b`)

// scriptOutput holds the parts of the result of one script run. stdout and stderr are text
// that the script wrote. cut and status are lines that the host wrote.
type scriptOutput struct {
	stdout string   // the kept stdout
	stderr string   // "--- stderr ---\n" and the stderr, or "" (only for an exit code that is not 0, with no timeout)
	cut    string   // the "[stdout truncated at N bytes]" line, or ""
	status []string // the timeout line or the exit code line, and then the tool calls line
}

// render returns the text and the note of the run. With outside false, the text holds all
// parts in the present order and the note is empty. With outside true, the text holds only
// what the script wrote and the note holds the lines of the host.
func (o scriptOutput) render(outside bool) (text, note string) {
	var b strings.Builder
	if outside {
		b.WriteString(o.stdout)
		if o.stderr != "" {
			appendNote(&b, o.stderr)
		}
		if b.Len() == 0 {
			b.WriteString("[no output]")
		}
		var n strings.Builder
		if o.cut != "" {
			appendNote(&n, o.cut)
		}
		for _, l := range o.status {
			appendNote(&n, l)
		}
		return b.String(), n.String()
	}
	b.WriteString(o.stdout)
	if o.cut != "" {
		appendNote(&b, o.cut)
	}
	if o.stderr != "" {
		appendNote(&b, o.stderr)
	}
	for _, l := range o.status {
		appendNote(&b, l)
	}
	if b.Len() == 0 {
		b.WriteString("[no output]")
	}
	return b.String(), ""
}

// runPython runs main.py in dir and returns the parts of the result: the stdout, cut at
// MaxStdout, and lines for a timeout or a failure. With network true, it marks the turn as
// outside content after the script started.
func (t ExecuteCodeTool) runPython(ctx context.Context, env *Env, dir, sock string, timeout time.Duration, srv *RPCServer, cancel context.CancelFunc, network bool) (scriptOutput, error) {
	maxOut := positiveOr(t.MaxStdout, defaultScriptStdout)
	stdout := &headBuffer{max: maxOut}
	stderr := &headBuffer{max: positiveOr(t.MaxStderrChars, scriptStderrMax)}
	cmd := exec.Command(t.Python, "main.py")
	cmd.Dir = dir
	cmd.Env = append(t.childEnv(env),
		"TETHER_RPC_SOCK="+sock,
		"TETHER_RPC_CONCURRENCY="+strconv.Itoa(srv.slots()),
		"PYTHONDONTWRITEBYTECODE=1",
		"PYTHONIOENCODING=utf-8",
		"PYTHONUTF8=1",
	)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = waitDelay
	if err := cmd.Start(); err != nil {
		return scriptOutput{}, toolErr("cannot start %s: %v", t.Python, err)
	}
	hostos.StopFirst(cmd.Process.Pid)
	if network {
		// The script started, so the turn read what the script can read from the network.
		MarkOutside(env, scriptNetworkSource, "")
		srv.outside.Store(true)
	}
	pgid := cmd.Process.Pid
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	maxPause := time.Duration(positiveOr(t.MaxPauseS, defaultMaxPauseS)) * time.Second
	start := time.Now()
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	timedOut := false
wait:
	for {
		select {
		case <-done:
			break wait
		case <-timer.C:
			// The run time is the wall time minus the paused time. The paused time counts up to maxPause.
			if left := timeout - (time.Since(start) - min(srv.Paused(), maxPause)); left > 0 {
				timer.Reset(max(left, clockRecheck))
				continue
			}
			timedOut = true
			cancel() // stop the queued calls at once
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			<-done
			break wait
		case <-ctx.Done():
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			<-done
			return scriptOutput{}, fmt.Errorf("script stopped: %w", ctx.Err())
		}
	}

	out := scriptOutput{stdout: stdout.String()}
	if stdout.total > maxOut {
		out.cut = fmt.Sprintf("[stdout truncated at %d bytes]", maxOut)
	}
	exitCode := 0
	if cmd.ProcessState != nil {
		exitCode = cmd.ProcessState.ExitCode()
	}
	switch {
	case timedOut:
		out.status = append(out.status, fmt.Sprintf("[timed out after %s]", formatSeconds(timeout)))
	case exitCode != 0:
		if s := strings.TrimRight(stderr.String(), "\n"); s != "" {
			out.stderr = "--- stderr ---\n" + s
		}
		out.status = append(out.status, fmt.Sprintf("[exit code: %d]", exitCode))
	}
	if timedOut || exitCode != 0 {
		ran, failed := srv.Counts()
		out.status = append(out.status, fmt.Sprintf("[%d tool calls ran, %d failed]", ran, failed))
	}
	return out, nil
}

// childEnv returns the environment of the script, without secrets.
func (t ExecuteCodeTool) childEnv(env *Env) []string {
	var pass []string
	if t.Passthrough != nil {
		pass = t.Passthrough(env)
	}
	out := security.ChildEnv(os.Environ(), t.DotEnv, pass)
	if t.InGateway && env.RunRootKind() != "cron" {
		out = append(out, GatewayEnv)
	}
	return out
}

// stubFunc is one function of the tether_tools module. PyName is the Python name.
// NameLit is the real tool name, and Doc is the first line of the description, each as
// a Python string literal.
type stubFunc struct {
	PyName, NameLit, Signature, Doc string
}

// stubData is the input of the module template. Skipped holds the escaped names of the
// tools that have no function.
type stubData struct {
	Funcs   []stubFunc
	Skipped []string
}

// pyIdent matches a Python identifier that can be a parameter name.
var pyIdent = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// pyKeywords cannot be parameter names. A tool argument with such a name goes through
// **kwargs.
var pyKeywords = map[string]bool{
	"False": true, "None": true, "True": true, "and": true, "as": true, "assert": true, "async": true,
	"await": true, "break": true, "class": true, "continue": true, "def": true, "del": true, "elif": true,
	"else": true, "except": true, "finally": true, "for": true, "from": true, "global": true, "if": true,
	"import": true, "in": true, "is": true, "lambda": true, "nonlocal": true, "not": true, "or": true,
	"pass": true, "raise": true, "return": true, "try": true, "while": true, "with": true, "yield": true,
	"kwargs": true,
}

// pyFuncName returns the Python function name of a tool. Each character that is not a
// letter, a digit, or "_" becomes "_". A Python keyword gets a "_" at the end.
func pyFuncName(name string) string {
	var b strings.Builder
	for _, r := range name {
		if r < 0x80 && (r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if pyKeywords[out] {
		out += "_"
	}
	return out
}

// pyEscape returns s as the body of a Python string literal, with no quotes.
func pyEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == '"':
			b.WriteString(`\"`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f:
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// pyLit returns s as one Python string literal in double quotes.
func pyLit(s string) string { return `"` + pyEscape(s) + `"` }

// stubModule returns the tether_tools module with one function for each tool in allowed
// that the registry has. A tool whose Python name collides with another name, is not an
// identifier, or starts with "_" gets no function. The module docstring lists it.
func (t ExecuteCodeTool) stubModule(allowed map[string]bool) ([]byte, error) {
	var names []string
	for _, name := range slices.Concat(coreCallableOrder, allCallableOrder) {
		if allowed[name] {
			names = append(names, name)
		}
	}
	var mcp []string
	for name := range allowed {
		if allowed[name] && strings.HasPrefix(name, MCPPrefix) {
			mcp = append(mcp, name)
		}
	}
	slices.Sort(mcp)
	names = append(names, mcp...)

	type kept struct {
		name string
		tool Tool
	}
	var found []kept
	count := map[string]int{}
	for _, name := range names {
		if t.Reg == nil {
			break
		}
		tool, ok := t.Reg.Get(name)
		if !ok {
			continue
		}
		found = append(found, kept{name, tool})
		count[pyFuncName(name)]++
	}
	var data stubData
	for _, k := range found {
		py := pyFuncName(k.name)
		if count[py] > 1 || !pyIdent.MatchString(py) || strings.HasPrefix(py, "_") {
			data.Skipped = append(data.Skipped, pyEscape(k.name))
			continue
		}
		s := k.tool.Schema()
		data.Funcs = append(data.Funcs, stubFunc{PyName: py, NameLit: pyLit(k.name), Signature: pySignature(s.Parameters), Doc: pyDoc(s.Description)})
	}
	var b bytes.Buffer
	if err := stubTemplate.Execute(&b, data); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// pySignature returns the Python parameters for a JSON schema: the required properties
// first, then the optional properties with the default None, then **kwargs.
func pySignature(schema json.RawMessage) string {
	var s struct {
		Properties orderedKeys `json:"properties"`
		Required   []string    `json:"required"`
	}
	_ = json.Unmarshal(schema, &s)
	var req, opt []string
	for _, k := range s.Properties {
		if !pyIdent.MatchString(k) || pyKeywords[k] || k == "dict" || k == "locals" || strings.HasPrefix(k, "_") {
			continue
		}
		if slices.Contains(s.Required, k) {
			req = append(req, k)
		} else {
			opt = append(opt, k+"=None")
		}
	}
	return strings.Join(append(append(req, opt...), "**kwargs"), ", ")
}

// pyDoc returns the first line of a tool description as a Python string literal.
func pyDoc(desc string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(desc), "\n")
	if utf8.RuneCountInString(line) > 200 {
		line = string([]rune(line)[:200]) + "..."
	}
	return pyLit(line)
}

// orderedKeys decodes the keys of a JSON object in their order.
type orderedKeys []string

func (o *orderedKeys) UnmarshalJSON(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok != json.Delim('{') {
		return errors.New("properties is not an object")
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		k, _ := key.(string)
		*o = append(*o, k)
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return err
		}
	}
	return nil
}

// headBuffer keeps the first max bytes that it receives and counts all bytes.
type headBuffer struct {
	mu    sync.Mutex
	max   int
	buf   []byte
	total int
}

func (h *headBuffer) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.total += len(p)
	if room := h.max - len(h.buf); room > 0 {
		h.buf = append(h.buf, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

// String returns the kept bytes. A cut in the middle of a rune drops the partial rune.
func (h *headBuffer) String() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	b := h.buf
	if h.total > len(b) {
		for i := 0; i < utf8.UTFMax-1 && len(b) > 0; i++ {
			if r, size := utf8.DecodeLastRune(b); r != utf8.RuneError || size > 1 {
				break
			}
			b = b[:len(b)-1]
		}
	}
	return string(b)
}
