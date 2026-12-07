package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// memCodeCalls is a CodeCallLog in memory. Like a database call, it refuses an ended
// context. err, when set, is the error of each insert.
type memCodeCalls struct {
	mu   sync.Mutex
	rows []sessions.CodeCall
	err  error
}

func (m *memCodeCalls) RecordCodeCall(ctx context.Context, c sessions.CodeCall) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	m.rows = append(m.rows, c)
	return nil
}

func (m *memCodeCalls) all() []sessions.CodeCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]sessions.CodeCall(nil), m.rows...)
}

// exitTool is a terminal tool whose command ends with exit code 2.
type exitTool struct{ echoTool }

func (exitTool) ParallelSafe() bool { return false }
func (exitTool) Run(context.Context, json.RawMessage, *Env) (string, error) {
	return "out\n[exit code: 2]", nil
}

// slowTool is a read_file tool that takes 30 ms.
type slowTool struct{ echoTool }

func (slowTool) Run(context.Context, json.RawMessage, *Env) (string, error) {
	time.Sleep(30 * time.Millisecond)
	return "slow", nil
}

// cancelTool is a web_search tool that ends the context of the script during its run.
type cancelTool struct {
	echoTool
	cancel context.CancelFunc
}

func (c cancelTool) Run(context.Context, json.RawMessage, *Env) (string, error) {
	c.cancel()
	return "done", nil
}

// auditServer returns an RPC server of session s1 and call call_0 with the log and a logger
// into buf.
func auditServer(log CodeCallLog, buf *bytes.Buffer, ts ...Tool) *RPCServer {
	names := make([]string, 0, len(ts))
	for _, t := range ts {
		names = append(names, t.Name())
	}
	env := &Env{SessionID: "s1", Values: map[string]any{}, Log: slog.New(slog.NewTextHandler(buf, nil))}
	return &RPCServer{Reg: regWith(ts...), Env: env, Visible: vis(names...), MaxCalls: 50,
		Ctx: security.WithToolCallID(context.Background(), "call_0"), CodeCalls: log,
		Redactor: security.NewRedactor([]string{"zz-secret-value-123"})}
}

func TestRPCWritesOneRowForEachCall(t *testing.T) {
	log := &memCodeCalls{}
	var buf bytes.Buffer
	s := auditServer(log, &buf, echoAs("web_fetch"), exitTool{echoTool{name: "terminal"}},
		slowTool{echoTool{name: "read_file"}}, echoAs("web_search"))
	sock := listenRPC(t, s)
	start := time.Now()
	c, r := rpcConn(t, sock)
	for _, req := range []string{
		`{"id":1,"tool":"web_fetch","args":{"urls":["https://a.io"]}}`,
		`{"id":2,"tool":"web_fetch","args":{"x":"fail"}}`,
		`{"id":3,"tool":"terminal","args":{"command":"curl -H zz-secret-value-123 https://x.io"}}`,
		`{"id":4,"tool":"read_file","args":{"path":"/tmp/a"}}`,
		`{"id":5,"tool":"web_search","args":{"query":"` + strings.Repeat("x", 300) + `"}}`,
	} {
		rpcSend(t, c, r, req)
	}
	rows := log.all()
	if len(rows) != 5 {
		t.Fatalf("%d rows, want 5: %+v", len(rows), rows)
	}
	for i, row := range rows {
		if row.Seq != i+1 || row.SessionID != "s1" || row.ToolCallID != "call_0" {
			t.Errorf("row %d: %+v", i, row)
		}
		if row.At.Before(start.Add(-time.Second)) || row.At.After(time.Now()) || row.DurationMS < 0 {
			t.Errorf("row %d: time %v, duration %d", i, row.At, row.DurationMS)
		}
	}
	if rows[0].Tool != "web_fetch" || rows[0].ArgsHead != "https://a.io" || rows[0].IsError ||
		rows[0].ResultBytes != len(`web_fetch:{"urls":["https://a.io"]}`) {
		t.Errorf("ok call: %+v", rows[0])
	}
	if !rows[1].IsError || rows[1].ArgsHead != "fail" {
		t.Errorf("an error result is a failure: %+v", rows[1])
	}
	if rows[2].Tool != "terminal" || !rows[2].IsError || strings.Contains(rows[2].ArgsHead, "zz-secret-value-123") ||
		!strings.HasPrefix(rows[2].ArgsHead, "curl -H ") {
		t.Errorf("a nonzero exit is a failure, and the args are redacted: %+v", rows[2])
	}
	if rows[3].DurationMS < 30 || rows[3].IsError {
		t.Errorf("the duration covers the call: %+v", rows[3])
	}
	if n := utf8.RuneCountInString(rows[4].ArgsHead); n > 200 || !strings.HasPrefix(rows[4].ArgsHead, "xxxx") {
		t.Errorf("args_head has at most 200 runes: %d %q", n, rows[4].ArgsHead)
	}
	if ran, failed := s.Counts(); ran != 5 || failed != 2 {
		t.Errorf("Counts() = %d, %d; want 5, 2 (CallFailed counts the exit code)", ran, failed)
	}
}

func TestRPCRefusedNameGetsNoRowAndOneWarning(t *testing.T) {
	log := &memCodeCalls{}
	var buf bytes.Buffer
	s := auditServer(log, &buf, echoAs("web_fetch"), echoAs("memory"))
	sock, stop, err := s.Listen(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c, r := rpcConn(t, sock)
	for _, req := range []string{
		`{"id":1,"tool":"memory","args":{"content":"zz-arg-value"}}`,
		`{"id":2,"tool":"todo_list","args":{}}`,
		`{"id":3,"tool":"memory","args":{}}`,
		`{"id":4,"tool":"web_fetch","args":{"urls":["a"]}}`,
	} {
		rpcSend(t, c, r, req)
	}
	stop()
	rows := log.all()
	if len(rows) != 1 || rows[0].Tool != "web_fetch" || rows[0].Seq != 1 {
		t.Fatalf("only the callable call gets a row, with seq 1: %+v", rows)
	}
	out := buf.String()
	if strings.Count(out, "level=WARN") != 1 || !strings.Contains(out, "memory") ||
		!strings.Contains(out, "todo_list") || !strings.Contains(out, "count=3") {
		t.Fatalf("want one warning with the names and the count: %q", out)
	}
	if strings.Contains(out, "zz-arg-value") {
		t.Fatalf("the warning must hold no args: %q", out)
	}
}

func TestRPCRowsStayAfterCancel(t *testing.T) {
	log := &memCodeCalls{}
	var buf bytes.Buffer
	ctx, cancel := context.WithCancel(security.WithToolCallID(context.Background(), "call_0"))
	defer cancel()
	s := auditServer(log, &buf, cancelTool{echoTool{name: "web_search"}, cancel}, echoAs("web_fetch"))
	s.Ctx = ctx
	sock := listenRPC(t, s)
	c, r := rpcConn(t, sock)
	rpcSend(t, c, r, `{"id":1,"tool":"web_search","args":{"query":"q"}}`)
	// A call after the end of the context never reaches Dispatch and gets no row.
	if resp := rpcSend(t, c, r, `{"id":2,"tool":"web_fetch","args":{"urls":["a"]}}`); resp.OK {
		t.Fatal(resp)
	}
	rows := log.all()
	if len(rows) != 1 || rows[0].Tool != "web_search" {
		t.Fatalf("the row of the call that ran stays after the cancel: %+v", rows)
	}
}

func TestRPCInsertErrorOnlyLogs(t *testing.T) {
	log := &memCodeCalls{err: errors.New("disk full")}
	var buf bytes.Buffer
	sock, stop, err := auditServer(log, &buf, echoAs("web_fetch")).Listen(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if resp := rpc(t, sock, `{"id":1,"tool":"web_fetch","args":{"urls":["a"]}}`); !resp.OK || resp.Result != `web_fetch:{"urls":["a"]}` {
		t.Fatal(resp)
	}
	// stop waits for the server goroutines, so the read of buf does not race.
	stop()
	if out := buf.String(); strings.Count(out, "level=WARN") != 1 || !strings.Contains(out, "disk full") {
		t.Fatalf("want one warning: %q", out)
	}
}

func TestRPCNilCodeCallsWritesNothing(t *testing.T) {
	var buf bytes.Buffer
	s := auditServer(nil, &buf, echoAs("web_fetch"))
	s.CodeCalls = nil
	sock := listenRPC(t, s)
	if resp := rpc(t, sock, `{"id":1,"tool":"web_fetch","args":{"urls":["a"]}}`); !resp.OK {
		t.Fatal(resp)
	}
}

func TestExecuteCodePassesTheAuditLog(t *testing.T) {
	pythonOrSkip(t)
	log := &memCodeCalls{}
	tool := scriptTool(t, regWith(fakeFetch(map[string]string{"a": "AAA"})))
	tool.CodeCalls = log
	src := "from tether_tools import web_fetch, ToolError\nprint(web_fetch(urls=['a']))\n" +
		"try:\n    web_fetch(urls=['missing'])\nexcept ToolError:\n    print('caught')"
	res := regWith(tool).Dispatch(security.WithToolCallID(context.Background(), "call_7"), "execute_code",
		json.RawMessage(code(src)), visEnv("web_fetch"), vis("execute_code"))
	if res.IsError || !strings.Contains(res.Text, "caught") {
		t.Fatalf("%+v", res)
	}
	rows := log.all()
	if len(rows) != 2 || rows[0].ToolCallID != "call_7" || rows[0].SessionID != "s1" ||
		rows[0].ArgsHead != "a" || rows[0].IsError || !rows[1].IsError || rows[1].Seq != 2 {
		t.Fatalf("%+v", rows)
	}
}

func TestArgMain(t *testing.T) {
	long := strings.Repeat("y", 300)
	for _, tc := range []struct{ tool, args, want string }{
		{"terminal", `{"command":"` + long + `"}`, long},
		{"web_fetch", `{"urls":["https://a.io","https://b.io"]}`, "https://a.io +1"},
		{"write_file", `{"path":"/tmp/a","content":"body"}`, "/tmp/a"},
		{"write_file", `{"content":"body"}`, ""},
		{"patch", `{"old_string":"a","new_string":"b"}`, ""},
		{"patch", `{"path":"/tmp/p","old_string":"a"}`, "/tmp/p"},
		{"mcp_x_y", `{"n":1,"q":"hello\nworld"}`, "hello world"},
		{"read_file", `not json`, ""},
	} {
		if got := ArgMain(tc.tool, tc.args); got != tc.want {
			t.Errorf("ArgMain(%s, %s) = %q, want %q", tc.tool, tc.args, got, tc.want)
		}
	}
}
