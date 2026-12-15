package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/provider"
)

// echoTool is a tool with any name that returns its raw arguments.
type echoTool struct{ name string }

func (e echoTool) Name() string       { return e.name }
func (e echoTool) Toolset() string    { return SetWeb }
func (e echoTool) ParallelSafe() bool { return true }
func (e echoTool) Schema() provider.ToolSchema {
	return provider.ToolSchema{Name: e.name, Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (e echoTool) Run(_ context.Context, args json.RawMessage, _ *Env) (string, error) {
	if strings.Contains(string(args), "fail") {
		return "", toolErr("echo failed")
	}
	return e.name + ":" + string(args), nil
}

// echoAs returns an echo tool with the given name.
func echoAs(name string) Tool { return echoTool{name: name} }

// regWith returns a registry with the tools.
func regWith(ts ...Tool) *Registry {
	r := NewRegistry()
	for _, t := range ts {
		r.Register(t)
	}
	return r
}

// vis returns a visible map with the names.
func vis(names ...string) map[string]bool {
	m := map[string]bool{}
	for _, n := range names {
		m[n] = true
	}
	return m
}

// rpcResp is one response line of the RPC server.
type rpcResp struct {
	ID     int64  `json:"id"`
	OK     bool   `json:"ok"`
	Result string `json:"result"`
	Error  string `json:"error"`
}

// rpcConn opens a connection to sock.
func rpcConn(t *testing.T, sock string) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(5 * time.Second))
	return c, bufio.NewReader(c)
}

// rpcSend sends one request line on c and reads one response line.
func rpcSend(t *testing.T, c net.Conn, r *bufio.Reader, req string) rpcResp {
	t.Helper()
	if _, err := c.Write([]byte(req + "\n")); err != nil {
		t.Fatal(err)
	}
	line, err := r.ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var resp rpcResp
	if err := json.Unmarshal(line, &resp); err != nil {
		t.Fatalf("%q: %v", line, err)
	}
	return resp
}

// rpc sends one request on a new connection and returns the response.
func rpc(t *testing.T, sock, req string) rpcResp {
	t.Helper()
	c, r := rpcConn(t, sock)
	return rpcSend(t, c, r, req)
}

// listenRPC starts s in a new folder and stops it at the end of the test.
func listenRPC(t *testing.T, s *RPCServer) string {
	t.Helper()
	sock, stop, err := s.Listen(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	return sock
}

func TestRPCDispatchesAllowedTool(t *testing.T) {
	s := &RPCServer{Reg: regWith(echoAs("web_fetch")), Env: &Env{}, Visible: vis("web_fetch"), MaxCalls: 50}
	sock := listenRPC(t, s)
	resp := rpc(t, sock, `{"id":1,"tool":"web_fetch","args":{"urls":["x"]}}`)
	if !resp.OK || resp.ID != 1 || resp.Result != `web_fetch:{"urls":["x"]}` {
		t.Fatal(resp)
	}
}

func TestRPCToolErrorIsNotOK(t *testing.T) {
	s := &RPCServer{Reg: regWith(echoAs("web_fetch")), Env: &Env{}, Visible: vis("web_fetch")}
	sock := listenRPC(t, s)
	resp := rpc(t, sock, `{"id":7,"tool":"web_fetch","args":{"x":"fail"}}`)
	if resp.OK || resp.ID != 7 || resp.Error != "echo failed" {
		t.Fatal(resp)
	}
}

// tailProbe is a script-callable tool that records whether its env has a tail.
type tailProbe struct {
	echoTool
	hadTail *bool
}

func (p tailProbe) Run(_ context.Context, _ json.RawMessage, env *Env) (string, error) {
	*p.hadTail = env.Tail != nil
	return "ok", nil
}

// TestRPCClearsTail checks that a call from an execute_code script gets no tail, also when
// the env of the execute_code call has one.
func TestRPCClearsTail(t *testing.T) {
	had := true
	env := &Env{Tail: &recTail{}}
	s := &RPCServer{Reg: regWith(tailProbe{echoTool: echoTool{name: "web_fetch"}, hadTail: &had}), Env: env, Visible: vis("web_fetch")}
	sock := listenRPC(t, s)
	if resp := rpc(t, sock, `{"id":1,"tool":"web_fetch","args":{}}`); !resp.OK {
		t.Fatal(resp)
	}
	if had {
		t.Fatal("a script call must get no tail")
	}
	if env.Tail == nil {
		t.Fatal("the copy must not change the env of the execute_code call")
	}
}

// toolTimeProbe is a script-callable tool that records whether its env has a ToolTime.
type toolTimeProbe struct {
	echoTool
	hadTime *bool
}

func (p toolTimeProbe) Run(_ context.Context, _ json.RawMessage, env *Env) (string, error) {
	*p.hadTime = env.ToolTime != nil
	return "ok", nil
}

// TestRPCClearsToolTime checks that a call from an execute_code script shows no second time. The
// execute_code line already shows the time.
func TestRPCClearsToolTime(t *testing.T) {
	had := true
	rec := &recToolTime{}
	env := &Env{ToolTime: rec.fn}
	s := &RPCServer{Reg: regWith(toolTimeProbe{echoTool: echoTool{name: "web_fetch"}, hadTime: &had}), Env: env, Visible: vis("web_fetch")}
	sock := listenRPC(t, s)
	if resp := rpc(t, sock, `{"id":1,"tool":"web_fetch","args":{}}`); !resp.OK {
		t.Fatal(resp)
	}
	if tools, _ := rec.counts(); had || len(tools) != 0 {
		t.Fatalf("a script call must show no time: had %v, entries %v", had, tools)
	}
	if env.ToolTime == nil {
		t.Fatal("the copy must not change the env of the execute_code call")
	}
}

func TestRPCRefusesNonCallable(t *testing.T) {
	s := &RPCServer{Reg: regWith(echoAs("memory")), Env: &Env{}, Visible: vis("memory"), MaxCalls: 50}
	sock := listenRPC(t, s)
	resp := rpc(t, sock, `{"id":2,"tool":"memory","args":{}}`)
	if resp.OK || !strings.Contains(resp.Error, "not callable from execute_code") {
		t.Fatal(resp)
	}
}

func TestRPCRefusesHidden(t *testing.T) {
	s := &RPCServer{Reg: regWith(echoAs("terminal")), Env: &Env{}, Visible: vis(), MaxCalls: 50}
	sock := listenRPC(t, s)
	resp := rpc(t, sock, `{"id":3,"tool":"terminal","args":{"command":"ls"}}`)
	if resp.OK || resp.Result != "" {
		t.Fatal(resp)
	}
}

func TestRPCBadRequest(t *testing.T) {
	s := &RPCServer{Reg: regWith(echoAs("web_fetch")), Env: &Env{}, Visible: vis("web_fetch")}
	sock := listenRPC(t, s)
	c, r := rpcConn(t, sock)
	if resp := rpcSend(t, c, r, `not json`); resp.OK || !strings.Contains(resp.Error, "invalid request") {
		t.Fatal(resp)
	}
	// The connection stays usable after a bad line.
	if resp := rpcSend(t, c, r, `{"id":4,"tool":"web_fetch"}`); !resp.OK || resp.Result != "web_fetch:{}" {
		t.Fatal(resp)
	}
}

func TestRPCCallLimit(t *testing.T) {
	s := &RPCServer{Reg: regWith(echoAs("web_fetch")), Env: &Env{}, Visible: vis("web_fetch"), MaxCalls: 2}
	sock := listenRPC(t, s)
	c, r := rpcConn(t, sock)
	for i := range 2 {
		if resp := rpcSend(t, c, r, `{"id":1,"tool":"web_fetch","args":{}}`); !resp.OK {
			t.Fatal(i, resp)
		}
	}
	// The limit holds across connections.
	if resp := rpc(t, sock, `{"id":3,"tool":"web_fetch","args":{}}`); resp.OK || resp.Error != "tool call limit (2) reached" {
		t.Fatal(resp)
	}
}

func TestRPCConcurrentConnections(t *testing.T) {
	s := &RPCServer{Reg: regWith(echoAs("web_fetch")), Env: &Env{}, Visible: vis("web_fetch"), MaxCalls: 50}
	sock := listenRPC(t, s)
	held, _ := rpcConn(t, sock) // an idle connection must not block the others
	_ = held
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := net.Dial("unix", sock)
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(5 * time.Second))
			c.Write([]byte(`{"id":1,"tool":"web_fetch","args":{}}` + "\n"))
			if _, err := bufio.NewReader(c).ReadBytes('\n'); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
}

func TestSocketPermissions0600(t *testing.T) {
	s := &RPCServer{Reg: regWith(echoAs("web_fetch")), Env: &Env{}, Visible: vis("web_fetch")}
	sock, stop, err := s.Listen(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(sock)
	if err != nil || fi.Mode().Perm() != 0o600 || fi.Mode()&os.ModeSocket == 0 {
		t.Fatal(fi.Mode(), err)
	}
	stop()
	stop() // a second stop is safe
	if _, err := os.Stat(sock); !os.IsNotExist(err) {
		t.Fatal("stop must remove the socket file")
	}
	if _, err := net.Dial("unix", sock); err == nil {
		t.Fatal("the server must not accept after stop")
	}
}

func TestStopClosesOpenConnections(t *testing.T) {
	s := &RPCServer{Reg: regWith(echoAs("web_fetch")), Env: &Env{}, Visible: vis("web_fetch")}
	sock, stop, err := s.Listen(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c, r := rpcConn(t, sock)
	rpcSend(t, c, r, `{"id":1,"tool":"web_fetch"}`)
	done := make(chan struct{})
	go func() { stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("stop must not wait for an idle client")
	}
	if _, err := r.ReadBytes('\n'); err == nil {
		t.Fatal("the connection must be closed")
	}
}

// codeTier0 holds the built-in tools that a script can never call.
var codeTier0 = []string{"memory", "todo_list", "skill_manage", "clarify", "request_secret",
	"delegate_task", "acp_delegate", "cronjob", "execute_code", "browser_navigate", "browser_read",
	"browser_click", "browser_fill", "browser_run_js", "browser_take_screenshot", "browser_cookies",
	"generate_image", "text_to_speech", "transcribe_audio"}

func TestCallableTierLists(t *testing.T) {
	wantCore := []string{"web_search", "web_fetch", "read_file", "write_file", "patch", "terminal", "session_search", "skills_list", "skill_view"}
	if !slices.Equal(coreCallableOrder, wantCore) {
		t.Fatal(coreCallableOrder)
	}
	if !slices.Equal(allCallableOrder, []string{"view_image"}) {
		t.Fatal(allCallableOrder)
	}
	if CallableCore != "core" || CallableAll != "all" {
		t.Fatal(CallableCore, CallableAll)
	}
}

func TestCodeCallablePolicy(t *testing.T) {
	keys := func(m map[string]bool) []string { return slices.Sorted(maps.Keys(m)) }
	sorted := func(s ...string) []string { return slices.Sorted(slices.Values(s)) }
	every := vis(slices.Concat(coreCallableOrder, codeTier0, []string{"view_image", "mcp_gh_issues", "mcp_dex-screener_pairs"})...)

	for _, mode := range []string{CallableCore, "", "unknown"} {
		if got := keys(CodeCallable(mode, every)); !slices.Equal(got, sorted(coreCallableOrder...)) {
			t.Fatalf("%q: %v", mode, got)
		}
	}
	wantAll := sorted(slices.Concat(coreCallableOrder, []string{"view_image", "mcp_gh_issues", "mcp_dex-screener_pairs"})...)
	if got := keys(CodeCallable(CallableAll, every)); !slices.Equal(got, wantAll) {
		t.Fatal(got)
	}
	// A member turn sees fewer tools. A script never reaches more than its turn.
	member := vis("web_fetch", "read_file", "memory", "mcp_gh_issues")
	if got := keys(CodeCallable(CallableAll, member)); !slices.Equal(got, []string{"mcp_gh_issues", "read_file", "web_fetch"}) {
		t.Fatal(got)
	}
	if got := keys(CodeCallable(CallableCore, member)); !slices.Equal(got, []string{"read_file", "web_fetch"}) {
		t.Fatal(got)
	}
	if got := CodeCallable(CallableAll, nil); len(got) != 0 {
		t.Fatal(got)
	}
	for _, name := range codeTier0 {
		if CodeCallable(CallableAll, every)[name] {
			t.Fatalf("%s must never be callable from a script", name)
		}
	}
}

func TestRPCAllowedSetsThePolicy(t *testing.T) {
	reg := regWith(echoAs("mcp_gh_issues"), echoAs("web_fetch"))
	visible := vis("mcp_gh_issues", "web_fetch")
	s := &RPCServer{Reg: reg, Env: &Env{}, Visible: visible, Allowed: CodeCallable(CallableAll, visible), MaxCalls: 50}
	if resp := rpc(t, listenRPC(t, s), `{"id":1,"tool":"mcp_gh_issues","args":{}}`); !resp.OK || resp.Result != "mcp_gh_issues:{}" {
		t.Fatal(resp)
	}
	// A nil Allowed gives the core tier of Visible.
	s = &RPCServer{Reg: reg, Env: &Env{}, Visible: visible, MaxCalls: 50}
	resp := rpc(t, listenRPC(t, s), `{"id":2,"tool":"mcp_gh_issues","args":{}}`)
	if resp.OK || resp.Error != `tool "mcp_gh_issues" is not callable from execute_code; the callable tools are [web_fetch]` {
		t.Fatal(resp)
	}
}

func TestRPCUnknownArgsNoNoteOnSuccess(t *testing.T) {
	s := &RPCServer{Reg: regWith(fakeTool{name: "web_fetch", out: "ok", params: abSchema}), Env: &Env{}, Visible: vis("web_fetch"), MaxCalls: 50}
	resp := rpc(t, listenRPC(t, s), `{"id":1,"tool":"web_fetch","args":{"x":1}}`)
	if !resp.OK || resp.Result != "ok" {
		t.Fatalf("response = %+v", resp)
	}
	if s.Env.ScriptCall {
		t.Fatal("the RPC server changed the shared Env")
	}
}

func TestRPCUnknownArgsNoteOnError(t *testing.T) {
	s := &RPCServer{Reg: regWith(fakeTool{name: "web_fetch", err: toolErr("boom"), params: abSchema}), Env: &Env{}, Visible: vis("web_fetch"), MaxCalls: 50}
	resp := rpc(t, listenRPC(t, s), `{"id":1,"tool":"web_fetch","args":{"x":1}}`)
	if resp.OK || !strings.Contains(resp.Error, "Tether ignored these unknown arguments: x.") {
		t.Fatalf("response = %+v", resp)
	}
}

// peakTool is a fake tool that keeps the highest number of calls that run at the same time.
type peakTool struct {
	name    string
	safe    bool
	active  *atomic.Int32 // the calls that run now; tools can share it
	peak    *atomic.Int32 // the highest value of active at the start and at the end of a call
	entered chan struct{} // gets one value at each start; nil sends nothing
	hold    chan struct{} // a call waits until it closes; nil does not wait
	ran     *atomic.Bool  // set at each start; nil sets nothing
	path    string        // when set, a call writes this file
}

func (c peakTool) Name() string       { return c.name }
func (c peakTool) Toolset() string    { return SetWeb }
func (c peakTool) ParallelSafe() bool { return c.safe }
func (c peakTool) Schema() provider.ToolSchema {
	return provider.ToolSchema{Name: c.name, Parameters: json.RawMessage(`{"type":"object"}`)}
}

func (c peakTool) note() {
	n := c.active.Load()
	for p := c.peak.Load(); n > p && !c.peak.CompareAndSwap(p, n); p = c.peak.Load() {
	}
}

func (c peakTool) Run(context.Context, json.RawMessage, *Env) (string, error) {
	c.active.Add(1)
	defer c.active.Add(-1)
	c.note()
	if c.ran != nil {
		c.ran.Store(true)
	}
	if c.path != "" {
		if err := os.WriteFile(c.path, []byte("changed"), 0o600); err != nil {
			return "", err
		}
	}
	if c.entered != nil {
		c.entered <- struct{}{}
	}
	if c.hold != nil {
		<-c.hold
	}
	for range 100 {
		runtime.Gosched()
	}
	c.note()
	return c.name + ":ok", nil
}

// rpcGo sends one request on a new connection in a goroutine. The channel gets the response.
func rpcGo(t *testing.T, sock, req string) <-chan rpcResp {
	t.Helper()
	ch := make(chan rpcResp, 1)
	go func() {
		var resp rpcResp
		defer func() { ch <- resp }()
		c, err := net.Dial("unix", sock)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(20 * time.Second))
		if _, err := c.Write([]byte(req + "\n")); err != nil {
			t.Error(err)
			return
		}
		line, err := bufio.NewReader(c).ReadBytes('\n')
		if err != nil {
			t.Error(err)
			return
		}
		if err := json.Unmarshal(line, &resp); err != nil {
			t.Error(err)
		}
	}()
	return ch
}

// waitEntered receives n start signals. The time limit only stops a hung test.
func waitEntered(t *testing.T, ch <-chan struct{}, n int) {
	t.Helper()
	for i := range n {
		select {
		case <-ch:
		case <-time.After(20 * time.Second):
			t.Fatalf("only %d of %d calls started", i, n)
		}
	}
}

func TestRPCParallelSafeCallsUseTheSlots(t *testing.T) {
	for _, c := range []struct{ conc, want int32 }{{4, 4}, {0, 4}, {-1, 4}, {100, 8}} {
		t.Run(fmt.Sprint(c.conc), func(t *testing.T) {
			var active, peak atomic.Int32
			entered, hold := make(chan struct{}, 8), make(chan struct{})
			tool := peakTool{name: "web_fetch", safe: true, active: &active, peak: &peak, entered: entered, hold: hold}
			s := &RPCServer{Reg: regWith(tool), Env: &Env{}, Visible: vis("web_fetch"),
				MaxCalls: 50, Concurrency: int(c.conc)}
			sock := listenRPC(t, s)
			var out []<-chan rpcResp
			for range 8 {
				out = append(out, rpcGo(t, sock, `{"id":1,"tool":"web_fetch","args":{}}`))
			}
			waitEntered(t, entered, int(c.want))
			close(hold)
			for _, ch := range out {
				if r := <-ch; !r.OK {
					t.Fatal(r)
				}
			}
			if got := peak.Load(); got != c.want {
				t.Fatalf("Concurrency %d: %d calls ran at the same time, want %d", c.conc, got, c.want)
			}
		})
	}
}

func TestRPCUnsafeCallRunsAlone(t *testing.T) {
	var active, safePeak, unsafePeak atomic.Int32
	safe := peakTool{name: "web_fetch", safe: true, active: &active, peak: &safePeak}
	unsafe := peakTool{name: "write_file", active: &active, peak: &unsafePeak}
	s := &RPCServer{Reg: regWith(safe, unsafe), Env: &Env{},
		Visible: vis("web_fetch", "write_file"), MaxCalls: 50, Concurrency: 4}
	sock := listenRPC(t, s)
	var out []<-chan rpcResp
	for range 8 {
		out = append(out, rpcGo(t, sock, `{"id":1,"tool":"web_fetch","args":{}}`))
		out = append(out, rpcGo(t, sock, `{"id":2,"tool":"write_file","args":{}}`))
	}
	for _, ch := range out {
		if r := <-ch; !r.OK {
			t.Fatal(r)
		}
	}
	if got := unsafePeak.Load(); got != 1 {
		t.Fatalf("an unsafe call saw %d calls at the same time, want 1", got)
	}
}

func TestRPCLimitWith200Threads(t *testing.T) {
	s := &RPCServer{Reg: regWith(echoAs("web_fetch")), Env: &Env{}, Visible: vis("web_fetch"), MaxCalls: 50}
	sock := listenRPC(t, s)
	var out []<-chan rpcResp
	for range 200 {
		out = append(out, rpcGo(t, sock, `{"id":1,"tool":"web_fetch","args":{}}`))
	}
	ok, over := 0, 0
	for _, ch := range out {
		switch r := <-ch; {
		case r.OK:
			ok++
		case r.Error == "tool call limit (50) reached":
			over++
		default:
			t.Fatal(r)
		}
	}
	if ok != 50 || over != 150 {
		t.Fatalf("%d calls ran and %d hit the limit, want 50 and 150", ok, over)
	}
}

func TestRPCRefusedNameDoesNotCount(t *testing.T) {
	s := &RPCServer{Reg: regWith(echoAs("web_fetch"), echoAs("memory")), Env: &Env{},
		Visible: vis("web_fetch", "memory"), MaxCalls: 2}
	sock := listenRPC(t, s)
	c, r := rpcConn(t, sock)
	for range 3 {
		if resp := rpcSend(t, c, r, `{"id":1,"tool":"memory","args":{}}`); resp.OK || !strings.Contains(resp.Error, "not callable from execute_code") {
			t.Fatal(resp)
		}
	}
	for i := range 2 {
		if resp := rpcSend(t, c, r, `{"id":2,"tool":"web_fetch","args":{}}`); !resp.OK {
			t.Fatal(i, resp)
		}
	}
	if resp := rpcSend(t, c, r, `{"id":3,"tool":"web_fetch","args":{}}`); resp.OK || resp.Error != "tool call limit (2) reached" {
		t.Fatal(resp)
	}
}

func TestRPCStopWhileWriterWaitsForTheLock(t *testing.T) {
	var active, peak atomic.Int32
	var wrote atomic.Bool
	entered, hold := make(chan struct{}, 1), make(chan struct{})
	path := filepath.Join(t.TempDir(), "target.txt")
	reader := peakTool{name: "web_fetch", safe: true, active: &active, peak: &peak, entered: entered, hold: hold}
	writer := peakTool{name: "write_file", active: &active, peak: &peak, ran: &wrote, path: path}
	cctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &RPCServer{Reg: regWith(reader, writer), Env: &Env{},
		Visible: vis("web_fetch", "write_file"), MaxCalls: 50, Concurrency: 4, Ctx: cctx}
	sock := listenRPC(t, s)
	first := rpcGo(t, sock, `{"id":1,"tool":"web_fetch","args":{}}`)
	waitEntered(t, entered, 1)
	second := rpcGo(t, sock, `{"id":2,"tool":"write_file","args":{}}`)
	// TryRLock fails when a writer waits, so the loop ends when the writer waits for the lock.
	deadline := time.Now().Add(20 * time.Second)
	for s.lock.TryRLock() {
		s.lock.RUnlock()
		if time.Now().After(deadline) {
			t.Fatal("the writer never waited for the lock")
		}
		time.Sleep(time.Millisecond)
	}
	cancel() // like /stop
	close(hold)
	<-first
	resp := <-second
	if resp.OK || !strings.Contains(resp.Error, "the execute_code call ended") {
		t.Fatal(resp)
	}
	if wrote.Load() {
		t.Fatal("a call that waited through a stop ran")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("the file changed:", err)
	}
}

func TestRPCCutsALargeResponse(t *testing.T) {
	big := strings.Repeat("a", rpcMaxLine+10)
	s := &RPCServer{Reg: regWith(fakeTool{name: "web_fetch", out: big}), Env: &Env{},
		Visible: vis("web_fetch"), MaxCalls: 50}
	resp := rpc(t, listenRPC(t, s), `{"id":1,"tool":"web_fetch","args":{}}`)
	note := "\n[the tool result was cut at 4194304 bytes]"
	if !resp.OK || len(resp.Result) != rpcMaxLine+len(note) || !strings.HasSuffix(resp.Result, note) {
		t.Fatalf("ok %v, %d bytes, end %q", resp.OK, len(resp.Result), resp.Result[max(len(resp.Result)-60, 0):])
	}
}
