package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// CodeCallLog stores one row for each tool call of a script. *sessions.Store implements it,
// and a test can use a fake.
type CodeCallLog interface {
	RecordCodeCall(ctx context.Context, c sessions.CodeCall) error
}

// scriptDeniedText is the refusal of each prompt of a script after a Deny or a timeout of an
// earlier prompt of the same script.
const scriptDeniedText = "BLOCKED: the owner denied an earlier call of this script; do not try it again."

// The values of code_execution.callable.
const (
	CallableCore = "core"
	CallableAll  = "all"
)

// coreCallableOrder holds the tools that an execute_code script can call by default. The
// list starts from the Hermes SANDBOX_ALLOWED_TOOLS list with the tether names, and it adds
// three read tools. A tool that is in no list is never callable. The order is part of the
// schema text of execute_code, which is in the cached prompt prefix. Each name has its tier
// in builtinSpecs.
var coreCallableOrder = []string{"web_search", "web_fetch", "read_file", "write_file", "patch", "terminal", "session_search", "skills_list", "skill_view"}

// allCallableOrder holds the built-in tools that a script can also call with callable "all".
// That mode also opens each MCP tool of the session.
var allCallableOrder = []string{"view_image"}

// CodeCallable returns the tools that a script can call. It keeps only the tools that are in
// visible, so a script never reaches more than its turn. Each mode except CallableAll gives
// the core tier.
func CodeCallable(mode string, visible map[string]bool) map[string]bool {
	out := map[string]bool{}
	for _, name := range coreCallableOrder {
		if visible[name] {
			out[name] = true
		}
	}
	if mode != CallableAll {
		return out
	}
	for _, name := range allCallableOrder {
		if visible[name] {
			out[name] = true
		}
	}
	for name, ok := range visible {
		if ok && strings.HasPrefix(name, MCPPrefix) {
			out[name] = true
		}
	}
	return out
}

// The limits of the script RPC.
const (
	defaultRPCMaxCalls = 50
	// defaultRPCConcurrency is the default number of calls of one script that run together.
	defaultRPCConcurrency = 4
	rpcMaxLine            = 4 << 20
	rpcSockName           = "rpc.sock"
)

// RPCServer serves the tool calls of one execute_code script over a Unix
// socket. The protocol is one JSON object per line. A request is
// {"id":N,"tool":"web_fetch","args":{...}}. A response is
// {"id":N,"ok":true,"result":"..."} or {"id":N,"ok":false,"error":"..."}.
// Each call goes through Registry.Dispatch, so the approval gate and the
// protected paths apply the same as for a model call. The calls of one script run at the
// same time up to Concurrency, and a tool that is not parallel-safe runs alone.
type RPCServer struct {
	Reg *Registry
	// Env is the Env of the execute_code call. The script calls use it.
	Env *Env
	// Visible holds the tools of the turn. Dispatch refuses a tool that is not in it.
	Visible map[string]bool
	// Allowed holds the tools that the script can call (CodeCallable). Nil means
	// CodeCallable("", Visible).
	Allowed map[string]bool
	// MaxCalls limits the calls of one script. Zero or less means 50.
	MaxCalls int
	// Ctx is the context of the execute_code call. Nil means
	// context.Background. Stop also cancels the calls.
	Ctx context.Context

	// Concurrency limits the calls of the script that run at the same time. Zero or less means 4.
	Concurrency int
	// CodeCalls gets one row for each call that reached Dispatch. Nil writes no row.
	CodeCalls CodeCallLog
	// Redactor masks the known secrets in the args of a row.
	Redactor *security.Redactor

	// outside is true after an inner call marked the run as outside (MarkOutside).
	outside atomic.Bool

	refusedMu sync.Mutex
	refused   map[string]bool // the names of refused calls, cut and limited
	refusedN  int             // the number of refused calls

	calls   atomic.Int64 // the calls that passed the callable check; it gives the start order
	semOnce sync.Once
	sem     chan struct{} // one value for each running call; semaphore makes it
	lock    sync.RWMutex  // a parallel-safe tool takes the read side, any other tool the write side

	pauseMu  sync.Mutex
	paused   time.Duration // the waits that ended
	waits    int           // the waits in progress
	waitFrom time.Time     // the start of the waits in progress
	denied   atomic.Bool   // an inner prompt ended with a Deny or a timeout
	ran      atomic.Int64  // the calls that Dispatch ran
	failed   atomic.Int64  // the calls of ran that failed
}

// promptWait returns the hooks that add the time of each approval prompt to the paused total.
func (s *RPCServer) promptWait() security.PromptWait {
	return security.PromptWait{
		Start: func() {
			s.pauseMu.Lock()
			defer s.pauseMu.Unlock()
			if s.waits == 0 {
				s.waitFrom = time.Now()
			}
			s.waits++
		},
		End: func(answer security.PromptAnswer) {
			s.pauseMu.Lock()
			defer s.pauseMu.Unlock()
			s.waits--
			if s.waits == 0 {
				s.paused += time.Since(s.waitFrom)
			}
			if answer != security.PromptAllowed {
				s.denied.Store(true)
			}
		},
	}
}

// Paused returns the time that the inner calls waited for an approval prompt, with a wait in progress.
func (s *RPCServer) Paused() time.Duration {
	s.pauseMu.Lock()
	defer s.pauseMu.Unlock()
	if s.waits > 0 {
		return s.paused + time.Since(s.waitFrom)
	}
	return s.paused
}

// Counts returns the calls that ran and the calls of them that failed.
func (s *RPCServer) Counts() (ran, failed int) {
	return int(s.ran.Load()), int(s.failed.Load())
}

// slots returns the number of calls that can run at the same time.
func (s *RPCServer) slots() int { return positiveOr(s.Concurrency, defaultRPCConcurrency) }

// semaphore returns the semaphore of the server. It makes the semaphore on the first call.
func (s *RPCServer) semaphore() chan struct{} {
	s.semOnce.Do(func() { s.sem = make(chan struct{}, s.slots()) })
	return s.sem
}

type rpcRequest struct {
	ID   int64           `json:"id"`
	Tool string          `json:"tool"`
	Args json.RawMessage `json:"args"`
}

type rpcResponse struct {
	ID     int64  `json:"id"`
	OK     bool   `json:"ok"`
	Result string `json:"result"`
	Error  string `json:"error,omitempty"`
}

// Listen starts the server on dir/rpc.sock with mode 0600. dir must be a
// private folder. stop closes the listener and the open connections, waits
// for the calls in progress, and removes the socket file. stop is safe to
// call more than once.
func (s *RPCServer) Listen(dir string) (sockPath string, stop func(), err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, fmt.Errorf("execute_code: cannot create the socket folder %s: %w", dir, err)
	}
	sockPath = filepath.Join(dir, rpcSockName)
	if err := os.Remove(sockPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", nil, fmt.Errorf("execute_code: cannot remove the old socket %s: %w", sockPath, err)
	}
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return "", nil, fmt.Errorf("execute_code: cannot listen on %s: %w", sockPath, err)
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		ln.Close()
		os.Remove(sockPath)
		return "", nil, fmt.Errorf("execute_code: cannot set the mode of %s: %w", sockPath, err)
	}

	parent := s.Ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		conns = map[net.Conn]bool{}
		done  bool
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			if done {
				mu.Unlock()
				c.Close()
				return
			}
			conns[c] = true
			wg.Add(1)
			mu.Unlock()
			go func() {
				defer wg.Done()
				s.serve(ctx, c)
				mu.Lock()
				delete(conns, c)
				mu.Unlock()
				c.Close()
			}()
		}
	}()

	stop = sync.OnceFunc(func() {
		mu.Lock()
		done = true
		for c := range conns {
			c.Close()
		}
		mu.Unlock()
		cancel()
		ln.Close()
		wg.Wait()
		os.Remove(sockPath)
		s.warnRefused()
	})
	return sockPath, stop, nil
}

// serve reads the requests of one connection until it closes. A bad line
// gets an error response, and the connection stays open. A line over 4 MB
// ends the connection. serve also cuts a response text over 4 MB.
func (s *RPCServer) serve(ctx context.Context, c net.Conn) {
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 64*1024), rpcMaxLine)
	enc := json.NewEncoder(c)
	enc.SetEscapeHTML(false)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var req rpcRequest
		var resp rpcResponse
		if err := json.Unmarshal(line, &req); err != nil {
			resp = rpcResponse{Error: "invalid request: " + err.Error()}
		} else {
			resp = s.call(ctx, req)
		}
		resp.Result, resp.Error = capResponse(resp.Result), capResponse(resp.Error)
		if err := enc.Encode(resp); err != nil {
			return
		}
	}
	if errors.Is(sc.Err(), bufio.ErrTooLong) {
		_ = enc.Encode(rpcResponse{Error: fmt.Sprintf("invalid request: the line is longer than %d bytes", rpcMaxLine)})
	}
}

// capResponse cuts a text over rpcMaxLine bytes at the start of a rune and adds a note.
func capResponse(s string) string {
	if len(s) <= rpcMaxLine {
		return s
	}
	n := rpcMaxLine
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "\n" + fmt.Sprintf("[the tool result was cut at %d bytes]", rpcMaxLine)
}

// call checks and runs one request.
func (s *RPCServer) call(ctx context.Context, req rpcRequest) rpcResponse {
	resp := rpcResponse{ID: req.ID}
	allowed := s.Allowed
	if allowed == nil {
		allowed = CodeCallable("", s.Visible)
	}
	if !allowed[req.Tool] {
		s.noteRefused(req.Tool)
		resp.Error = fmt.Sprintf("tool %q is not callable from execute_code; the callable tools are %v", req.Tool, slices.Sorted(maps.Keys(allowed)))
		return resp
	}
	if s.Reg == nil {
		resp.Error = "no tools are available"
		return resp
	}
	limit := positiveOr(s.MaxCalls, defaultRPCMaxCalls)
	seq := s.calls.Add(1)
	if seq > int64(limit) {
		resp.Error = fmt.Sprintf("tool call limit (%d) reached", limit)
		return resp
	}
	res, start, d, err := s.run(ctx, req.Tool, req.Args)
	if err != nil {
		resp.Error = "the execute_code call ended: " + err.Error()
		return resp
	}
	s.ran.Add(1)
	failed := CallFailed(req.Tool, res)
	if failed {
		s.failed.Add(1)
	}
	// The slot and the lock are free here, so the insert does not hold other calls.
	s.record(ctx, int(seq), req.Tool, req.Args, res, failed, start, d)
	if res.IsError {
		resp.Error = res.Text
		return resp
	}
	resp.OK, resp.Result = true, res.Text
	return resp
}

// run takes a slot and the lock, then dispatches the call on a copy of the Env. It frees both
// before it returns. It also returns the start time of the dispatch and its duration, with no
// checkpoint time.
func (s *RPCServer) run(ctx context.Context, tool string, args json.RawMessage) (res Result, start time.Time, d time.Duration, err error) {
	sem := s.semaphore()
	select {
	case sem <- struct{}{}:
	case <-ctx.Done():
		return Result{}, time.Time{}, 0, ctx.Err()
	}
	defer func() { <-sem }()
	// select picks at random when both cases are ready, so check the context again.
	if err := ctx.Err(); err != nil {
		return Result{}, time.Time{}, 0, err
	}
	if t, ok := s.Reg.Get(tool); ok && t.ParallelSafe() {
		s.lock.RLock()
		defer s.lock.RUnlock()
	} else {
		s.lock.Lock()
		defer s.lock.Unlock()
	}
	// A lock wait cannot stop on a context, so a call that waited through a stop ends here.
	if err := ctx.Err(); err != nil {
		return Result{}, time.Time{}, 0, err
	}
	// The no-prompt value comes after the lock, because a gated call waits at the lock while an
	// earlier prompt is open.
	ctx = security.WithPromptWait(ctx, s.promptWait())
	if s.denied.Load() {
		ctx = security.WithNoPrompt(ctx, scriptDeniedText)
	}
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage(`{}`)
	}
	// Mark the call on a copy, because other calls share s.Env. The copy keeps the
	// same Session and Turn pointers, so the read tracker still works.
	var env Env
	if s.Env != nil {
		env = *s.Env
	}
	env.ScriptCall = true
	env.ScriptOutside = &s.outside
	// A script call shows no terminal output and no second time. The execute_code line keeps
	// its own text and time.
	env.Tail = nil
	env.ToolTime = nil
	start = time.Now()
	res = s.Reg.Dispatch(ctx, tool, args, &env, s.Visible)
	d = max(time.Since(start)-res.CheckpointDur, 0)
	return res, start, d, nil
}

// logger returns the logger of the run.
func (s *RPCServer) logger() *slog.Logger {
	if s.Env != nil && s.Env.Log != nil {
		return s.Env.Log
	}
	return slog.Default()
}

// record writes the row of one call that ran. An insert error only gets a log line. The
// insert ignores the stop of the script, so the row of a call that ran stays.
func (s *RPCServer) record(ctx context.Context, seq int, tool string, args json.RawMessage, res Result, failed bool, start time.Time, d time.Duration) {
	if s.CodeCalls == nil {
		return
	}
	row := sessions.CodeCall{
		ToolCallID:  security.ToolCallIDFrom(ctx),
		Seq:         seq,
		Tool:        tool,
		ArgsHead:    security.CleanPreview(s.Redactor, ArgMain(tool, string(args)), tool == "terminal", 200),
		ResultBytes: len(res.Text),
		IsError:     failed,
		DurationMS:  d.Milliseconds(),
		At:          start,
	}
	if s.Env != nil {
		row.SessionID = s.Env.SessionID
	}
	if err := s.CodeCalls.RecordCodeCall(context.WithoutCancel(ctx), row); err != nil {
		s.logger().Warn("execute_code: cannot record the script call", "tool", tool, "seq", seq, "err", err)
	}
}

// noteRefused counts a call of a tool that the script cannot call. It keeps at most 20 names,
// each cut to 64 runes, because the name is script text.
func (s *RPCServer) noteRefused(tool string) {
	s.refusedMu.Lock()
	defer s.refusedMu.Unlock()
	s.refusedN++
	if len(s.refused) >= 20 {
		return
	}
	if s.refused == nil {
		s.refused = map[string]bool{}
	}
	if r := []rune(tool); len(r) > 64 {
		tool = string(r[:64])
	}
	s.refused[tool] = true
}

// warnRefused writes one log line for the refused calls of the run. It holds no args.
func (s *RPCServer) warnRefused() {
	s.refusedMu.Lock()
	n, names := s.refusedN, slices.Sorted(maps.Keys(s.refused))
	s.refusedMu.Unlock()
	if n == 0 {
		return
	}
	s.logger().Warn("execute_code: the script asked for tools that it cannot call", "tools", strings.Join(names, ","), "count", n)
}
