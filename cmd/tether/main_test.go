package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode"

	"github.com/dnwandana/tether-agent/internal/app"
	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/cron"
	"github.com/dnwandana/tether-agent/internal/dashboard"
	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/learn"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/setup"
	"github.com/dnwandana/tether-agent/internal/skills"
	"github.com/dnwandana/tether-agent/internal/telegram"
	"github.com/dnwandana/tether-agent/internal/update"
)

// run sets the user agent of the provider calls before it starts a command. The value is
// the string of the updater.
func TestRunSetsUserAgent(t *testing.T) {
	t.Cleanup(func() { provider.SetUserAgent("") })
	var ua string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ua = r.Header.Get("User-Agent")
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5"}]}`))
	}))
	t.Cleanup(srv.Close)
	if code := run([]string{"version"}, io.Discard, io.Discard); code != 0 {
		t.Fatalf("exit %d", code)
	}
	_, _ = provider.ListModels(context.Background(), "p",
		config.Provider{Format: "openai", BaseURL: srv.URL + "/v1", APIKey: "k"}, srv.Client())
	if want := "tether-agent/" + version; ua != want {
		t.Fatalf("User-Agent %q, want %q", ua, want)
	}
}

func TestVersionSubcommand(t *testing.T) {
	var out, errb bytes.Buffer
	code := run([]string{"version"}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(out.String(), "tether dev") {
		t.Fatalf("got %q", out.String())
	}
}

func TestUnknownSubcommandFails(t *testing.T) {
	for in, want := range map[string]string{
		"doctr": "unknown command: doctr\nDid you mean \"doctor\"? Run \"tether help\" for the commands.\n",
		"zzz":   "unknown command: zzz\nRun \"tether help\" for the commands.\n",
	} {
		var out, errb bytes.Buffer
		if code := run([]string{in}, &out, &errb); code != 2 {
			t.Fatalf("%s: exit %d", in, code)
		}
		if errb.String() != want || out.Len() != 0 {
			t.Fatalf("%s: stderr %q, stdout %q", in, errb.String(), out.String())
		}
	}
}

func TestDataDirOrder(t *testing.T) {
	t.Setenv("TETHER_HOME", "/tmp/th")
	if dataDir("/x") != "/x" {
		t.Fatal("flag must win")
	}
	if dataDir("") != "/tmp/th" {
		t.Fatal("env second")
	}
	t.Setenv("TETHER_HOME", "")
	home, _ := os.UserHomeDir()
	if dataDir("") != filepath.Join(home, ".tether") {
		t.Fatal("default")
	}
}

func TestSkillsResetSubcommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("TETHER_HOME", home)
	var out, errb bytes.Buffer
	if code := run([]string{"skills", "reset"}, &out, &errb); code != 0 {
		t.Fatalf("reset all: exit %d: %s", code, errb.String())
	}
	for _, name := range []string{"tether-memory", "tether-self", "tether-skills"} {
		if !strings.Contains(out.String(), name) {
			t.Fatalf("reset all output %q lacks %s", out.String(), name)
		}
	}
	p := filepath.Join(home, "skills", "tether-self", "SKILL.md")
	orig, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("edited"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := run([]string{"skills", "reset", "tether-self"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if got, _ := os.ReadFile(p); !bytes.Equal(got, orig) {
		t.Fatal("not restored")
	}
	errb.Reset()
	if code := run([]string{"skills", "reset", "nope"}, &out, &errb); code != 1 {
		t.Fatalf("unknown skill: exit %d", code)
	}
	if !strings.Contains(errb.String(), "nope") {
		t.Fatal(errb.String())
	}
}

func TestSkillsResetDataDirFlag(t *testing.T) {
	t.Setenv("TETHER_HOME", t.TempDir())
	dir := t.TempDir()
	var out, errb bytes.Buffer
	if code := run([]string{"skills", "--data-dir", dir, "reset", "tether-self"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "skills", "tether-self", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
}

func TestSkillsListSubcommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("TETHER_HOME", home)
	ext := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ext, "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ext, "notes", "SKILL.md"), []byte("---\nname: notes\ndescription: Notes. Use when taking notes.\n---\nbody\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "skills", "mine"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "skills", "mine", "SKILL.md"), []byte("---\nname: mine\ndescription: My skill. Use when testing.\n---\nbody\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := "providers:\n  primary:\n    format: openai\n    base_url: http://127.0.0.1:1\n    api_key: x\n    model: m\nskills:\n  external_dirs: [" + ext + "]\n"
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	run([]string{"skills", "reset", "tether-self"}, &out, &errb)
	out.Reset()
	if code := run([]string{"skills", "list"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	lines := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		f := strings.Fields(l)
		if len(f) >= 2 {
			lines[f[0]] = f[1]
		}
	}
	want := map[string]string{"mine": "local", "notes": "external", "tether-self": "builtin"}
	for name, src := range want {
		if lines[name] != src {
			t.Fatalf("%s: got %q, want %q in:\n%s", name, lines[name], src, out.String())
		}
	}
	if !strings.Contains(out.String(), "My skill. Use when testing.") {
		t.Fatal(out.String())
	}
}

func TestSkillsBadUsage(t *testing.T) {
	t.Setenv("TETHER_HOME", t.TempDir())
	var out, errb bytes.Buffer
	if run([]string{"skills"}, &out, &errb) != 2 || run([]string{"skills", "frob"}, &out, &errb) != 2 {
		t.Fatal("want exit 2")
	}
	if run([]string{"skills", "reset", "a", "b"}, &out, &errb) != 2 {
		t.Fatal("want exit 2 for two names")
	}
}

// seedStateDB writes one session with two messages to <dir>/state.db and returns its id.
func seedStateDB(t *testing.T, dir string) string {
	t.Helper()
	d, err := db.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	ctx := context.Background()
	st := sessions.New(d)
	sess, err := st.Create(ctx, sessions.Session{Key: "cli:user", Source: "cli", Title: "trip plan"})
	if err != nil {
		t.Fatal(err)
	}
	st.Append(ctx, sess.ID, provider.Message{Role: provider.RoleUser, Content: "my key is hunter2-super-secret-value"}, sessions.MessageMeta{})
	st.Append(ctx, sess.ID, provider.Message{Role: provider.RoleAssistant, Content: "ok"}, sessions.MessageMeta{Model: "m"})
	return sess.ID
}

func TestSessionsSubcommand(t *testing.T) {
	t.Setenv("TETHER_HOME", t.TempDir())
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("MY_SECRET=hunter2-super-secret-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	id := seedStateDB(t, dir)
	var out, errb bytes.Buffer
	if code := run([]string{"sessions", "export", id, "--data-dir", dir}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	p := filepath.Join(dir, "exports", id+".jsonl")
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode())
	}
	b, _ := os.ReadFile(p)
	if strings.Count(string(b), "\n") != 2 || strings.Contains(string(b), "hunter2-super-secret-value") {
		t.Fatal(string(b))
	}
	if !strings.Contains(string(b), "my key is «MY_SECRET»") {
		t.Fatal("the export must show the label of the secret:", string(b))
	}
	if !strings.Contains(out.String(), p) {
		t.Fatal(out.String())
	}

	alt := filepath.Join(t.TempDir(), "x.jsonl")
	out.Reset()
	if code := run([]string{"sessions", "--data-dir", dir, "export", id, "--out", alt}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if _, err := os.Stat(alt); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	if code := run([]string{"sessions", "list", "--data-dir", dir}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), id) || !strings.Contains(out.String(), "trip plan") || !strings.Contains(out.String(), "\t2") {
		t.Fatalf("%q", out.String())
	}
}

func TestSessionsSubcommandErrors(t *testing.T) {
	t.Setenv("TETHER_HOME", t.TempDir())
	dir := t.TempDir()
	var out, errb bytes.Buffer
	if code := run([]string{"sessions", "list", "--data-dir", dir}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "state.db") {
		t.Fatalf("no db: exit %d: %s", code, errb.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "state.db")); err == nil {
		t.Fatal("list must not create state.db")
	}
	seedStateDB(t, dir)
	errb.Reset()
	if code := run([]string{"sessions", "export", "nope", "--data-dir", dir}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "no session nope") {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "exports", "nope.jsonl")); err == nil {
		t.Fatal("a failed export must not leave a file")
	}
	if run([]string{"sessions"}, &out, &errb) != 2 || run([]string{"sessions", "export"}, &out, &errb) != 2 || run([]string{"sessions", "frob"}, &out, &errb) != 2 {
		t.Fatal("want exit 2")
	}
}

func TestSessionsTrace(t *testing.T) {
	t.Setenv("TETHER_HOME", t.TempDir())
	dir := t.TempDir()
	ctx := context.Background()
	d, err := db.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	st := sessions.New(d)
	sess, err := st.Create(ctx, sessions.Session{Key: "cli:user", Source: "cli", Title: "deploy"})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	at := func(sec int) int64 { return t0.Add(time.Duration(sec) * time.Second).UnixMilli() }
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO messages (session_id, role, content, timestamp) VALUES (?, 'user', 'fix the deploy script', ?)`, []any{sess.ID, at(0)}},
		{`INSERT INTO messages (session_id, role, model, cost_usd, latency_ms, timestamp) VALUES (?, 'assistant', 'm1', 1.00, 6000, ?)`, []any{sess.ID, at(1)}},
		{`INSERT INTO messages (session_id, role, content, tool_call_id, tool_name, is_error, duration_ms, timestamp)
			VALUES (?, 'tool', 'boom', 'c2', 'terminal', 1, 9000, ?)`, []any{sess.ID, at(10)}},
		{`INSERT INTO messages (session_id, role, model, cost_usd, latency_ms, timestamp) VALUES (?, 'assistant', 'm1', 0.50, 2000, ?)`, []any{sess.ID, at(20)}},
		{`INSERT INTO sessions (id, parent_id, kind, started_at) VALUES ('k1', ?, 'subagent', ?)`, []any{sess.ID, at(5)}},
		{`INSERT INTO messages (session_id, role, cost_usd, timestamp) VALUES ('k1', 'assistant', 5.00, ?)`, []any{at(60)}},
		{`INSERT INTO approval_log (at, session_id, decision, source, tool_call_id) VALUES (?, ?, 'allowed', 'mode-full', 'c2')`, []any{at(10), sess.ID}},
		{`INSERT INTO approval_log (at, session_id, decision, source, tool_call_id) VALUES (?, 'k1', 'allowed', 'auto-check', '')`, []any{at(30)}},
		{`INSERT INTO approval_log (at, session_id, decision, source, tool_call_id) VALUES (?, 'k1', 'allowed', 'auto-check', '')`, []any{at(31)}},
		{`INSERT INTO approval_log (at, session_id, decision, source, tool_call_id) VALUES (?, 'k1', 'blocked', 'auto-block', '')`, []any{at(40)}},
	} {
		if _, err := d.ExecContext(ctx, q.sql, q.args...); err != nil {
			t.Fatal(q.sql, err)
		}
	}
	d.Close()

	clock := func(sec int) string { return time.UnixMilli(at(sec)).Local().Format("15:04:05") }
	want := "session\t" + sess.ID + "\n" +
		"title\tdeploy\n" +
		"turn\t1 from the end\n" +
		"start\t" + time.UnixMilli(at(0)).Local().Format(time.DateTime) + "\n" +
		"time\t20s\n" +
		"cost\t$6.50\n" +
		"message\tfix the deploy script\n" +
		"\n" +
		"part\tcount\ttime\tcost\n" +
		"model\t2\t8s\t$1.50\n" +
		"subagents\t1\t55s\t$5.00\n" +
		"\n" +
		"tool\tcalls\terrors\ttime\n" +
		"terminal\t1\t1\t9s\n" +
		"\n" +
		"approval\tcount\n" +
		"auto-check\t2\n" +
		"auto-block\t1\n" +
		"mode-full\t1\n" +
		"\n" +
		"at\tkind\tname\ttime\tcost\terror\n" +
		clock(1) + "\tmodel\tm1\t6s\t$1.00\n" +
		clock(10) + "\ttool\tterminal\t9s\t\tyes\n" +
		clock(20) + "\tmodel\tm1\t2s\t$0.50\n"
	var out, errb bytes.Buffer
	if code := run([]string{"sessions", "trace", sess.ID, "--data-dir", dir}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if out.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out.String(), want)
	}

	// The session has one finished turn.
	out.Reset()
	errb.Reset()
	if code := run([]string{"sessions", "trace", sess.ID, "--turn", "2", "--data-dir", dir}, &out, &errb); code != 1 ||
		!strings.Contains(errb.String(), "sessions trace: the session has fewer than 2 finished turns") {
		t.Fatalf("exit %d: %s", code, errb.String())
	}

	// An unknown id gives the usage error of sessions.
	errb.Reset()
	if code := run([]string{"sessions", "trace", "nope", "--data-dir", dir}, &out, &errb); code != 2 ||
		!strings.Contains(errb.String(), "sessions: no session nope\nusage: tether sessions <command> [flags]\n") {
		t.Fatalf("exit %d: %s", code, errb.String())
	}

	// A turn that still runs is skipped.
	d, err = db.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := sessions.New(d).UpsertMarker(ctx, "cli:user", sess.ID, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	d.Close()
	out.Reset()
	if code := run([]string{"sessions", "trace", sess.ID, "--data-dir", dir}, &out, &errb); code != 0 ||
		out.String() != "No finished turn in this session yet.\n" {
		t.Fatalf("exit %d: %q", code, out.String())
	}

	// The usage errors.
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"sessions"}, "a command is needed: list, export, or trace"},
		{[]string{"sessions", "trace"}, "trace needs a session id"},
		{[]string{"sessions", "trace", "a", "b"}, "unexpected argument: b"},
		{[]string{"sessions", "list", "--turn", "2"}, "--turn needs trace"},
		{[]string{"sessions", "trace", "a", "--turn", "0"}, "--turn must be 1 or more"},
	} {
		errb.Reset()
		if code := run(append(c.args, "--data-dir", dir), &out, &errb); code != 2 || !strings.Contains(errb.String(), c.want) {
			t.Fatalf("%v: exit %d: %s", c.args, code, errb.String())
		}
	}
}

// TestSessionsTraceScriptCalls prints the inner calls of a script after its execute_code line,
// with the args redacted at read time.
func TestSessionsTraceScriptCalls(t *testing.T) {
	t.Setenv("TETHER_HOME", t.TempDir())
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("MY_SECRET=hunter2-super-secret-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	d, err := db.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	st := sessions.New(d)
	sess, err := st.Create(ctx, sessions.Session{Key: "cli:user", Source: "cli", Title: "scripts"})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	at := func(sec int) int64 { return t0.Add(time.Duration(sec) * time.Second).UnixMilli() }
	calls := `[{"ID":"call_0","Name":"execute_code","Args":"{}"}]`
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO messages (session_id, role, content, timestamp) VALUES (?, 'user', 'run the scripts', ?)`, []any{sess.ID, at(0)}},
		{`INSERT INTO messages (session_id, role, model, cost_usd, latency_ms, tool_calls, timestamp)
			VALUES (?, 'assistant', 'm1', 0.10, 1000, ?, ?)`, []any{sess.ID, calls, at(1)}},
		{`INSERT INTO messages (session_id, role, content, tool_call_id, tool_name, is_error, duration_ms, timestamp)
			VALUES (?, 'tool', 'done', 'call_0', 'execute_code', 0, 3000, ?)`, []any{sess.ID, at(4)}},
		{`INSERT INTO messages (session_id, role, model, cost_usd, latency_ms, timestamp) VALUES (?, 'assistant', 'm1', 0.05, 1000, ?)`, []any{sess.ID, at(5)}},
	} {
		if _, err := d.ExecContext(ctx, q.sql, q.args...); err != nil {
			t.Fatal(q.sql, err)
		}
	}
	for _, c := range []sessions.CodeCall{
		{SessionID: sess.ID, ToolCallID: "call_0", Seq: 1, Tool: "web_fetch", ArgsHead: "https://a.test/page",
			ResultBytes: 10, DurationMS: 1000, At: time.UnixMilli(at(2))},
		{SessionID: sess.ID, ToolCallID: "call_0", Seq: 2, Tool: "terminal", ArgsHead: "echo hunter2-super-secret-value",
			ResultBytes: 5, IsError: true, DurationMS: 200, At: time.UnixMilli(at(3))},
	} {
		if err := st.RecordCodeCall(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	d.Close()

	clock := func(sec int) string { return time.UnixMilli(at(sec)).Local().Format("15:04:05") }
	want := clock(4) + "\ttool\texecute_code\t3s\n" +
		clock(2) + "\tscript\t#1 web_fetch\t1s\t\t\thttps://a.test/page\n" +
		clock(3) + "\tscript\t#2 terminal\t0s\t\tyes\techo «MY_SECRET»\n" +
		clock(5) + "\tmodel\tm1\t1s\t$0.05\n"
	var out, errb bytes.Buffer
	if code := run([]string{"sessions", "trace", sess.ID, "--data-dir", dir}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), want) || strings.Contains(out.String(), "hunter2") {
		t.Fatalf("got:\n%s\nwant a part:\n%s", out.String(), want)
	}
}

func TestChatSubcommand(t *testing.T) {
	sse, err := os.ReadFile("../../internal/provider/testdata/openai_text_stream.sse")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(sse)
	}))
	defer srv.Close()
	t.Setenv("TETHER_HOME", t.TempDir())
	dir := t.TempDir()
	cfg := "providers:\n  primary:\n    format: openai\n    base_url: " + srv.URL + "\n    api_key: ${MY_KEY}\n    model: m\npricing:\n  sources: []\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("MY_KEY=sk-test-key-123456\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdin = strings.NewReader("hello\n")
	defer func() { stdin = os.Stdin }()
	var out, errb bytes.Buffer
	if code := run([]string{"chat", "--data-dir", dir, "--log-level", "debug"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "Hello, world.") || errb.Len() != 0 {
		t.Fatalf("out %q, err %q", out.String(), errb.String())
	}
	logb, err := os.ReadFile(filepath.Join(dir, "logs", "tether.log"))
	if err != nil || !strings.Contains(string(logb), "turn end") {
		t.Fatal(string(logb), err)
	}

	d, err := db.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	key := "cli:" + osUserName()
	sess, err := sessions.New(d).Active(context.Background(), key)
	if err != nil || sess == nil {
		t.Fatal(key, sess, err)
	}

	// --log-stderr sends the logs to stderr.
	stdin = strings.NewReader("again\n")
	out.Reset()
	if code := run([]string{"chat", "--data-dir", dir, "--log-stderr"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(errb.String(), "turn end") {
		t.Fatalf("err %q", errb.String())
	}
}

func TestChatNeedsProvider(t *testing.T) {
	t.Setenv("TETHER_HOME", t.TempDir())
	stdin = strings.NewReader("")
	defer func() { stdin = os.Stdin }()
	var out, errb bytes.Buffer
	if code := run([]string{"chat", "--data-dir", t.TempDir()}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "providers.primary") {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
}

// seedPairing writes a pending pairing code for user 6 to <dir>/state.db and returns the code.
func seedPairing(t *testing.T, dir string) string {
	t.Helper()
	d, err := db.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	p := &telegram.Pairing{DB: d}
	code, _, err := p.Request(context.Background(), "telegram", "6", "ana")
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func TestPairingSubcommand(t *testing.T) {
	t.Setenv("TETHER_HOME", t.TempDir())
	dir := t.TempDir()
	code := seedPairing(t, dir)
	var out, errb bytes.Buffer
	if c := run([]string{"pairing", "--data-dir", dir, "list"}, &out, &errb); c != 0 {
		t.Fatalf("exit %d: %s", c, errb.String())
	}
	if !strings.Contains(out.String(), "ana") || !strings.Contains(out.String(), "pending") || strings.Contains(out.String(), code) {
		t.Fatalf("%q", out.String())
	}
	out.Reset()
	if c := run([]string{"pairing", "approve", "telegram", strings.ToLower(code), "--data-dir", dir}, &out, &errb); c != 0 {
		t.Fatalf("exit %d: %s", c, errb.String())
	}
	if !strings.Contains(out.String(), "Approved! User 6 on telegram") {
		t.Fatalf("%q", out.String())
	}
	out.Reset()
	if c := run([]string{"pairing", "list", "telegram", "--data-dir", dir}, &out, &errb); c != 0 {
		t.Fatalf("exit %d: %s", c, errb.String())
	}
	if !strings.Contains(out.String(), "6") || !strings.Contains(out.String(), "approved") {
		t.Fatalf("%q", out.String())
	}
	// The short form uses the telegram platform.
	out.Reset()
	if c := run([]string{"pairing", "revoke", "6", "--data-dir", dir}, &out, &errb); c != 0 {
		t.Fatalf("exit %d: %s", c, errb.String())
	}
	if !strings.Contains(out.String(), "Revoked access for user 6 on telegram") {
		t.Fatalf("%q", out.String())
	}
	out.Reset()
	if c := run([]string{"pairing", "list", "--data-dir", dir}, &out, &errb); c != 0 || !strings.Contains(out.String(), "No pairing data") {
		t.Fatalf("exit %d: %q", c, out.String())
	}
}

func TestPairingSubcommandErrors(t *testing.T) {
	t.Setenv("TETHER_HOME", t.TempDir())
	dir := t.TempDir()
	var out, errb bytes.Buffer
	if c := run([]string{"pairing", "list", "--data-dir", dir}, &out, &errb); c != 1 || !strings.Contains(errb.String(), "state.db") {
		t.Fatalf("no db: exit %d: %s", c, errb.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "state.db")); err == nil {
		t.Fatal("list must not create state.db")
	}
	seedPairing(t, dir)
	errb.Reset()
	if c := run([]string{"pairing", "approve", "AAAAAAAA", "--data-dir", dir}, &out, &errb); c != 1 || !strings.Contains(errb.String(), "not found or expired") {
		t.Fatalf("exit %d: %s", c, errb.String())
	}
	errb.Reset()
	if c := run([]string{"pairing", "revoke", "telegram", "99", "--data-dir", dir}, &out, &errb); c != 1 || !strings.Contains(errb.String(), "User 99 not found") {
		t.Fatalf("exit %d: %s", c, errb.String())
	}
	for i := 0; i < 5; i++ {
		run([]string{"pairing", "approve", "AAAAAAAA", "--data-dir", dir}, &out, &errb)
	}
	errb.Reset()
	if c := run([]string{"pairing", "approve", "AAAAAAAA", "--data-dir", dir}, &out, &errb); c != 1 || !strings.Contains(errb.String(), "locked") {
		t.Fatalf("exit %d: %s", c, errb.String())
	}
	if run([]string{"pairing"}, &out, &errb) != 2 || run([]string{"pairing", "approve"}, &out, &errb) != 2 ||
		run([]string{"pairing", "revoke", "a", "b", "c"}, &out, &errb) != 2 || run([]string{"pairing", "frob"}, &out, &errb) != 2 {
		t.Fatal("want exit 2")
	}
}

// writeChatConfig writes a config.yaml for a fake provider at url and no price sources.
func writeChatConfig(t *testing.T, dir, url string) {
	t.Helper()
	cfg := "providers:\n  primary:\n    format: openai\n    base_url: " + url + "\n    api_key: k\n    model: m\npricing:\n  sources: []\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestGatewaySubcommandLockAndChat(t *testing.T) {
	// An INVOCATION_ID from the environment turns on the unit check and the exit code 75.
	t.Setenv("INVOCATION_ID", "")
	sse, err := os.ReadFile("../../internal/provider/testdata/openai_text_stream.sse")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(sse)
	}))
	defer srv.Close()
	t.Setenv("TETHER_HOME", t.TempDir())
	t.Setenv("TETHER_PPROF", "")
	dir := t.TempDir()
	writeChatConfig(t, dir, srv.URL)

	gctx, cancel := context.WithCancel(context.Background())
	gatewayContext = func() context.Context { return gctx }
	defer func() { gatewayContext = context.Background }()
	exit := make(chan int, 1)
	var gout, gerr bytes.Buffer
	go func() { exit <- run([]string{"gateway", "--data-dir", dir}, &gout, &gerr) }()
	lock := filepath.Join(dir, "gateway.lock")
	deadline := time.Now().Add(5 * time.Second)
	for {
		b, _ := os.ReadFile(lock)
		if strings.TrimSpace(string(b)) == strconv.Itoa(os.Getpid()) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the gateway did not take the lock")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// A second gateway refuses to start and names the PID.
	var out, errb bytes.Buffer
	if code := run([]string{"gateway", "--data-dir", dir}, &out, &errb); code != 1 ||
		!strings.Contains(errb.String(), fmt.Sprintf("another gateway is running (pid %d)", os.Getpid())) {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	// A chat starts next to the gateway.
	stdin = strings.NewReader("hello\n")
	defer func() { stdin = os.Stdin }()
	out.Reset()
	errb.Reset()
	if code := run([]string{"chat", "--data-dir", dir}, &out, &errb); code != 0 || !strings.Contains(out.String(), "Hello, world.") {
		t.Fatalf("exit %d: %q %q", code, out.String(), errb.String())
	}

	cancel()
	select {
	case code := <-exit:
		if code != 0 {
			t.Fatalf("exit %d: %s", code, gerr.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the gateway did not stop")
	}
	logb, _ := os.ReadFile(filepath.Join(dir, "logs", "tether.log"))
	if !strings.Contains(string(logb), "gateway started") || !strings.Contains(string(logb), "gateway stopped") {
		t.Fatal(string(logb))
	}
}

func TestGatewayPprofMustBeLoopback(t *testing.T) {
	t.Setenv("TETHER_HOME", t.TempDir())
	dir := t.TempDir()
	writeChatConfig(t, dir, "http://127.0.0.1:1")
	t.Setenv("TETHER_PPROF", "0.0.0.0:0")
	var out, errb bytes.Buffer
	if code := run([]string{"gateway", "--data-dir", dir}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "loopback") {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	srv, err := startPprof("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv.Close()
}

func TestUsageSubcommand(t *testing.T) {
	t.Setenv("TETHER_HOME", t.TempDir())
	dir := t.TempDir()
	var out, errb bytes.Buffer
	if code := run([]string{"usage", "--data-dir", dir}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "state.db") {
		t.Fatalf("no db: exit %d: %s", code, errb.String())
	}
	// The usage subcommand reads only state.db, so a config that does not load gives no
	// warning.
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("providers: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	st := sessions.New(d)
	ctx := context.Background()
	sess, _ := st.Create(ctx, sessions.Session{Key: "cli:user"})
	st.Append(ctx, sess.ID, provider.Message{Role: provider.RoleAssistant, Content: "a"},
		sessions.MessageMeta{Model: "glm-4.7", Provider: "primary", Usage: provider.Usage{InputTokens: 3410000}})
	st.Append(ctx, sess.ID, provider.Message{Role: provider.RoleAssistant, Content: "b"},
		sessions.MessageMeta{Model: "z-ai/glm-4.7", Provider: "openrouter", CostUSD: new(0.07)})
	d.Close()
	for _, c := range []struct {
		args []string
		head string
	}{
		{[]string{"usage", "--data-dir", dir}, "Usage today (all chats):\n"},
		{[]string{"usage", "30d", "--data-dir", dir}, "Usage 30 days (all chats):\n"},
		{[]string{"usage", "all", "--data-dir", dir}, "Usage all time (all chats):\n"},
	} {
		out.Reset()
		errb.Reset()
		if code := run(c.args, &out, &errb); code != 0 {
			t.Fatalf("%v: exit %d: %s", c.args, code, errb.String())
		}
		if !strings.HasPrefix(out.String(), c.head) {
			t.Fatalf("%v: want the header %q:\n%s", c.args, c.head, out.String())
		}
		for _, want := range []string{"3.41M", "$0.07", "tok/s", "cached", "cache 0 · hit 0%"} {
			if !strings.Contains(out.String(), want) {
				t.Fatal(c.args, want, out.String())
			}
		}
		if strings.Contains(out.String(), "flat") || errb.Len() != 0 {
			t.Fatalf("%v: stdout:\n%s\nstderr:\n%s", c.args, out.String(), errb.String())
		}
	}
	if code := run([]string{"usage", "1y", "--data-dir", dir}, &out, &errb); code != 2 {
		t.Fatal("want exit 2 for a bad range")
	}
}

func TestGatewayTelegramNeedsToken(t *testing.T) {
	t.Setenv("TETHER_HOME", t.TempDir())
	t.Setenv("TETHER_PPROF", "")
	t.Setenv("TELEGRAM_BOT_TOKEN", "")
	dir := t.TempDir()
	writeChatConfig(t, dir, "http://127.0.0.1:1")
	f, err := os.OpenFile(filepath.Join(dir, "config.yaml"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("telegram:\n  enabled: true\n")
	f.Close()
	var out, errb bytes.Buffer
	if code := run([]string{"gateway", "--data-dir", dir}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "bot token") {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
}

func TestGatewayStartsTelegramAndCron(t *testing.T) {
	// An INVOCATION_ID from the environment turns on the unit check and the exit code 75.
	t.Setenv("INVOCATION_ID", "")
	var (
		mu    sync.Mutex
		calls []string
	)
	bot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		mu.Lock()
		calls = append(calls, method)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "getMe":
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":99,"is_bot":true,"username":"tether_bot"}}`))
		case "getUpdates":
			// A short long poll, so the loop does not spin.
			select {
			case <-time.After(50 * time.Millisecond):
			case <-r.Context().Done():
			}
			_, _ = w.Write([]byte(`{"ok":true,"result":[]}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
		}
	}))
	defer bot.Close()
	telegramBaseURL = bot.URL
	defer func() { telegramBaseURL = "" }()
	t.Setenv("TETHER_HOME", t.TempDir())
	t.Setenv("TETHER_PPROF", "")
	dir := t.TempDir()
	writeChatConfig(t, dir, "http://127.0.0.1:1")
	f, err := os.OpenFile(filepath.Join(dir, "config.yaml"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("telegram:\n  enabled: true\n  bot_token: T\n")
	f.Close()

	gctx, cancel := context.WithCancel(context.Background())
	gatewayContext = func() context.Context { return gctx }
	defer func() { gatewayContext = context.Background }()
	exit := make(chan int, 1)
	var gout, gerr bytes.Buffer
	go func() { exit <- run([]string{"gateway", "--data-dir", dir}, &gout, &gerr) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		got := strings.Join(calls, " ")
		mu.Unlock()
		if strings.Contains(got, "getMe") && strings.Contains(got, "setMyCommands") && strings.Contains(got, "getUpdates") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the Telegram channel did not start: ", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case code := <-exit:
		if code != 0 {
			t.Fatalf("exit %d: %s", code, gerr.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the gateway did not stop")
	}
	logb, _ := os.ReadFile(filepath.Join(dir, "logs", "tether.log"))
	if !strings.Contains(string(logb), "telegram channel started") || !strings.Contains(string(logb), `"channels":1`) {
		t.Fatal(string(logb))
	}
}

func TestDoctorExitCode(t *testing.T) {
	t.Setenv("TETHER_HOME", t.TempDir())
	// A fake GitHub API: the test binary is a dev build, so the release check sends no request.
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tag_name":"v0.9.0","published_at":"2026-10-20T10:00:00Z","assets":[]}`))
	}))
	defer gh.Close()
	oldAPI := doctorReleaseAPI
	doctorReleaseAPI = gh.URL
	t.Cleanup(func() { doctorReleaseAPI = oldAPI })
	// No config: providers.primary is missing, so the config check fails.
	dir := t.TempDir()
	var out, errb bytes.Buffer
	if code := run([]string{"doctor", "--data-dir", dir}, &out, &errb); code != 1 {
		t.Fatalf("exit %d: %s %s", code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "✗ config") || !strings.Contains(out.String(), "→ run tether setup") {
		t.Fatal(out.String())
	}
	if !strings.Contains(out.String(), "✓ release: dev build; the release check is off") {
		t.Fatal(out.String())
	}

	sse, err := os.ReadFile("../../internal/provider/testdata/openai_text_stream.sse")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(sse)
	}))
	defer srv.Close()
	writeChatConfig(t, dir, srv.URL)
	out.Reset()
	if code := run([]string{"doctor", "--data-dir", dir}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s %s", code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "✓ provider primary: model m answered") {
		t.Fatal(out.String())
	}
}

func TestSetupSubcommand(t *testing.T) {
	t.Setenv("TETHER_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	oldCheck := checkRootUnit
	checkRootUnit = func(bool, bool) error { return nil }
	t.Cleanup(func() { checkRootUnit = oldCheck })
	sse, err := os.ReadFile("../../internal/provider/testdata/openai_text_stream.sse")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(sse)
	}))
	defer srv.Close()
	dir := t.TempDir()
	stdin = strings.NewReader("12\nopenai\n" + srv.URL + "\nsk-setup-key-123\nm\nn\nn\nn\n")
	defer func() { stdin = os.Stdin }()
	var out, errb bytes.Buffer
	if code := run([]string{"setup", "--data-dir", dir}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s %s", code, out.String(), errb.String())
	}
	cfg, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil || !strings.Contains(string(cfg), "${PRIMARY_API_KEY}") {
		t.Fatal(string(cfg), err)
	}
	if !strings.Contains(out.String(), "The setup is complete") {
		t.Fatal(out.String())
	}
	// The input ends before the model: the setup fails.
	stdin = strings.NewReader("")
	if code := run([]string{"setup", "--data-dir", t.TempDir()}, &out, &errb); code != 1 {
		t.Fatalf("exit %d", code)
	}
}

func TestGiveToSudoUser(t *testing.T) {
	oldEUID, oldChown := geteuid, lchown
	t.Cleanup(func() { geteuid, lchown = oldEUID, oldChown })
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "memory"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"config.yaml", ".env", "memory/memory.md"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	lchown = func(path string, uid, gid int) error {
		if uid != 1000 || gid != 1001 {
			t.Fatalf("chown %s to %d:%d", path, uid, gid)
		}
		rel, _ := filepath.Rel(dir, path)
		got = append(got, rel)
		return nil
	}
	t.Setenv("SUDO_UID", "1000")
	t.Setenv("SUDO_GID", "1001")

	geteuid = func() int { return 0 }
	if err := giveToSudoUser(dir); err != nil {
		t.Fatal(err)
	}
	want := []string{".", ".env", "config.yaml", "memory", "memory/memory.md"}
	if !slices.Equal(got, want) {
		t.Fatalf("chown %v, want %v", got, want)
	}

	// Not root, root as the sudo user, or no sudo: nothing changes.
	got = nil
	geteuid = func() int { return 1000 }
	if err := giveToSudoUser(dir); err != nil || got != nil {
		t.Fatalf("not root: %v %v", got, err)
	}
	geteuid = func() int { return 0 }
	t.Setenv("SUDO_UID", "0")
	if err := giveToSudoUser(dir); err != nil || got != nil {
		t.Fatalf("sudo user is root: %v %v", got, err)
	}
	t.Setenv("SUDO_UID", "")
	if err := giveToSudoUser(dir); err != nil || got != nil {
		t.Fatalf("no sudo: %v %v", got, err)
	}
}

func TestGenToolsDocSubcommand(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"gen-tools-doc"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	for _, want := range []string{"# Tools", "## terminal", "### terminal", "### execute_code", "```json"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("no %q in the doc", want)
		}
	}
	if code := run([]string{"gen-tools-doc", "x"}, &out, &errb); code != 2 {
		t.Fatalf("exit %d", code)
	}
}

// stopEvents records the steps of a gateway stop in order.
type stopEvents struct {
	mu  sync.Mutex
	got []string
}

func (e *stopEvents) add(s string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.got = append(e.got, s)
}

func (e *stopEvents) list() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return strings.Join(e.got, " ")
}

func TestStopGatewayOrder(t *testing.T) {
	ev := &stopEvents{}
	never := make(chan struct{})
	done := make(chan struct{})
	close(done)
	var logb bytes.Buffer
	s := gatewayStop{
		drain:       time.Second,
		grace:       100 * time.Millisecond,
		stopReceive: func() { ev.add("receive") },
		waitTurns: func(d time.Duration) bool {
			ev.add("drain:" + d.String())
			return true
		},
		stopWork: func() { ev.add("work") },
		waits: []stopWait{
			{name: "channels", wait: waitChan(done)},
			{name: "cron", wait: waitChan(never)},
			{name: "batches", wait: func(time.Duration) bool { ev.add("batches"); return true }},
		},
		log: slog.New(slog.NewTextHandler(&logb, nil)),
	}
	start := time.Now()
	s.run()
	if got := ev.list(); got != "receive drain:1s work batches" {
		t.Fatal("the order must be: stop the receive loops, drain the turns, cancel the work, wait:", got)
	}
	if el := time.Since(start); el > time.Second {
		t.Fatal("the wait for the cancelled work must keep its bound:", el)
	}
	if !strings.Contains(logb.String(), "part=cron") || strings.Contains(logb.String(), "part=channels") {
		t.Fatal(logb.String())
	}
}

func TestStopGatewayCancelsTurnsAfterTheDrain(t *testing.T) {
	ev := &stopEvents{}
	var logb bytes.Buffer
	s := gatewayStop{
		drain:       10 * time.Millisecond,
		grace:       10 * time.Millisecond,
		stopReceive: func() { ev.add("receive") },
		waitTurns:   func(time.Duration) bool { ev.add("drain"); return false },
		stopWork:    func() { ev.add("work") },
		log:         slog.New(slog.NewTextHandler(&logb, nil)),
	}
	s.run()
	if got := ev.list(); got != "receive drain work" || !strings.Contains(logb.String(), "did not end in time") {
		t.Fatal(got, logb.String())
	}
}

func TestStopGatewayLogsTheRealWait(t *testing.T) {
	var logb bytes.Buffer
	s := gatewayStop{drain: time.Second, grace: 10 * time.Millisecond,
		stopReceive: func() {}, stopWork: func() {},
		waitTurns: func(time.Duration) bool { time.Sleep(20 * time.Millisecond); return true },
		log:       slog.New(slog.NewTextHandler(&logb, nil))}
	s.run()
	if !strings.Contains(logb.String(), `msg="gateway: all turns ended"`) || !strings.Contains(logb.String(), "wait=") {
		t.Fatal(logb.String())
	}
}

func TestDrainOf(t *testing.T) {
	cfg := config.Default()
	if got := drainOf(&cfg); got != 180*time.Second {
		t.Fatal(got)
	}
	cfg.Agent.RestartDrainTimeoutS = 1
	if got := drainOf(&cfg); got != time.Second {
		t.Fatal(got)
	}
	cfg.Agent.RestartDrainTimeoutS = 0
	if got := drainOf(&cfg); got != 0 {
		t.Fatal(got)
	}
}

// runGatewayForLog starts the gateway on a data folder with the extra config text, waits
// for the start, stops the gateway, and returns the log text.
func runGatewayForLog(t *testing.T, extraConfig string) string {
	t.Helper()
	t.Setenv("TETHER_HOME", t.TempDir())
	t.Setenv("TETHER_PPROF", "")
	dir := t.TempDir()
	writeChatConfig(t, dir, "http://127.0.0.1:1")
	if extraConfig != "" {
		f, err := os.OpenFile(filepath.Join(dir, "config.yaml"), os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(extraConfig)
		f.Close()
	}
	gctx, cancel := context.WithCancel(context.Background())
	gatewayContext = func() context.Context { return gctx }
	t.Cleanup(func() { gatewayContext = context.Background })
	exit := make(chan int, 1)
	var gout, gerr bytes.Buffer
	go func() { exit <- run([]string{"gateway", "--data-dir", dir}, &gout, &gerr) }()
	logPath := filepath.Join(dir, "logs", "tether.log")
	deadline := time.Now().Add(5 * time.Second)
	for {
		b, _ := os.ReadFile(logPath)
		if strings.Contains(string(b), "gateway started") {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("the gateway did not start: ", gerr.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case code := <-exit:
		if code != 0 {
			t.Fatalf("exit %d: %s", code, gerr.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the gateway did not stop")
	}
	b, _ := os.ReadFile(logPath)
	return string(b)
}

func TestGatewayStoppingLogsTheDrain(t *testing.T) {
	t.Setenv("INVOCATION_ID", "")
	got := runGatewayForLog(t, "agent:\n  restart_drain_timeout_s: 1\n")
	if !strings.Contains(got, `"msg":"gateway stopping"`) || !strings.Contains(got, `"drain":"1s"`) {
		t.Fatal(got)
	}
}

func TestGatewayBootWarnsAboutAnOldUnit(t *testing.T) {
	unit := filepath.Join(t.TempDir(), "tether.service")
	if err := os.WriteFile(unit, []byte("[Service]\nExecStart=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := gatewayUnitPaths
	gatewayUnitPaths = []string{unit}
	t.Cleanup(func() { gatewayUnitPaths = old })

	t.Setenv("INVOCATION_ID", "x")
	got := runGatewayForLog(t, "")
	if !strings.Contains(got, "gateway: the systemd unit is old") ||
		!strings.Contains(got, "The unit has no TimeoutStopSec, so systemd stops the gateway after 90 s. The drain is 180 s.") {
		t.Fatal(got)
	}

	t.Setenv("INVOCATION_ID", "")
	got = runGatewayForLog(t, "")
	if strings.Contains(got, "the systemd unit is old") {
		t.Fatal("no warning is expected outside systemd: ", got)
	}
}

func TestGatewayFirstSignalRestoresTheDefault(t *testing.T) {
	// An INVOCATION_ID from the environment turns on the unit check and the exit code 75.
	t.Setenv("INVOCATION_ID", "")
	t.Setenv("TETHER_HOME", t.TempDir())
	t.Setenv("TETHER_PPROF", "")
	dir := t.TempDir()
	writeChatConfig(t, dir, "http://127.0.0.1:1")
	gctx, cancel := context.WithCancel(context.Background())
	var once sync.Once
	stoppedAtEnd := make(chan bool, 1)
	notifyContext = func(context.Context, ...os.Signal) (context.Context, context.CancelFunc) {
		return gctx, func() {
			once.Do(func() {
				b, _ := os.ReadFile(filepath.Join(dir, "logs", "tether.log"))
				stoppedAtEnd <- strings.Contains(string(b), "gateway stopped")
			})
		}
	}
	defer func() { notifyContext = signal.NotifyContext }()
	exit := make(chan int, 1)
	var gout, gerr bytes.Buffer
	go func() { exit <- run([]string{"gateway", "--data-dir", dir}, &gout, &gerr) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		b, _ := os.ReadFile(filepath.Join(dir, "logs", "tether.log"))
		if strings.Contains(string(b), "gateway started") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the gateway did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case code := <-exit:
		if code != 0 {
			t.Fatalf("exit %d: %s", code, gerr.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the gateway did not stop")
	}
	if <-stoppedAtEnd {
		t.Fatal("the gateway must restore the default signal action at the first signal, so that a second signal ends the process")
	}
}

func TestCommandBadUsage(t *testing.T) {
	t.Setenv("TETHER_HOME", t.TempDir())
	for _, name := range []string{"chat", "gateway", "doctor", "setup", "version"} {
		h, _ := findHelp(name)
		for _, c := range []struct{ arg, reason string }{
			{"--verbose", "unknown flag --verbose"},
			{"extra", "unexpected argument: extra"},
		} {
			var out, errb bytes.Buffer
			want := name + ": " + c.reason + "\nusage: " + h.Usage + "\nRun \"tether " + name + " help\" for the details.\n"
			if code := run([]string{name, c.arg}, &out, &errb); code != 2 || errb.String() != want {
				t.Errorf("%s %s: exit %d %q", name, c.arg, code, errb.String())
			}
		}
	}
}

func TestHelpFlagAfterOtherFlags(t *testing.T) {
	dir := t.TempDir()
	var out, errb bytes.Buffer
	if code := run([]string{"chat", "--data-dir", dir, "--help"}, &out, &errb); code != 0 || out.String() != commandHelp("chat") {
		t.Fatalf("exit %d %q", code, errb.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "state.db")); err == nil {
		t.Fatal("help must not start the chat")
	}
}

func TestVersionTakesNoDataDir(t *testing.T) {
	var out, errb bytes.Buffer
	code := run([]string{"version", "--data-dir", "d"}, &out, &errb)
	first, _, _ := strings.Cut(errb.String(), "\n")
	if code != 2 || first != "version: unknown flag --data-dir" {
		t.Fatalf("exit %d %q", code, errb.String())
	}
	if out.Len() != 0 {
		t.Fatalf("stdout %q", out.String())
	}
}

func TestSubcommandBadUsage(t *testing.T) {
	t.Setenv("TETHER_HOME", t.TempDir())
	for _, c := range []struct {
		args   []string
		reason string
	}{
		{[]string{"skills"}, "a command is needed: list, install, check, update, uninstall, reset, stale, keep, unkeep, restore, archived, log, undo, or curate"},
		{[]string{"skills", "frob"}, "unknown command: frob"},
		{[]string{"skills", "list", "x"}, "unexpected argument: x"},
		{[]string{"skills", "reset", "a", "b"}, "unexpected argument: b"},
		{[]string{"sessions"}, "a command is needed: list, export, or trace"},
		{[]string{"sessions", "export"}, "export needs a session id"},
		{[]string{"sessions", "export", "a", "b"}, "unexpected argument: b"},
		{[]string{"sessions", "frob"}, "unknown command: frob"},
		{[]string{"pairing"}, "a command is needed: list, approve, or revoke"},
		{[]string{"pairing", "approve"}, "approve needs a code"},
		{[]string{"pairing", "revoke"}, "revoke needs a user id"},
		{[]string{"pairing", "revoke", "a", "b", "c"}, "unexpected argument: c"},
		{[]string{"pairing", "frob"}, "unknown command: frob"},
		{[]string{"usage", "90d"}, "unknown range 90d; use today, 7d, 30d, or all"},
		{[]string{"usage", "7d", "x"}, "unexpected argument: x"},
		{[]string{"sessions", "--verbose"}, "unknown flag --verbose"},
	} {
		name := c.args[0]
		h, _ := findHelp(name)
		want := name + ": " + c.reason + "\nusage: " + h.Usage + "\nRun \"tether " + name + " help\" for the details.\n"
		var out, errb bytes.Buffer
		if code := run(c.args, &out, &errb); code != 2 || errb.String() != want {
			t.Errorf("%v: exit %d %q", c.args, code, errb.String())
		}
	}
}

// withTerminal sets stdioIsTerminal and stdin for one test and restores them.
func withTerminal(t *testing.T, term bool, input string) {
	t.Helper()
	oldTerm, oldIn := stdioIsTerminal, stdin
	stdioIsTerminal = func() bool { return term }
	stdin = strings.NewReader(input)
	t.Cleanup(func() { stdioIsTerminal, stdin = oldTerm, oldIn })
}

// skillsHome makes a data folder with a minimal config, sets TETHER_HOME to
// it, and returns it. The config stops the config warning on stderr.
func skillsHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("TETHER_HOME", home)
	cfg := "providers:\n  primary:\n    format: openai\n    base_url: http://127.0.0.1:1\n    api_key: x\n    model: m\n"
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

// writeTestSkill writes dir/SKILL.md for a skill with the given name.
func writeTestSkill(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "---\nname: " + name + "\ndescription: A demo skill. Use when testing.\n---\nSay hello.\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSkillsInstallLocal(t *testing.T) {
	home := skillsHome(t)
	src := t.TempDir()
	writeTestSkill(t, src, "demo")
	withTerminal(t, true, "y\n")
	var out, errb bytes.Buffer
	if code := run([]string{"skills", "install", src}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if _, err := os.Stat(filepath.Join(home, "skills", "demo", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`Install "demo"? [y/N]`, "Installed demo.", "You are about to install a third-party skill."} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
	if errb.Len() != 0 {
		t.Fatalf("stderr %q", errb.String())
	}
}

func TestSkillsInstallNoTerminalNeedsYes(t *testing.T) {
	home := skillsHome(t)
	src := t.TempDir()
	writeTestSkill(t, src, "demo")
	withTerminal(t, false, "")
	var out, errb bytes.Buffer
	if code := run([]string{"skills", "install", src}, &out, &errb); code != 1 {
		t.Fatalf("exit %d", code)
	}
	want := "skills install: no terminal for the confirm prompt. Run the command again with --yes to confirm.\n"
	if errb.String() != want {
		t.Fatalf("stderr %q", errb.String())
	}
	if _, err := os.Stat(filepath.Join(home, "skills", "demo")); !os.IsNotExist(err) {
		t.Fatalf("the skill folder must not exist: %v", err)
	}
	out.Reset()
	errb.Reset()
	if code := run([]string{"skills", "install", src, "--yes"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if _, err := os.Stat(filepath.Join(home, "skills", "demo", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
}

func TestSkillsInstallCancelled(t *testing.T) {
	home := skillsHome(t)
	src := t.TempDir()
	writeTestSkill(t, src, "demo")
	withTerminal(t, true, "n\n")
	var out, errb bytes.Buffer
	if code := run([]string{"skills", "install", src}, &out, &errb); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(out.String(), "Cancelled.") || errb.Len() != 0 {
		t.Fatalf("stdout %q, stderr %q", out.String(), errb.String())
	}
	if _, err := os.Stat(filepath.Join(home, "skills", "demo")); !os.IsNotExist(err) {
		t.Fatalf("the skill folder must not exist: %v", err)
	}
}

func TestSkillsInstallManySkills(t *testing.T) {
	skillsHome(t)
	// The space in the folder name needs quotes in the example line.
	src := filepath.Join(t.TempDir(), "my skills")
	writeTestSkill(t, filepath.Join(src, "a"), "a")
	writeTestSkill(t, filepath.Join(src, "b"), "b")
	withTerminal(t, true, "y\n")
	var out, errb bytes.Buffer
	if code := run([]string{"skills", "install", src}, &out, &errb); code != 1 {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{
		"skills install: the repository has 2 skills. Select one with --skill\n",
		"\n  a  a\n",
		"\n  b  b\n",
		"Example: tether skills install '" + src + "' --skill a\n",
	} {
		if !strings.Contains(errb.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, errb.String())
		}
	}
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"openai/skills":          "openai/skills",
		"https://github.com/o/r": "https://github.com/o/r",
		"~/my skills":            "'~/my skills'",
		"it's":                   `'it'\''s'`,
		"a;rm -rf x":             "'a;rm -rf x'",
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSkillsInstallUsageErrors(t *testing.T) {
	skillsHome(t)
	withTerminal(t, true, "y\n")
	for _, c := range []struct {
		args   []string
		reason string
	}{
		{[]string{"skills", "install"}, "install needs a source"},
		{[]string{"skills", "install", "x", "y"}, "unexpected argument: y"},
		{[]string{"skills", "install", "https://github.com/o/r/tree/main/x", "--ref", "dev"}, ""},
		{[]string{"skills", "list", "--yes"}, "flag --yes is not used by skills list"},
		{[]string{"skills", "reset", "--force"}, "flag --force is not used by skills reset"},
		{[]string{"skills", "install", "x", "--available"}, "flag --available is not used by skills install"},
	} {
		var out, errb bytes.Buffer
		if code := run(c.args, &out, &errb); code != 2 {
			t.Fatalf("%v: exit %d: %s", c.args, code, errb.String())
		}
		if !strings.HasPrefix(errb.String(), "skills: "+c.reason) || !strings.Contains(errb.String(), "usage: tether skills") {
			t.Fatalf("%v: stderr %q", c.args, errb.String())
		}
	}
}

func TestSkillsListAvailable(t *testing.T) {
	skillsHome(t)
	var out, errb bytes.Buffer
	if code := run([]string{"skills", "list", "--available"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if f := strings.Fields(lines[0]); len(f) != 4 || f[0] != "NAME" || f[1] != "INSTALLED" || f[2] != "REPO" || f[3] != "DESCRIPTION" {
		t.Fatalf("header %q", lines[0])
	}
	found := false
	for _, l := range lines[1:] {
		if f := strings.Fields(l); len(f) >= 3 && f[0] == "pdf" {
			found = f[1] == "-" && f[2] == "anthropics/skills"
		}
	}
	if !found {
		t.Fatalf("no pdf row in:\n%s", out.String())
	}
	if lines[len(lines)-2] != "" || lines[len(lines)-1] != "Install one with: tether skills install <name>" {
		t.Fatalf("footer in:\n%s", out.String())
	}

	out.Reset()
	if code := run([]string{"skills", "list", "--available", "zzz-none"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if out.String() != `No skill in the index matches "zzz-none".`+"\n" {
		t.Fatalf("stdout %q", out.String())
	}

	out.Reset()
	if code := run([]string{"skills", "list", "--available", "PDF"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "\npdf ") {
		t.Fatalf("the filter must ignore case:\n%s", out.String())
	}

	errb.Reset()
	if code := run([]string{"skills", "list", "--available", "a", "b"}, &out, &errb); code != 2 ||
		!strings.HasPrefix(errb.String(), "skills: unexpected argument: b\n") {
		t.Fatalf("exit %d: %q", code, errb.String())
	}
}

func TestSkillsListShowsInstalled(t *testing.T) {
	skillsHome(t)
	src := t.TempDir()
	writeTestSkill(t, src, "demo")
	withTerminal(t, false, "")
	var out, errb bytes.Buffer
	if code := run([]string{"skills", "install", src, "--yes"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	out.Reset()
	if code := run([]string{"skills", "list"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	found := false
	for _, l := range strings.Split(out.String(), "\n") {
		if f := strings.Fields(l); len(f) >= 2 && f[0] == "demo" {
			found = f[1] == "installed"
		}
	}
	if !found {
		t.Fatalf("no installed demo row in:\n%s", out.String())
	}

	out.Reset()
	if code := run([]string{"skills", "list", "--available"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if strings.Contains(out.String(), " yes ") {
		t.Fatalf("demo is not in the index, so no row is installed:\n%s", out.String())
	}
}

func TestTermPrompter(t *testing.T) {
	for in, want := range map[string]bool{"y\n": true, " YES \n": true, "Yes": true, "n\n": false, "\n": false, "": false, "yep\n": false} {
		var out bytes.Buffer
		p := &termPrompter{r: bufio.NewReader(strings.NewReader(in)), out: &out}
		got, err := p.Confirm("Go?")
		if err != nil || got != want {
			t.Errorf("%q: got %v, %v; want %v", in, got, err, want)
		}
		if out.String() != "Go? [y/N] " {
			t.Errorf("%q: prompt %q", in, out.String())
		}
	}
	var out bytes.Buffer
	p := &termPrompter{r: bufio.NewReader(strings.NewReader("  demo \n")), out: &out}
	if got, err := p.Ask("Name:"); err != nil || got != "demo" || out.String() != "Name: " {
		t.Fatalf("got %q, %v; prompt %q", got, err, out.String())
	}
}

func TestTermPrompterStopsOnCancel(t *testing.T) {
	r, w := io.Pipe()
	defer w.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var out bytes.Buffer
	p := &termPrompter{ctx: ctx, r: bufio.NewReader(r), out: &out}
	cancel()
	if ok, err := p.Confirm("Go?"); ok || !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, %v", ok, err)
	}
	var errb bytes.Buffer
	if code := skillsError(&errb, "install", fmt.Errorf("stage: %w", context.Canceled)); code != 1 || errb.String() != "Cancelled.\n" {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
}

func TestSkillsErrorSanitizes(t *testing.T) {
	var errb bytes.Buffer
	if code := skillsError(&errb, "install", errors.New("bad \x1b[31mred\x1b[0m name")); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if errb.String() != "skills install: bad red name\n" {
		t.Fatalf("stderr %q", errb.String())
	}
	errb.Reset()
	if code := skillsError(&errb, "install", skills.ErrCancelled); code != 1 || errb.Len() != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
}

// installDemo installs the skill "demo" from a new local folder with --yes
// and returns the source folder.
func installDemo(t *testing.T) string {
	t.Helper()
	src := t.TempDir()
	writeTestSkill(t, src, "demo")
	var out, errb bytes.Buffer
	if code := run([]string{"skills", "install", src, "--yes"}, &out, &errb); code != 0 {
		t.Fatalf("install: exit %d: %s", code, errb.String())
	}
	return src
}

// changeDemoSource writes a new body into the SKILL.md of the source folder src.
func changeDemoSource(t *testing.T, src string) {
	t.Helper()
	body := "---\nname: demo\ndescription: A demo skill. Use when testing.\n---\nSay hello again.\n"
	if err := os.WriteFile(filepath.Join(src, "SKILL.md"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSkillsUninstallCLI(t *testing.T) {
	home := skillsHome(t)
	withTerminal(t, false, "")
	installDemo(t)
	var out, errb bytes.Buffer
	if code := run([]string{"skills", "uninstall", "demo", "--yes"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if _, err := os.Stat(filepath.Join(home, "skills", "demo")); !os.IsNotExist(err) {
		t.Fatalf("the skill folder must not exist: %v", err)
	}
	if !strings.Contains(out.String(), "Removed demo.") {
		t.Fatalf("stdout %q", out.String())
	}
	if _, err := os.Stat(filepath.Join(home, "state.db")); !os.IsNotExist(err) {
		t.Fatalf("the uninstall must not create state.db: %v", err)
	}

	errb.Reset()
	if code := run([]string{"skills", "uninstall", "tether-memory", "--yes"}, &out, &errb); code != 1 {
		t.Fatalf("exit %d", code)
	}
	want := "skills uninstall: \"tether-memory\" is not in the lockfile. Only installed skills can be removed this way.\n"
	if errb.String() != want {
		t.Fatalf("stderr %q", errb.String())
	}

	for _, args := range [][]string{
		{"skills", "uninstall"},
		{"skills", "uninstall", "a", "b"},
		{"skills", "uninstall", "demo", "--force"},
	} {
		errb.Reset()
		if code := run(args, &out, &errb); code != 2 {
			t.Fatalf("%v: exit %d: %s", args, code, errb.String())
		}
	}
}

func TestSkillsUninstallCronWarning(t *testing.T) {
	home := skillsHome(t)
	withTerminal(t, false, "")
	installDemo(t)
	d, err := db.Open(filepath.Join(home, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	store := cron.Store{DB: d, IsPrivate: cron.NeverPrivate}
	ctx := context.Background()
	job, err := store.Create(ctx, cron.Job{Name: "brief", Schedule: "every 2h", Prompt: "p", Skills: []string{"demo"}, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(ctx, cron.Job{Name: "other", Schedule: "every 2h", Prompt: "p", Skills: []string{"pdf"}, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	d.Close()

	var out, errb bytes.Buffer
	if code := run([]string{"skills", "uninstall", "demo", "--yes"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	want := `Cron job "brief" (` + job.ID + `) uses this skill. Its runs will skip it.`
	if !strings.Contains(out.String(), want) {
		t.Fatalf("missing %q in:\n%s", want, out.String())
	}
	if strings.Contains(out.String(), `"other"`) {
		t.Fatalf("the job that does not use the skill shows:\n%s", out.String())
	}
}

func TestCronUsersNoStateDB(t *testing.T) {
	dir := t.TempDir()
	got, err := cronUsers(dir)(context.Background())
	if got != nil || err != nil {
		t.Fatalf("got %v, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "state.db")); !os.IsNotExist(err) {
		t.Fatalf("cronUsers must not create state.db: %v", err)
	}
}

func TestSkillsCheckCLI(t *testing.T) {
	skillsHome(t)
	withTerminal(t, false, "")
	var out, errb bytes.Buffer
	if code := run([]string{"skills", "check"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if out.String() != "No installed skills. Install one with: tether skills install <source>\n" {
		t.Fatalf("stdout %q", out.String())
	}

	src := installDemo(t)
	out.Reset()
	if code := run([]string{"skills", "check"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "up to date") {
		t.Fatalf("stdout %q", out.String())
	}

	changeDemoSource(t, src)
	out.Reset()
	if code := run([]string{"skills", "check", "demo"}, &out, &errb); code != 1 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "source changed") {
		t.Fatalf("stdout %q", out.String())
	}

	errb.Reset()
	if code := run([]string{"skills", "check", "nope"}, &out, &errb); code != 2 {
		t.Fatalf("exit %d", code)
	}
	if !strings.HasPrefix(errb.String(), "skills check: ") || !strings.Contains(errb.String(), "is not in the lockfile") {
		t.Fatalf("stderr %q", errb.String())
	}

	for _, args := range [][]string{
		{"skills", "check", "--yes"},
		{"skills", "check", "a", "b"},
	} {
		errb.Reset()
		if code := run(args, &out, &errb); code != 2 {
			t.Fatalf("%v: exit %d: %s", args, code, errb.String())
		}
	}
}

func TestSkillsUpdateCLI(t *testing.T) {
	home := skillsHome(t)
	withTerminal(t, false, "")
	src := installDemo(t)
	changeDemoSource(t, src)
	var out, errb bytes.Buffer
	if code := run([]string{"skills", "update", "demo"}, &out, &errb); code != 1 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	// The error of each skill goes to stderr, before the summary line.
	if strings.Contains(out.String(), "--yes") {
		t.Fatalf("stdout %q", out.String())
	}
	if e := errb.String(); !strings.HasPrefix(e, "demo: ") || !strings.Contains(e, "--yes") ||
		!strings.HasSuffix(e, "\nskills update: 1 skill(s) were not updated\n") {
		t.Fatalf("stderr %q", e)
	}

	out.Reset()
	errb.Reset()
	if code := run([]string{"skills", "update", "demo", "--yes"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	b, err := os.ReadFile(filepath.Join(home, "skills", "demo", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "Say hello again.") {
		t.Fatalf("SKILL.md %q", b)
	}

	errb.Reset()
	if code := run([]string{"skills", "update", "nope", "--yes"}, &out, &errb); code != 1 {
		t.Fatalf("exit %d", code)
	}
	errb.Reset()
	if code := run([]string{"skills", "update", "--skill", "x"}, &out, &errb); code != 2 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
}

func TestStopGatewayStepOrder(t *testing.T) {
	for _, c := range []struct {
		turnsEnd bool
		want     string
	}{
		{false, "begin receive notify drain stopping work"},
		{true, "begin receive notify drain stopping work"},
	} {
		ev := &stopEvents{}
		s := gatewayStop{
			drain:       time.Millisecond,
			grace:       time.Millisecond,
			begin:       func() { ev.add("begin") },
			stopReceive: func() { ev.add("receive") },
			notify:      func() { ev.add("notify") },
			waitTurns:   func(time.Duration) bool { ev.add("drain"); return c.turnsEnd },
			stopping:    func() { ev.add("stopping") },
			stopWork:    func() { ev.add("work") },
			log:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		s.run()
		if got := ev.list(); got != c.want {
			t.Fatalf("turnsEnd %v: got %q, want %q", c.turnsEnd, got, c.want)
		}
	}
}

func TestGatewayReloadSignalStops(t *testing.T) {
	t.Setenv("TETHER_HOME", t.TempDir())
	t.Setenv("TETHER_PPROF", "")
	t.Setenv("INVOCATION_ID", "")
	dir := t.TempDir()
	writeChatConfig(t, dir, "http://127.0.0.1:1")
	// The fake sends SIGUSR1 at once. No real signal goes to the test process.
	notifySignal = func(c chan<- os.Signal, _ ...os.Signal) { c <- syscall.SIGUSR1 }
	t.Cleanup(func() { notifySignal = signal.Notify })
	exit := make(chan int, 1)
	var gout, gerr bytes.Buffer
	go func() { exit <- run([]string{"gateway", "--data-dir", dir}, &gout, &gerr) }()
	select {
	case code := <-exit:
		if code != exitExecRestart {
			t.Fatalf("exit %d: %s", code, gerr.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the gateway did not stop at SIGUSR1")
	}
	b, _ := os.ReadFile(filepath.Join(dir, "logs", "tether.log"))
	got := string(b)
	if !strings.Contains(got, `"msg":"gateway stopping"`) || !strings.Contains(got, `"reason":"reload"`) ||
		!strings.Contains(got, `"busy_keys":0`) {
		t.Fatal(got)
	}
}

func TestGatewaySignalStopReason(t *testing.T) {
	t.Setenv("INVOCATION_ID", "")
	got := runGatewayForLog(t, "")
	if !strings.Contains(got, `"msg":"gateway stopping"`) || !strings.Contains(got, `"reason":"signal"`) {
		t.Fatal(got)
	}
}

func TestRestartExitCode(t *testing.T) {
	sd := func(k string) string {
		if k == "INVOCATION_ID" {
			return "abc"
		}
		return ""
	}
	none := func(string) string { return "" }
	for _, c := range []struct {
		reason string
		env    func(string) string
		want   int
	}{
		{"signal", sd, 0}, {"signal", none, 0},
		{"reload", sd, 75}, {"restart", sd, 75},
		{"reload", none, exitExecRestart}, {"restart", none, exitExecRestart},
	} {
		if got := restartExitCode(c.reason, c.env); got != c.want {
			t.Fatalf("%s: %d, want %d", c.reason, got, c.want)
		}
	}
}

func TestGatewayReloadReturns75UnderSystemd(t *testing.T) {
	t.Setenv("TETHER_HOME", t.TempDir())
	t.Setenv("TETHER_PPROF", "")
	t.Setenv("INVOCATION_ID", "x")
	old := gatewayUnitPaths
	gatewayUnitPaths = []string{filepath.Join(t.TempDir(), "no-unit.service")}
	t.Cleanup(func() { gatewayUnitPaths = old })
	dir := t.TempDir()
	writeChatConfig(t, dir, "http://127.0.0.1:1")
	notifySignal = func(c chan<- os.Signal, _ ...os.Signal) { c <- syscall.SIGUSR1 }
	t.Cleanup(func() { notifySignal = signal.Notify })
	exit := make(chan int, 1)
	var gout, gerr bytes.Buffer
	go func() { exit <- run([]string{"gateway", "--data-dir", dir}, &gout, &gerr) }()
	select {
	case code := <-exit:
		if code != 75 {
			t.Fatalf("exit %d: %s", code, gerr.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the gateway did not stop at SIGUSR1")
	}
	b, _ := os.ReadFile(filepath.Join(dir, "logs", "tether.log"))
	if !strings.Contains(string(b), `"msg":"gateway stopped"`) {
		t.Fatal(string(b))
	}
	// The unit check must read no unit file of the host.
	if strings.Contains(string(b), "the systemd unit is old") {
		t.Fatal("the test read a unit file of the host: ", string(b))
	}
}

// An SSH drop sends SIGHUP to tether chat. The chat must then stop, so that App.Close stops
// the coding agents. Ctrl-C stays with the CLI.
func TestChatStopsOnHangup(t *testing.T) {
	t.Setenv("TETHER_HOME", t.TempDir())
	var got []os.Signal
	notifyContext = func(parent context.Context, sigs ...os.Signal) (context.Context, context.CancelFunc) {
		got = append(got, sigs...)
		return context.WithCancel(parent)
	}
	t.Cleanup(func() { notifyContext = signal.NotifyContext })
	stdin = strings.NewReader("")
	t.Cleanup(func() { stdin = os.Stdin })
	var out, errb bytes.Buffer
	// The data dir has no config, so the chat ends after the signal setup.
	run([]string{"chat", "--data-dir", t.TempDir()}, &out, &errb)
	if !slices.Contains(got, os.Signal(syscall.SIGHUP)) || !slices.Contains(got, os.Signal(syscall.SIGTERM)) {
		t.Fatalf("the chat must stop on SIGHUP and SIGTERM: %v", got)
	}
	if slices.Contains(got, os.Interrupt) {
		t.Fatal("Ctrl-C belongs to the CLI: it stops a turn, and at the prompt it ends the chat")
	}
}

// Under nohup, SIGHUP is ignored. The chat must not install a handler for it, because
// signal.Notify turns off the ignore.
func TestChatSignalsKeepIgnoredSIGHUP(t *testing.T) {
	if !slices.Contains(chatSignals(), os.Signal(syscall.SIGHUP)) {
		t.Fatal("SIGHUP must stop a chat at a terminal")
	}
	signal.Ignore(syscall.SIGHUP)
	// signal.Reset does not clear the ignore, so signal.Ignored stays true and a later test
	// of the same rule fails. signal.Notify clears it, and signal.Stop then removes the handler.
	t.Cleanup(func() {
		c := make(chan os.Signal, 1)
		signal.Notify(c, syscall.SIGHUP)
		signal.Stop(c)
		signal.Reset(syscall.SIGHUP)
	})
	if slices.Contains(chatSignals(), os.Signal(syscall.SIGHUP)) {
		t.Fatal("an ignored SIGHUP must stay ignored")
	}
	if !slices.Contains(chatSignals(), os.Signal(syscall.SIGTERM)) {
		t.Fatal("SIGTERM must always stop the chat")
	}
}

// fakeGitOnPath puts an executable file named git first on PATH and returns its path.
func fakeGitOnPath(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "git")
	if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	return p
}

func TestNewInstallerGitTimeoutFromConfig(t *testing.T) {
	fakeGitOnPath(t)
	home := skillsHome(t)
	path := filepath.Join(home, "config.yaml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, "skills:\n  git_timeout_s: 45\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	in, err := newInstaller(context.Background(), home, io.Discard, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if in.FindGit == nil {
		t.Fatal("the installer must get a FindGit function")
	}
	if g, err := in.FindGit(); err != nil || g.Timeout != 45*time.Second {
		t.Fatalf("%+v %v", g, err)
	}
}

func TestSkillsCheckWarnsOnBadConfig(t *testing.T) {
	home := skillsHome(t)
	withTerminal(t, false, "")
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte("skills: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"skills", "check"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.HasPrefix(errb.String(), "warning: the config did not load, so the check uses the default git time limit: ") {
		t.Fatalf("stderr %q", errb.String())
	}
}

func TestSetupRefusesRootEarly(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the root check runs only on Linux, where step 5 writes a unit")
	}
	refusal := errors.New("setup: the unit would run the gateway as root. Run setup as your user " +
		"(with sudo for --system), or add --allow-root to run the gateway as root.")
	var got [][2]bool
	old := checkRootUnit
	checkRootUnit = func(system, allowRoot bool) error {
		got = append(got, [2]bool{system, allowRoot})
		return refusal
	}
	t.Cleanup(func() { checkRootUnit = old })
	stdin = strings.NewReader("")
	defer func() { stdin = os.Stdin }()
	for _, args := range [][]string{{"--allow-root"}, {"--system"}} {
		var out, errb bytes.Buffer
		code := run(append([]string{"setup", "--data-dir", t.TempDir()}, args...), &out, &errb)
		if code != 1 || strings.TrimSpace(errb.String()) != refusal.Error() || out.Len() != 0 {
			t.Fatalf("%v: exit %d, out %q, err %q", args, code, out.String(), errb.String())
		}
	}
	if want := [][2]bool{{false, true}, {true, false}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("checkRootUnit calls = %v, want %v", got, want)
	}
}

func TestGatewayWarnsAsRoot(t *testing.T) {
	t.Setenv("INVOCATION_ID", "")
	old := geteuid
	t.Cleanup(func() { geteuid = old })
	const warning = "gateway runs as root: each command of the agent runs as root too."
	geteuid = func() int { return 0 }
	if got := runGatewayForLog(t, ""); !strings.Contains(got, warning) || !strings.Contains(got, "Host execution") {
		t.Fatal(got)
	}
	geteuid = func() int { return 1000 }
	if got := runGatewayForLog(t, ""); strings.Contains(got, "gateway runs as root") {
		t.Fatal(got)
	}
}

// cronUsers reads a database from before the draft_only column.
func TestCronUsersOldSchema(t *testing.T) {
	dir := t.TempDir()
	d, err := db.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	store := cron.Store{DB: d, IsPrivate: cron.NeverPrivate}
	job, err := store.Create(context.Background(), cron.Job{Name: "brief", Schedule: "every 2h", Prompt: "p",
		Skills: []string{"demo"}, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(context.Background(), `ALTER TABLE cron_jobs DROP COLUMN draft_only`); err != nil {
		t.Fatal(err)
	}
	d.Close()
	users, err := cronUsers(dir)(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := users["demo"]
	if len(got) != 1 || got[0] != fmt.Sprintf("%q (%s)", "brief", job.ID) {
		t.Fatalf("%v", got)
	}
}
func TestDashboardNotice(t *testing.T) {
	on := func(origin string) string {
		return "⚠ dashboard: on at " + origin + "\n" +
			"  A signed-in device can chat, approve commands, and change settings as the owner.\n" +
			"  Sign in: open the address and tap \"Request access\", or run\n" +
			"  tether dashboard link in a terminal on this host.\n"
	}
	plain := "⚠ dashboard: plain HTTP on 10.8.0.1:8787.\n" +
		"  Limit access with a VPN or a firewall. Voice notes, Copy, and notifications need HTTPS:\n" +
		"  set dashboard.tls_cert and dashboard.tls_key, or put a TLS proxy in front and set\n" +
		"  dashboard.public_url.\n"
	for _, c := range []struct {
		cfg  config.DashboardConfig
		want string
	}{
		{config.DashboardConfig{Enabled: true, Listen: "127.0.0.1:8787"}, on("http://127.0.0.1:8787")},
		{config.DashboardConfig{Enabled: true, Listen: "localhost:8787"}, on("http://localhost:8787")},
		{config.DashboardConfig{Enabled: true, Listen: "10.8.0.1:8787"}, on("http://10.8.0.1:8787") + plain},
		{config.DashboardConfig{Enabled: true, Listen: "10.8.0.1:8787", TLSCert: "/etc/t/cert.pem", TLSKey: "/etc/t/key.pem"},
			on("https://10.8.0.1:8787")},
		{config.DashboardConfig{Enabled: true, Listen: "10.8.0.1:8787", PublicURL: "https://agent.tail1234.ts.net:8787"},
			on("https://agent.tail1234.ts.net:8787")},
	} {
		if got := dashboardNotice(c.cfg); got != c.want {
			t.Errorf("%+v:\ngot  %q\nwant %q", c.cfg, got, c.want)
		}
	}
}

// fakeShutdown is a dashboard server that stops at once, or only when its context ends.
type fakeShutdown struct {
	block, called bool
}

func (f *fakeShutdown) Shutdown(ctx context.Context) error {
	f.called = true
	if f.block {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

func TestDashboardStopWait(t *testing.T) {
	ok := &fakeShutdown{}
	w := dashboardStopWait(context.Background(), ok)
	if w.name != "dashboard" || !w.wait(time.Second) || !ok.called {
		t.Fatalf("%+v %+v", w, ok)
	}
	stuck := &fakeShutdown{block: true}
	start := time.Now()
	if dashboardStopWait(context.Background(), stuck).wait(20*time.Millisecond) || time.Since(start) > 5*time.Second {
		t.Fatal("a stuck shutdown must end at the timeout and report false")
	}
}

func TestDashboardFuncMaps(t *testing.T) {
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	rows := pairingRows([]telegram.PairRow{
		{Platform: "telegram", UserID: "42", UserName: "ann", Status: telegram.PairApproved, CreatedAt: at, ApprovedAt: at.Add(time.Hour)},
		{Platform: "telegram", UserID: "43", UserName: "bob", Status: telegram.PairPending, CreatedAt: at, ExpiresAt: at.Add(time.Hour)},
		{Platform: "telegram", UserID: "44", UserName: "cy", Status: telegram.PairRevoked, CreatedAt: at, ApprovedAt: at.Add(time.Hour)},
	})
	wantRows := []dashboard.PairingRow{
		{Platform: "telegram", UserID: "42", Name: "ann", Status: "approved", Since: at.Add(time.Hour)},
		{Platform: "telegram", UserID: "43", Name: "bob", Status: "pending", Since: at, Expires: at.Add(time.Hour)},
		{Platform: "telegram", UserID: "44", Name: "cy", Status: "revoked", Since: at},
	}
	if !reflect.DeepEqual(rows, wantRows) {
		t.Fatalf("%+v", rows)
	}
	newer := update.Result{Current: "0.23.0", Available: "0.24.0", State: update.StateNewer}
	if got, want := updateInfo(newer, "/usr/local/bin/tether", nil), (dashboard.UpdateInfo{Current: "0.23.0",
		Latest: "0.24.0", Newer: true, NotesURL: "https://github.com/dnwandana/tether-agent/releases/tag/v0.24.0",
		Writable: true, Path: "/usr/local/bin/tether"}); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	same := update.Result{Current: "0.24.0", Available: "0.24.0", State: update.StateSame}
	if got := updateInfo(same, "/usr/local/bin/tether", errors.New("permission denied")); got.Newer || got.Writable {
		t.Fatalf("%+v", got)
	}
	if got := notWritableError("/usr/local/bin/tether").Error(); got !=
		"The binary at /usr/local/bin/tether is not writable by this user. Run `tether update` as a user who can write it." {
		t.Fatal(got)
	}
}

func TestSetupSteps(t *testing.T) {
	cfg := config.Default()
	cfg.Providers = map[string]config.Provider{"primary": {Model: "m"}}
	cfg.Agent.Fallback = nil
	cfg.Telegram.Enabled = false
	cfg.Dashboard = config.DashboardConfig{Enabled: true, Listen: "127.0.0.1:8787"}
	last := []setup.Check{
		{Name: "chrome", Status: setup.StatusOK},
		{Name: "ffmpeg", Status: setup.StatusWarn, Detail: "not found"},
		{Name: "systemd unit", Status: setup.StatusOK, Detail: "/home/u/.config/systemd/user/tether.service is current"},
	}
	https := dashboard.SetupStep{Name: "HTTPS", State: "open",
		Detail:  "Set dashboard.tls_cert and dashboard.tls_key, for example to the files of tailscale cert.",
		Command: "tailscale cert <name>.<tailnet>.ts.net"}
	want := []dashboard.SetupStep{
		{Name: "Primary provider", State: "done"},
		{Name: "Fallback entries", State: "open", Detail: "No fallback entry. A failed primary stops the turns.", Command: "tether setup"},
		{Name: "Telegram", State: "open", Detail: "Telegram is off.", Command: "tether setup"},
		{Name: "Host programs", State: "open", Detail: "ffmpeg: not found", Command: "tether doctor"},
		{Name: "Service unit", State: "done"},
		{Name: "Dashboard", State: "done"},
		https,
	}
	if got := setupSteps(&cfg, last); !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	// With no doctor result, the steps that need the doctor are unknown.
	unknown := dashboard.SetupStep{State: "unknown", Detail: "Run the doctor on the System page.", Command: "tether doctor"}
	got := setupSteps(&cfg, nil)
	for _, i := range []int{3, 4} {
		u := unknown
		u.Name = want[i].Name
		if got[i] != u {
			t.Fatalf("step %d: %+v", i, got[i])
		}
	}
	cfg.Dashboard.TLSCert, cfg.Dashboard.TLSKey = "/etc/t/cert.pem", "/etc/t/key.pem"
	if got := setupSteps(&cfg, last); got[6] != (dashboard.SetupStep{Name: "HTTPS", State: "done"}) {
		t.Fatalf("%+v", got[6])
	}
}

// A legacy providers.fallback entry counts as a fallback entry. An empty agent.fallback list
// turns the fallback off, also when that entry exists.
func TestSetupStepsLegacyFallback(t *testing.T) {
	cfg := config.Default()
	cfg.Providers = map[string]config.Provider{"primary": {Model: "m"}, "fallback": {Model: "m2"}}
	cfg.Agent.Fallback = nil
	if got := setupSteps(&cfg, nil)[1]; got != (dashboard.SetupStep{Name: "Fallback entries", State: "done"}) {
		t.Fatalf("legacy fallback entry: %+v", got)
	}
	cfg.Agent.Fallback = []string{}
	if got := setupSteps(&cfg, nil)[1]; got.State != "open" {
		t.Fatalf("empty agent.fallback: %+v", got)
	}
}

func TestGatewayDashboardStart(t *testing.T) {
	t.Setenv("INVOCATION_ID", "")
	if on := runGatewayForLog(t, "dashboard:\n  enabled: true\n  listen: 127.0.0.1:0\n"); !strings.Contains(on, "dashboard: on at http://127.0.0.1:0") {
		t.Fatal(on)
	}
	if off := runGatewayForLog(t, ""); strings.Contains(off, "dashboard: on at") {
		t.Fatal(off)
	}
	// A wildcard listen with no public_url and no allowed_hosts does not stop the gateway.
	bad := runGatewayForLog(t, "dashboard:\n  enabled: true\n  listen: 0.0.0.0:8787\n")
	if !strings.Contains(bad, "dashboard: cannot start, so the gateway runs without it") || strings.Contains(bad, "dashboard: on at") {
		t.Fatal(bad)
	}
}

// With Telegram off, nobody can send /start, so the Access page gets no pairing funcs.
func TestDashboardFuncsPairingOffWithoutTelegram(t *testing.T) {
	dir := t.TempDir()
	cfg := "providers:\n  primary:\n    format: openai\n    base_url: http://127.0.0.1:1\n    api_key: x\n    model: m\npricing:\n  sources: []\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := app.New(context.Background(), app.Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	f := dashboardFuncs(a, dir, gatewayDoctor(a, dir))
	if f.Pairing.List != nil || f.Pairing.Approve != nil || f.Pairing.Revoke != nil || f.Pairing.TriesLeft != nil || f.Pairing.ListRevoked != nil || f.Pairing.LockedUntil != nil {
		t.Fatal("pairing funcs must be nil when Telegram is off")
	}
}

// The dashboard and /doctor share one doctor, so a run of one is the cached result of the
// other within a minute.
func TestGatewayDoctorIsShared(t *testing.T) {
	t.Setenv("TETHER_HOME", t.TempDir())
	dir := t.TempDir()
	writeChatConfig(t, dir, "http://127.0.0.1:1")
	a, err := app.New(context.Background(), app.Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	doc := gatewayDoctor(a, dir)
	a.Doctor = chatDoctor(doc)
	f := dashboardFuncs(a, dir, doc)
	checks, at, err := f.Doctor(context.Background())
	if err != nil || len(checks) == 0 {
		t.Fatal(checks, err)
	}
	lines, at2, cached := a.Doctor(context.Background())
	if !cached || !at2.Equal(at) || len(lines) != len(checks) {
		t.Fatalf("cached %v at %v/%v lines %d checks %d", cached, at, at2, len(lines), len(checks))
	}
	if lines[0].Name != checks[0].Name || lines[0].Status != checks[0].Status {
		t.Fatalf("%+v %+v", lines[0], checks[0])
	}
}

// During the drain, the stop calls progress at each interval with the elapsed time, and it
// makes no call after the drain ends.
func TestStopGatewayProgressDuringTheDrain(t *testing.T) {
	var mu sync.Mutex
	var got []time.Duration
	s := gatewayStop{drain: time.Second, grace: 10 * time.Millisecond,
		stopReceive: func() {}, stopWork: func() {},
		waitTurns:     func(time.Duration) bool { time.Sleep(55 * time.Millisecond); return true },
		progressEvery: 10 * time.Millisecond,
		progress: func(elapsed time.Duration) {
			mu.Lock()
			got = append(got, elapsed)
			mu.Unlock()
		},
		log: slog.New(slog.DiscardHandler)}
	s.run()
	mu.Lock()
	n := len(got)
	mu.Unlock()
	if n < 3 {
		t.Fatalf("%d progress calls in a drain of 55 ms with a 10 ms interval", n)
	}
	for i := 1; i < n; i++ {
		if got[i] < got[i-1] {
			t.Fatal("the elapsed time must grow:", got)
		}
	}
	time.Sleep(30 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(got) != n {
		t.Fatal("a progress call came after the drain ended")
	}
}

// A nil progress function is skipped.
func TestStopGatewayNoProgress(t *testing.T) {
	s := gatewayStop{drain: time.Second, grace: 10 * time.Millisecond,
		stopReceive: func() {}, stopWork: func() {},
		waitTurns: func(time.Duration) bool { time.Sleep(20 * time.Millisecond); return true },
		log:       slog.New(slog.DiscardHandler)}
	s.run()
}

// writeSkill writes a minimal skill named name into <home>/skills/<name>/.
func writeSkill(t *testing.T, home, name string) string {
	t.Helper()
	dir := filepath.Join(home, "skills", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := "---\nname: " + name + "\ndescription: A test skill. Use when testing.\n---\nbody\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// skillLogDB opens <home>/state.db for writes and returns its skill log.
func skillLogDB(t *testing.T, home string) (*db.DB, *learn.SkillLog) {
	t.Helper()
	d, err := db.Open(filepath.Join(home, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d, learn.NewSkillLog(d)
}

func TestSkillsCuratorCommandsKnown(t *testing.T) {
	for _, name := range []string{"stale", "keep", "unkeep", "restore", "archived", "log", "undo", "curate"} {
		if _, ok := skillsCommandFlags[name]; !ok {
			t.Errorf("skillsCommandFlags has no %q", name)
		}
	}
}

func TestSkillsKeepUnkeep(t *testing.T) {
	home := t.TempDir()
	t.Setenv("TETHER_HOME", home)
	writeSkill(t, home, "notes-x")
	var out, errb bytes.Buffer
	if code := run([]string{"skills", "keep", "notes-x"}, &out, &errb); code != 0 || out.String() != "kept notes-x\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
	_, log := skillLogDB(t, home)
	if flags, _ := log.Flags(context.Background()); !flags["notes-x"].Kept {
		t.Fatal("keep must set the kept flag")
	}
	out.Reset()
	if code := run([]string{"skills", "unkeep", "notes-x"}, &out, &errb); code != 0 || out.String() != "unkept notes-x\n" {
		t.Fatalf("exit %d, stdout %q", code, out.String())
	}
	if flags, _ := log.Flags(context.Background()); flags["notes-x"].Kept {
		t.Fatal("unkeep must clear the kept flag")
	}
}

func TestSkillsCurateArchivedRestore(t *testing.T) {
	home := t.TempDir()
	t.Setenv("TETHER_HOME", home)
	writeSkill(t, home, "old-x")
	now := time.Now()
	d, log := skillLogDB(t, home)
	if _, err := log.SaveFlag(context.Background(), skills.Flag{Name: "old-x", RelDir: "old-x", FirstSeen: now.Add(-40 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	// The curator is not due: curate runs anyway.
	if err := log.SetLastRun(context.Background(), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	d.Close()
	var out, errb bytes.Buffer
	if code := run([]string{"skills", "curate"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	for _, want := range []string{"🗂 Skill curator", "• old-x", "Restore: tether skills restore old-x"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("curate output %q lacks %q", out.String(), want)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "skills", "old-x")); !os.IsNotExist(err) {
		t.Fatal("curate must archive old-x:", err)
	}
	out.Reset()
	if code := run([]string{"skills", "archived"}, &out, &errb); code != 0 || !strings.HasPrefix(out.String(), "old-x ") {
		t.Fatalf("exit %d, stdout %q", code, out.String())
	}
	out.Reset()
	if code := run([]string{"skills", "restore", "old-x"}, &out, &errb); code != 0 || out.String() != "restored old-x\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
	if _, err := os.Stat(filepath.Join(home, "skills", "old-x", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	errb.Reset()
	if code := run([]string{"skills", "restore", "old-x"}, &out, &errb); code != 1 || errb.Len() == 0 {
		t.Fatalf("a second restore: exit %d, stderr %q", code, errb.String())
	}
	out.Reset()
	if code := run([]string{"skills", "archived"}, &out, &errb); code != 0 || out.String() != "No archived skills.\n" {
		t.Fatalf("exit %d, stdout %q", code, out.String())
	}
}

func TestSkillsStaleLists(t *testing.T) {
	home := t.TempDir()
	t.Setenv("TETHER_HOME", home)
	writeSkill(t, home, "stale-x")
	_, log := skillLogDB(t, home)
	if _, err := log.SaveFlag(context.Background(), skills.Flag{Name: "stale-x", RelDir: "stale-x",
		FirstSeen: time.Now().Add(-20 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"skills", "stale"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	found := false
	for l := range strings.SplitSeq(out.String(), "\n") {
		if f := strings.Fields(l); len(f) >= 2 && f[0] == "stale-x" && f[1] == "stale" {
			found = true
		}
	}
	if !found {
		t.Fatalf("stdout %q", out.String())
	}
}

func TestSkillsLogAndUndo(t *testing.T) {
	home := t.TempDir()
	t.Setenv("TETHER_HOME", home)
	_, log := skillLogDB(t, home)
	m := &skills.Manager{Dir: filepath.Join(home, "skills"), Guard: true, Copies: log, HistoryKeep: 5}
	res, err := m.Create(skills.Origin{Source: "chat", SessionID: "s1"}, "made-x",
		"---\nname: made-x\ndescription: Made by the test. Use when testing.\n---\nbody\n")
	if err != nil || res.CopyID == 0 {
		t.Fatal(res, err)
	}
	c, _ := log.GetCopy(res.CopyID)
	var out, errb bytes.Buffer
	if code := run([]string{"skills", "log"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	line := fmt.Sprintf("%d.%s", c.ID, c.Stamp)
	if s := out.String(); !strings.Contains(s, line) || !strings.Contains(s, "create") || !strings.Contains(s, "made-x") {
		t.Fatalf("log %q lacks %q, create, made-x", s, line)
	}
	out.Reset()
	if code := run([]string{"skills", "undo", strconv.FormatInt(c.ID, 10)}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if _, err := os.Stat(filepath.Join(home, "skills", "made-x")); !os.IsNotExist(err) {
		t.Fatal("undo of a create must remove the skill:", err)
	}
	if code := run([]string{"skills", "undo", "999"}, &out, &errb); code != 1 {
		t.Fatalf("unknown copy: exit %d", code)
	}
}

func TestSkillsCuratorUsageErrors(t *testing.T) {
	t.Setenv("TETHER_HOME", t.TempDir())
	var out, errb bytes.Buffer
	for _, args := range [][]string{
		{"skills", "keep"}, {"skills", "unkeep"}, {"skills", "restore"}, {"skills", "undo"},
		{"skills", "undo", "abc"}, {"skills", "stale", "x"}, {"skills", "archived", "x"},
		{"skills", "curate", "x"}, {"skills", "log", "a", "b"}, {"skills", "keep", "--yes", "a"},
	} {
		if code := run(args, &out, &errb); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
}

// With no state.db, the read forms say that no skill history exists yet.
func TestSkillsReadFormsNoStateDB(t *testing.T) {
	t.Setenv("TETHER_HOME", t.TempDir())
	for _, cmd := range []string{"stale", "archived", "log"} {
		var out, errb bytes.Buffer
		code := run([]string{"skills", cmd}, &out, &errb)
		if code != 0 || out.String() != "No skill history yet. Start tether gateway or tether chat one time, then try again.\n" {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", cmd, code, out.String(), errb.String())
		}
	}
}

// A state.db from before the skill history has no skill tables. A read-only open does not
// migrate, so the read forms ask for one start of this version.
func TestSkillsReadFormsOldStateDB(t *testing.T) {
	home := t.TempDir()
	t.Setenv("TETHER_HOME", home)
	d, _ := skillLogDB(t, home)
	for _, table := range []string{"skill_reads", "skill_flags", "skill_copies"} {
		if _, err := d.Exec("DROP TABLE " + table); err != nil {
			t.Fatal(err)
		}
	}
	d.Close()
	for _, cmd := range []string{"stale", "archived", "log"} {
		var out, errb bytes.Buffer
		code := run([]string{"skills", cmd}, &out, &errb)
		want := "skills " + cmd + ": state.db is older than this version. Start tether gateway or tether chat one time to update it, then try again.\n"
		if code != 1 || !strings.HasSuffix(errb.String(), want) {
			t.Errorf("%s: exit %d, stderr %q", cmd, code, errb.String())
		}
	}
}

func TestSkillsUndoUnknownCopy(t *testing.T) {
	home := t.TempDir()
	t.Setenv("TETHER_HOME", home)
	skillLogDB(t, home)
	var out, errb bytes.Buffer
	if code := run([]string{"skills", "undo", "999"}, &out, &errb); code != 1 ||
		!strings.HasSuffix(errb.String(), "skills undo: no skill copy has the id 999. Run tether skills log.\n") {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
}

func TestDoctorIssues(t *testing.T) {
	t.Setenv("TETHER_HOME", t.TempDir())
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")
	var out, errb bytes.Buffer

	// No state.db: the report names the file, exits 0, and creates no file.
	if code := run([]string{"doctor", "--issues", "--data-dir", dir}, &out, &errb); code != 0 || !strings.Contains(errb.String(), "state.db") {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if _, err := os.Stat(dbPath); err == nil {
		t.Fatal("--issues must not create state.db")
	}

	// One turn with the same read_file error 3 times.
	ctx := context.Background()
	d, err := db.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	ms := time.Now().Add(-time.Hour).UnixMilli()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO sessions (id, kind, started_at) VALUES ('s1', 'chat', ?)`, []any{ms}},
		{`INSERT INTO messages (session_id, role, content, timestamp) VALUES ('s1', 'user', 'go', ?)`, []any{ms}},
		{`INSERT INTO messages (session_id, role, content, tool_name, is_error, duration_ms, timestamp)
			VALUES ('s1', 'tool', 'open /home/u/x.go: no such file', 'read_file', 1, 5, ?)`, []any{ms + 1}},
		{`INSERT INTO messages (session_id, role, content, tool_name, is_error, duration_ms, timestamp)
			VALUES ('s1', 'tool', 'open /home/u/y.go: no such file', 'read_file', 1, 5, ?)`, []any{ms + 2}},
		{`INSERT INTO messages (session_id, role, content, tool_name, is_error, duration_ms, timestamp)
			VALUES ('s1', 'tool', 'open /srv/z.go: no such file', 'read_file', 1, 5, ?)`, []any{ms + 3}},
	} {
		if _, err := d.ExecContext(ctx, q.sql, q.args...); err != nil {
			t.Fatal(q.sql, err)
		}
	}
	d.Close()

	out.Reset()
	errb.Reset()
	if code := run([]string{"doctor", "--issues", "--days", "30", "--data-dir", dir}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	for _, want := range []string{
		"Failures since ",
		"(the first row with an error flag), last 30 days:\n\n",
		"   3×  read_file      open <path>: no such file",
		"   1×  repeat loop    read_file failed 3 or more times in one turn",
		// Each line ends with the session of the newest case.
		"  new  s1\n",
		" one turn       s1\n",
		"\nThe last column is the session of the newest case.\nRun tether sessions trace <id> for one turn.\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "config") {
		t.Fatalf("--issues runs no check:\n%s", out.String())
	}

	// A schema under 16 gives the no-data text, and the read-only open does not migrate.
	d, err = db.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `DELETE FROM schema_version WHERE version >= 16`); err != nil {
		t.Fatal(err)
	}
	d.Close()
	out.Reset()
	if code := run([]string{"doctor", "--issues", "--data-dir", dir}, &out, &errb); code != 0 ||
		out.String() != "No data yet. The error flag of tool calls starts with schema 16. Start the gateway of this release once.\n" {
		t.Fatalf("exit %d: %q", code, out.String())
	}
	r, err := db.OpenReadOnly(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := r.SchemaVersion(ctx); err != nil || v != 15 {
		t.Fatal("--issues must not migrate:", v, err)
	}
	r.Close()

	// Bad flags are usage errors.
	for _, args := range [][]string{
		{"doctor", "--days", "7", "--data-dir", dir},
		{"doctor", "--issues", "--days", "0", "--data-dir", dir},
		{"doctor", "--issues", "--days", "91", "--data-dir", dir},
	} {
		errb.Reset()
		if code := run(args, &out, &errb); code != 2 || !strings.Contains(errb.String(), "--days") {
			t.Fatalf("%v: exit %d: %s", args, code, errb.String())
		}
	}
}

// hiddenRunes returns the control runes and the format runes of s, except "\n" and "\t".
func hiddenRunes(s string) []rune {
	var out []rune
	for _, r := range s {
		if r != '\n' && r != '\t' && unicode.In(r, unicode.Cc, unicode.Cf) {
			out = append(out, r)
		}
	}
	return out
}

func TestReportsPrintNoControlRune(t *testing.T) {
	t.Setenv("TETHER_HOME", t.TempDir())
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("MY_SECRET=hunter2-super-secret-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	d, err := db.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	const bad = "\x1b]0;own\x07\x1b[2J\r\u202e\u200b\tX"
	st := sessions.New(d)
	sess, err := st.Create(ctx, sessions.Session{Key: "cli:user", Source: "cli", Title: "title" + bad})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Now().Add(-time.Hour)
	at := func(sec int) int64 { return t0.Add(time.Duration(sec) * time.Second).UnixMilli() }
	calls := `[{"ID":"call_0","Name":"execute_code","Args":"{}"}]`
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO messages (session_id, role, content, timestamp) VALUES (?, 'user', ?, ?)`, []any{sess.ID, "message" + bad, at(0)}},
		{`INSERT INTO messages (session_id, role, model, tool_calls, timestamp) VALUES (?, 'assistant', ?, ?, ?)`, []any{sess.ID, "model" + bad, calls, at(1)}},
		{`INSERT INTO messages (session_id, role, content, tool_call_id, tool_name, is_error, duration_ms, timestamp)
			VALUES (?, 'tool', ?, 'call_0', ?, 1, 3000, ?)`, []any{sess.ID, "failure" + bad, "tool" + bad, at(4)}},
		{`INSERT INTO messages (session_id, role, model, timestamp) VALUES (?, 'assistant', 'm1', ?)`, []any{sess.ID, at(5)}},
	} {
		if _, err := d.ExecContext(ctx, q.sql, q.args...); err != nil {
			t.Fatal(q.sql, err)
		}
	}
	if err := st.RecordCodeCall(ctx, sessions.CodeCall{SessionID: sess.ID, ToolCallID: "call_0", Seq: 1, Tool: "inner" + bad,
		ArgsHead: "echo hunter2-super-secret-value" + bad, At: time.UnixMilli(at(2))}); err != nil {
		t.Fatal(err)
	}
	d.Close()
	for _, c := range []struct {
		args []string
		want []string
	}{
		{[]string{"doctor", "--issues"}, []string{"tool X", "failure"}},
		{[]string{"sessions", "list"}, []string{"\ttitle X\t"}},
		{[]string{"sessions", "trace", sess.ID}, []string{"title\ttitle X\n", "message\tmessage X\n", "\nmodel\t2\t",
			"\tmodel\tmodel X\t", "\ttool\ttool X\t", "\ntool X\t1\t1\t", "\t#1 inner X\t", "echo «MY_SECRET» X\n"}},
	} {
		var out, errb bytes.Buffer
		if code := run(append(c.args, "--data-dir", dir), &out, &errb); code != 0 {
			t.Fatalf("%v: exit %d: %s", c.args, code, errb.String())
		}
		if bad := hiddenRunes(out.String()); len(bad) != 0 {
			t.Errorf("%v: control runes %q in\n%q", c.args, bad, out.String())
		}
		for _, w := range c.want {
			if !strings.Contains(out.String(), w) {
				t.Errorf("%v: missing %q in\n%s", c.args, w, out.String())
			}
		}
	}
}
