package tools

import (
	"strings"
	"testing"
)

// helperRun runs src in execute_code with callable "all" and returns the stdout.
func helperRun(t *testing.T, reg *Registry, src string, visible ...string) string {
	t.Helper()
	tool := scriptTool(t, reg)
	tool.Callable = CallableAll
	tool.MaxCalls = 200
	return runToolEnv(t, tool, code(src), visEnv(visible...))
}

func TestScriptHelperParallelKeepsOrder(t *testing.T) {
	reg := regWith(fakeFetch(map[string]string{"a": "AAA", "b": "BBBB"}))
	src := `from tether_tools import parallel
calls = [("web_fetch", {"urls": ["a"]}), ("web_fetch", {"urls": ["missing"]}), ("web_fetch", {"urls": ["b"]})] * 3
print(parallel(calls))
print(parallel([]))`
	one := "(True, 'AAA'), (False, 'no page missing'), (True, 'BBBB')"
	want := "[" + strings.Join([]string{one, one, one}, ", ") + "]\n[]\n"
	if out := helperRun(t, reg, src, "web_fetch"); out != want {
		t.Fatalf("got %q, want %q", out, want)
	}
}

// TestScriptHelperParallelLimitsWorkers counts the calls that run at the same time. It
// checks no wall-clock time.
func TestScriptHelperParallelLimitsWorkers(t *testing.T) {
	src := `import os, threading, time
import tether_tools as tt
lock = threading.Lock()
state = {"now": 0, "peak": 0}
def fake(tool, args):
    with lock:
        state["now"] += 1
        state["peak"] = max(state["peak"], state["now"])
    time.sleep(0.05)
    with lock:
        state["now"] -= 1
    return tool
tt._call = fake
os.environ["TETHER_RPC_CONCURRENCY"] = "2"
out = tt.parallel([("t%d" % i, {}) for i in range(8)], workers=10)
print(state["peak"] <= 2, [x for x in out] == [(True, "t%d" % i) for i in range(8)])
state["peak"] = 0
del os.environ["TETHER_RPC_CONCURRENCY"]
tt.parallel([("t", {})] * 12)
print(state["peak"] <= 4)
state["peak"] = 0
tt.parallel([("t", {})] * 6, workers=1)
print(state["peak"])`
	if out := helperRun(t, NewRegistry(), src); out != "True True\nTrue\n1\n" {
		t.Fatalf("%q", out)
	}
}

func TestScriptHelperAttemptAndCall(t *testing.T) {
	reg := regWith(fakeFetch(map[string]string{"a": "AAA"}), fakeTool{name: "web_search", out: `{"items": [1, 2]}`}, echoAs("mcp_x"), echoAs("memory"))
	src := `from tether_tools import attempt, call, ToolResult, ToolError
r = attempt("web_search", q="x")
print(r.ok, r.json["items"], r.error == "")
r = attempt("memory", action="add")
print(r.ok, r.json, "not callable from execute_code" in r.error, isinstance(r, ToolResult))
r = attempt("web_fetch", urls=["a"])
print(r.ok, r.text, r.json)
print(call("web_search", q="x")["items"])
print(call("web_fetch", urls=["a"]))
print(call("mcp_x", tool="y"))
try:
    call("web_fetch", urls=["missing"])
except ToolError as e:
    print(e.tool, e)`
	want := "True [1, 2] True\nFalse None True True\nTrue AAA None\n[1, 2]\nAAA\n" + `mcp_x:{"tool": "y"}` + "\nweb_fetch no page missing\n"
	if out := helperRun(t, reg, src, "web_fetch", "web_search", "mcp_x", "memory"); out != want {
		t.Fatalf("got %q, want %q", out, want)
	}
}

// TestScriptHelperBrokenSocket checks that a closed socket gives ToolError and that the
// next call of the thread connects again.
func TestScriptHelperBrokenSocket(t *testing.T) {
	reg := regWith(fakeFetch(map[string]string{"a": "AAA"}))
	src := `import tether_tools as tt
print(tt.web_fetch(urls=["a"]))
tt._local.sock.close()
try:
    tt.web_fetch(urls=["a"])
except tt.ToolError as e:
    print("ToolError", e.tool)
print(tt.web_fetch(urls=["a"]))`
	if out := helperRun(t, reg, src, "web_fetch"); out != "AAA\nToolError web_fetch\nAAA\n" {
		t.Fatalf("%q", out)
	}
}

func TestScriptHelperThreadsUseOwnSockets(t *testing.T) {
	reg := regWith(fakeFetch(map[string]string{"a": "AAA"}))
	src := `import threading
import tether_tools as tt
socks, results = [], []
def work():
    results.append(tt.web_fetch(urls=["a"]))
    socks.append(tt._local.sock)
ts = [threading.Thread(target=work) for _ in range(4)]
for x in ts: x.start()
for x in ts: x.join()
print(len({id(s) for s in socks}), results == ["AAA"] * 4)`
	if out := helperRun(t, reg, src, "web_fetch"); out != "4 True\n" {
		t.Fatalf("%q", out)
	}
}

// TestScriptHelperForkedChild checks that a forked child opens its own connection. The
// parent and the child call tools at the same time, so a shared socket mixes the answers.
func TestScriptHelperForkedChild(t *testing.T) {
	reg := regWith(fakeFetch(map[string]string{"a": "AAA", "b": "BBBB"}))
	src := `import os
import tether_tools as tt
assert tt.web_fetch(urls=["a"]) == "AAA"
pid = os.fork()
if pid == 0:
    ok = all(tt.web_fetch(urls=["b"]) == "BBBB" for _ in range(20))
    print("child", ok, flush=True)
    os._exit(0)
ok = all(tt.web_fetch(urls=["a"]) == "AAA" for _ in range(20))
os.waitpid(pid, 0)
print("parent", ok, flush=True)`
	if out := helperRun(t, reg, src, "web_fetch"); out != "child True\nparent True\n" {
		t.Fatalf("%q", out)
	}
}

// TestScriptHelperInterruptDropsTheConnection checks that an interrupt during a call closes the
// connection of the thread. Else the next call reads the old reply as its own result.
func TestScriptHelperInterruptDropsTheConnection(t *testing.T) {
	reg := regWith(fakeFetch(map[string]string{"a": "AAA"}))
	src := `import os
import tether_tools as tt
class Stuck:
    def sendall(self, b):
        pass
    def recv(self, n):
        raise KeyboardInterrupt()
    def close(self):
        pass
tt._local.sock, tt._local.pid, tt._local.buf = Stuck(), os.getpid(), bytearray()
try:
    tt.call("web_fetch", urls=["a"])
except KeyboardInterrupt:
    print("interrupted")
print(tt._local.sock is None, tt.call("web_fetch", urls=["a"]))`
	if out := helperRun(t, reg, src, "web_fetch"); out != "interrupted\nTrue AAA\n" {
		t.Fatalf("%q", out)
	}
}
