package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

func TestCLIPromptScopes(t *testing.T) {
	for in, want := range map[string]security.Scope{
		"o\n": security.ScopeOnce, "s\n": security.ScopeSession, "a\n": security.ScopeAlways, "d\n": security.ScopeDeny,
		"x\nd\n": security.ScopeDeny, "once\n": security.ScopeOnce, " S \n": security.ScopeSession, "": security.ScopeDeny,
	} {
		var out bytes.Buffer
		c := &CLIAsk{In: bufio.NewReader(strings.NewReader(in)), Out: &out}
		got, _ := c.PromptApproval(context.Background(), security.ApprovalRequest{Command: "rm -rf /tmp/x", Description: "recursive delete"})
		if got != want || !strings.Contains(out.String(), "[o]nce / [s]ession / [a]lways / [d]eny") {
			t.Fatal(in, got, out.String())
		}
	}
}

func TestCLIPromptText(t *testing.T) {
	for _, c := range []struct {
		req  security.ApprovalRequest
		want string
	}{
		{security.ApprovalRequest{Command: "rm -rf /tmp/x", Description: "recursive delete", Summary: "Delete the temp folder."},
			"⚠ Approval needed\n  Delete the temp folder.\n  Flagged: recursive delete\n  rm -rf /tmp/x\n"},
		{security.ApprovalRequest{Command: "cd /x\nrm -rf /\necho done", Description: "recursive delete of root filesystem"},
			"⚠ Approval needed\n  recursive delete of root filesystem: rm -rf / (+2 lines)\n  Flagged: recursive delete of root filesystem\n  cd /x\n  rm -rf /\n  echo done\n"},
		{security.ApprovalRequest{Command: "rm -rf /tmp/x"},
			"⚠ Approval needed\n  dangerous command: rm -rf /tmp/x\n  Flagged: dangerous command\n  rm -rf /tmp/x\n"},
		// The ESC bytes and U+202E do not reach the terminal.
		{security.ApprovalRequest{Command: "rm -rf /tmp/x", Description: "recursive delete", Summary: "\x1b[31mDelete\x1b[0m the \u202etemp folder."},
			"⚠ Approval needed\n  Delete the temp folder.\n  Flagged: recursive delete\n  rm -rf /tmp/x\n"},
	} {
		var out bytes.Buffer
		ask := &CLIAsk{In: bufio.NewReader(strings.NewReader("o\n")), Out: &out}
		if _, err := ask.PromptApproval(context.Background(), c.req); err != nil {
			t.Fatal(err)
		}
		if want := c.want + ApprovalPrompt + "✅ Approval allowed · once\n"; out.String() != want {
			t.Fatalf("got %q, want %q", out.String(), want)
		}
	}
}

func TestCLIPromptResultLines(t *testing.T) {
	for in, want := range map[string]string{
		"o\n": "✅ Approval allowed · once\n",
		"s\n": "✅ Approval allowed · this session\n",
		"a\n": "✅ Approval allowed · always\n",
		"d\n": "❌ Approval denied\n",
		"":    "\n❌ Approval denied\n",
	} {
		var out bytes.Buffer
		c := &CLIAsk{In: bufio.NewReader(strings.NewReader(in)), Out: &out}
		_, _ = c.PromptApproval(context.Background(), security.ApprovalRequest{Command: "rm -rf /tmp/x", Description: "recursive delete"})
		if !strings.HasSuffix(out.String(), ApprovalPrompt+want) {
			t.Errorf("%q: got %q", in, out.String())
		}
	}
}

func TestCLIPromptNamesChild(t *testing.T) {
	var out bytes.Buffer
	c := &CLIAsk{In: bufio.NewReader(strings.NewReader("d\n")), Out: &out}
	_, _ = c.PromptApproval(context.Background(), security.ApprovalRequest{Command: "rm -rf /tmp/x", Description: "recursive delete", ChildName: "2/3"})
	if !strings.Contains(out.String(), "subagent 2/3") {
		t.Fatal(out.String())
	}
}

func TestCLIPromptTimeoutReturnsScopeTimeout(t *testing.T) {
	r, w := io.Pipe()
	defer w.Close()
	var out bytes.Buffer
	c := &CLIAsk{In: bufio.NewReader(r), Out: &out}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	got, err := c.PromptApproval(ctx, security.ApprovalRequest{Command: "rm -rf /tmp/x", Description: "recursive delete"})
	if got != security.ScopeTimeout || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(got, err)
	}
	if !strings.Contains(out.String(), ApprovalPrompt+"\n⌛ Approval denied · no answer\n") {
		t.Fatal(out.String())
	}
	// The line that the user types later goes to the next question, not to a lost read.
	go func() { _, _ = io.WriteString(w, "o\n") }()
	got, err = c.PromptApproval(context.Background(), security.ApprovalRequest{Command: "rm -rf /tmp/x", Description: "recursive delete"})
	if got != security.ScopeOnce || err != nil {
		t.Fatal(got, err)
	}
}

// A stopped turn prints the stopped line, not the deny line.
func TestCLIPromptStoppedLine(t *testing.T) {
	r, w := io.Pipe()
	defer w.Close()
	var out bytes.Buffer
	c := &CLIAsk{In: bufio.NewReader(r), Out: &out}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	got, err := c.PromptApproval(ctx, security.ApprovalRequest{Command: "rm -rf /tmp/x", Description: "recursive delete"})
	if got != security.ScopeTimeout || !errors.Is(err, context.Canceled) {
		t.Fatal(got, err)
	}
	if !strings.Contains(out.String(), ApprovalPrompt+"\n⏹ No answer · the turn stopped\n") {
		t.Fatal(out.String())
	}
}

func TestCLIAskChoices(t *testing.T) {
	var out bytes.Buffer
	c := &CLIAsk{In: bufio.NewReader(strings.NewReader("2\n")), Out: &out}
	ans, err := c.Ask(context.Background(), tools.Question{Text: "Pick", Choices: []string{"a", "b"}})
	if err != nil || !reflect.DeepEqual(ans.Choices, []string{"b"}) || ans.Text != "" {
		t.Fatal(ans, err)
	}
	if !strings.Contains(out.String(), "Pick") || !strings.Contains(out.String(), "1. a") || !strings.Contains(out.String(), "2. b") {
		t.Fatal(out.String())
	}
}

func TestCLIAskMultiAndFreeText(t *testing.T) {
	c := &CLIAsk{In: bufio.NewReader(strings.NewReader("1, 3\n")), Out: io.Discard}
	ans, _ := c.Ask(context.Background(), tools.Question{Text: "Pick", Choices: []string{"a", "b", "c"}, Multi: true})
	if !reflect.DeepEqual(ans.Choices, []string{"a", "c"}) {
		t.Fatal(ans)
	}
	c = &CLIAsk{In: bufio.NewReader(strings.NewReader("\nsomething else\n")), Out: io.Discard}
	ans, _ = c.Ask(context.Background(), tools.Question{Text: "Pick", Choices: []string{"a", "b"}})
	if ans.Text != "something else" || len(ans.Choices) != 0 {
		t.Fatal(ans)
	}
	c = &CLIAsk{In: bufio.NewReader(strings.NewReader("blue\n")), Out: io.Discard}
	ans, _ = c.Ask(context.Background(), tools.Question{Text: "Color?"})
	if ans.Text != "blue" {
		t.Fatal(ans)
	}
	// A number out of range is a free text answer.
	c = &CLIAsk{In: bufio.NewReader(strings.NewReader("7\n")), Out: io.Discard}
	ans, _ = c.Ask(context.Background(), tools.Question{Text: "Pick", Choices: []string{"a", "b"}})
	if ans.Text != "7" || len(ans.Choices) != 0 {
		t.Fatal(ans)
	}
}

func TestCLIAskTimeoutAndEOF(t *testing.T) {
	r, w := io.Pipe()
	defer w.Close()
	c := &CLIAsk{In: bufio.NewReader(r), Out: io.Discard}
	if _, err := c.Ask(context.Background(), tools.Question{Text: "x", Timeout: 30 * time.Millisecond}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	c = &CLIAsk{In: bufio.NewReader(strings.NewReader("")), Out: io.Discard}
	if _, err := c.Ask(context.Background(), tools.Question{Text: "x"}); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
}

func TestCLIAskOneQuestionAtATime(t *testing.T) {
	r, w := io.Pipe()
	defer w.Close()
	c := &CLIAsk{In: bufio.NewReader(r), Out: io.Discard}
	var wg sync.WaitGroup
	answers := make(chan string, 2)
	for _, q := range []string{"q1", "q2"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a, _ := c.Ask(context.Background(), tools.Question{Text: q})
			answers <- q + "=" + a.Text
		}()
	}
	_, _ = io.WriteString(w, "first\n")
	_, _ = io.WriteString(w, "second\n")
	wg.Wait()
	close(answers)
	var got []string
	for a := range answers {
		got = append(got, a)
	}
	// Each question gets one whole line.
	if len(got) != 2 || strings.Contains(got[0], "=first") == strings.Contains(got[1], "=first") {
		t.Fatal(got)
	}
}

// approvalDeps returns test deps with the terminal tool behind a gate that asks the CLI.
// The env has a base folder, so a command can get an Always answer.
func approvalDeps(t *testing.T, fp *fakeProv) *Deps {
	t.Helper()
	d := testDeps(t, fp)
	workDir := t.TempDir()
	d.Agent.Tools.Register(&tools.TerminalTool{DefaultTimeout: time.Minute})
	ask := &CLIAsk{}
	gate := &security.Gate{Mode: "manual"}
	d.CLIAsk = ask
	d.NewEnv = func(_ *sessions.Session, channel string) *tools.Env {
		return &tools.Env{Channel: channel, WorkDir: workDir, Gate: tools.GateApprover{Gate: gate, Prompter: ask}, Ask: ask}
	}
	return d
}

func TestCLIApprovalPromptSharesInputWithREPL(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "gone")
	if err := os.WriteFile(marker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]string{"command": "rm -rf " + marker})
	fp := &fakeProv{script: []step{
		{calls: []provider.ToolCall{{ID: "c1", Name: "terminal", Args: string(args)}}},
		{text: "removed"},
		{text: "second turn"},
	}}
	d := approvalDeps(t, fp)
	out := runCLI(t, d, "clean up\no\nnext question\n/exit\n")
	if !strings.Contains(out, "⚠ Approval needed\n  ") || !strings.Contains(out, "\n  Flagged: ") ||
		!strings.Contains(out, "[o]nce / [s]ession / [a]lways / [d]eny: ") || !strings.Contains(out, "✅ Approval allowed · once\n") {
		t.Fatal(out)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("the approved command did not run", out)
	}
	// The answer "o" went to the prompt, and the next line went to the REPL.
	if got := fp.lastUserTexts(); len(got) != 3 || got[2] != "next question" {
		t.Fatal(got)
	}
}

func TestCLIApprovalDenyBlocksCommand(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "kept")
	if err := os.WriteFile(marker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]string{"command": "rm -rf " + marker})
	fp := &fakeProv{script: []step{
		{calls: []provider.ToolCall{{ID: "c1", Name: "terminal", Args: string(args)}}},
		{text: "ok, I stop"},
	}}
	d := approvalDeps(t, fp)
	out := runCLI(t, d, "clean up\nd\n/exit\n")
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("the denied command ran", out)
	}
	fp.mu.Lock()
	last := fp.reqs[len(fp.reqs)-1].Messages
	fp.mu.Unlock()
	if tool := last[len(last)-1]; tool.Role != provider.RoleTool || !strings.Contains(tool.Content, "BLOCKED by user") {
		t.Fatalf("%+v", tool)
	}
}

func TestCLICtrlCDuringApprovalStopsTurn(t *testing.T) {
	args, _ := json.Marshal(map[string]string{"command": "rm -rf /tmp/tether-never"})
	fp := &fakeProv{script: []step{{calls: []provider.ToolCall{{ID: "c1", Name: "terminal", Args: string(args)}}}}}
	d := approvalDeps(t, fp)
	r, w := io.Pipe()
	ints := make(chan os.Signal, 1)
	var out syncBuffer
	c := &CLI{In: r, Out: &out, Key: "cli:test", Deps: d, Interrupts: ints}
	done := make(chan error, 1)
	go func() { done <- c.Run(context.Background()) }()
	_, _ = io.WriteString(w, "clean up\n")
	waitFor(t, func() bool { return strings.Contains(out.String(), "[d]eny: ") })
	ints <- os.Interrupt
	waitFor(t, func() bool { return strings.Contains(out.String(), StoppedReply) })
	_, _ = io.WriteString(w, "/exit\n")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	w.Close()
}

// syncBuffer is a bytes.Buffer that is safe for concurrent use.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// A bidi rune or an ESC byte in the command must not reach the terminal.
func TestCLIPromptShowsHiddenRunesInCommand(t *testing.T) {
	var out bytes.Buffer
	ask := &CLIAsk{In: bufio.NewReader(strings.NewReader("d\n")), Out: &out}
	req := security.ApprovalRequest{Command: "rm -rf /tmp/\u202ex\x1b[2K", Description: "recursive delete"}
	if _, err := ask.PromptApproval(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); strings.ContainsAny(s, "\u202e\x1b") || !strings.Contains(s, "  rm -rf /tmp/<U+202E>x<U+001B>[2K\n") {
		t.Fatalf("%q", s)
	}
}

func TestCLIPromptNoAlways(t *testing.T) {
	req := security.ApprovalRequest{Command: "go test ./...", Description: "claude-code wants to run a command",
		Summary: "Run the tests", NoAlways: true}
	const head = "⚠ Approval needed\n  Run the tests\n  Flagged: claude-code wants to run a command\n  go test ./...\n"
	const p = "[o]nce / [s]ession / [d]eny: "
	for _, c := range []struct {
		in   string
		want security.Scope
		out  string
	}{
		{"o\n", security.ScopeOnce, head + p + "✅ Approval allowed · once\n"},
		{"s\n", security.ScopeSession, head + p + "✅ Approval allowed · this session\n"},
		{"d\n", security.ScopeDeny, head + p + "❌ Approval denied\n"},
		{"a\ns\n", security.ScopeSession, head + p + "Type o, s, or d.\n" + p + "✅ Approval allowed · this session\n"},
		{"always\nd\n", security.ScopeDeny, head + p + "Type o, s, or d.\n" + p + "❌ Approval denied\n"},
		{"", security.ScopeDeny, head + p + "\n❌ Approval denied\n"},
	} {
		var out bytes.Buffer
		ask := &CLIAsk{In: bufio.NewReader(strings.NewReader(c.in)), Out: &out}
		got, err := ask.PromptApproval(context.Background(), req)
		if got != c.want || err != nil {
			t.Fatalf("%q: got %v %v, want %v", c.in, got, err, c.want)
		}
		if out.String() != c.out {
			t.Fatalf("%q: got %q, want %q", c.in, out.String(), c.out)
		}
	}
}

func TestCLIPromptNoSession(t *testing.T) {
	req := security.ApprovalRequest{Command: "1. Add the cache.\n2. Run the tests.",
		Description: "claude-code wants to leave plan mode and start to code", Summary: "Ready to code?",
		NoAlways: true, NoSession: true}
	const head = "⚠ Approval needed\n  Ready to code?\n  Flagged: claude-code wants to leave plan mode and start to code\n" +
		"  1. Add the cache.\n  2. Run the tests.\n"
	const p = "[o]nce / [d]eny: "
	for _, c := range []struct {
		in   string
		want security.Scope
		out  string
	}{
		{"o\n", security.ScopeOnce, head + p + "✅ Approval allowed · once\n"},
		{"d\n", security.ScopeDeny, head + p + "❌ Approval denied\n"},
		{"s\na\no\n", security.ScopeOnce, head + p + "Type o or d.\n" + p + "Type o or d.\n" + p + "✅ Approval allowed · once\n"},
	} {
		var out bytes.Buffer
		ask := &CLIAsk{In: bufio.NewReader(strings.NewReader(c.in)), Out: &out}
		got, err := ask.PromptApproval(context.Background(), req)
		if got != c.want || err != nil {
			t.Fatalf("%q: got %v %v, want %v", c.in, got, err, c.want)
		}
		if out.String() != c.out {
			t.Fatalf("%q: got %q, want %q", c.in, out.String(), c.out)
		}
	}
	// NoSession wins also when NoAlways is false.
	req.NoAlways = false
	var out bytes.Buffer
	ask := &CLIAsk{In: bufio.NewReader(strings.NewReader("a\nd\n")), Out: &out}
	if got, _ := ask.PromptApproval(context.Background(), req); got != security.ScopeDeny ||
		!strings.HasSuffix(out.String(), p+"Type o or d.\n"+p+"❌ Approval denied\n") {
		t.Fatalf("got %v, %q", got, out.String())
	}
}

func TestCLIPromptDefaultRetryLine(t *testing.T) {
	var out bytes.Buffer
	ask := &CLIAsk{In: bufio.NewReader(strings.NewReader("x\na\n")), Out: &out}
	got, _ := ask.PromptApproval(context.Background(), security.ApprovalRequest{Command: "rm -rf /tmp/x", Description: "recursive delete"})
	if got != security.ScopeAlways || !strings.Contains(out.String(), ApprovalPrompt+"Type o, s, a, or d.\n"+ApprovalPrompt) {
		t.Fatalf("got %v, %q", got, out.String())
	}
}

func TestCLIPromptHeadersAndFlaggedLines(t *testing.T) {
	for _, c := range []struct {
		name string
		req  security.ApprovalRequest
		want string
	}{
		{"human-only", security.ApprovalRequest{Command: "passwd", Description: "password change",
			HumanOnly: true, NoSession: true, NoAlways: true},
			"🔒 Human-only action\n  password change: passwd\n" +
				"  Flagged: password change. No mode, grant, or judge can approve this. Tap each time.\n  passwd\n" +
				"[o]nce / [d]eny: "},
		{"could not read", security.ApprovalRequest{Command: "$c x",
			Description: "could not read the command: the program name is built at run time",
			Unread:      true, NoSession: true, NoAlways: true},
			"⚠ Approval needed\n  could not read the command: the program name is built at run time: $c x\n" +
				"  Flagged: could not read the command: the program name is built at run time\n  $c x\n" +
				"[o]nce / [d]eny: "},
		{"mcp send", security.ApprovalRequest{Command: "to: bob@example.com", Summary: "Send an email.",
			Server: "gmail", ToolName: "send_email", Class: "send", NoSession: true, NoAlways: true},
			"📤 Send on your behalf?\n  Send an email.\n  Flagged: MCP send (gmail · send_email)\n  to: bob@example.com\n" +
				"[o]nce / [d]eny: "},
		{"mcp write", security.ApprovalRequest{Command: "title: x", Summary: "Update a page.",
			Server: "notion", ToolName: "API-patch-page", Class: "write"},
			"⚠ Approval needed\n  Update a page.\n  Flagged: MCP write (notion · API-patch-page)\n  title: x\n" +
				ApprovalPrompt},
		{"inner match", security.ApprovalRequest{Command: "sudo rm -rf build/", Description: "recursive delete",
			Via: "sudo", Summary: "Delete the build folder."},
			"⚠ Approval needed\n  Delete the build folder.\n  Flagged: recursive delete (inside sudo)\n  sudo rm -rf build/\n" +
				ApprovalPrompt},
		// The ESC bytes and U+202E of a hostile server name and Via host do not reach the terminal.
		{"hostile names", security.ApprovalRequest{Command: "x", Summary: "S.",
			Server: "\x1b[31mevil\u202e", ToolName: "do`*_[x](y)", Class: "write", Via: "ssh \u202eprod\x1b[2J"},
			"⚠ Approval needed\n  S.\n  Flagged: MCP write (evil · do`*_[x](y)) (inside ssh prod)\n  x\n" +
				ApprovalPrompt},
	} {
		var out bytes.Buffer
		ask := &CLIAsk{In: bufio.NewReader(strings.NewReader("o\n")), Out: &out}
		if _, err := ask.PromptApproval(context.Background(), c.req); err != nil {
			t.Fatal(c.name, err)
		}
		if want := c.want + "✅ Approval allowed · once\n"; out.String() != want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, out.String(), want)
		}
	}
}

func cardSend() security.ApprovalRequest {
	return security.ApprovalRequest{Tool: "mcp:gmail.send_email", Class: "send", Server: "gmail", ToolName: "send_email",
		Summary: "Send the invoice.", Command: "to: vendor@acme.io", NoSession: true, NoAlways: true,
		Findings: []security.Finding{{Kind: "card", Label: "[card ••••1111]"}}}
}

func TestCLIPromptRedacted(t *testing.T) {
	var out bytes.Buffer
	c := &CLIAsk{In: bufio.NewReader(strings.NewReader("r\n")), Out: &out}
	got, err := c.PromptApproval(context.Background(), cardSend())
	if got != security.ScopeRedacted || err != nil {
		t.Fatal(got, err)
	}
	want := "📤 Send on your behalf?\n  Send the invoice.\n  Flagged: MCP send (gmail · send_email)\n  to: vendor@acme.io\n" +
		"  ⚠️ Found: card ••••1111\n[r] send redacted / [o]nce / [d]eny: ✅ Sent redacted\n"
	if out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
	for in, want := range map[string]security.Scope{
		"o\n": security.ScopeOnce, "redacted\n": security.ScopeRedacted, "s\nr\n": security.ScopeRedacted, "d\n": security.ScopeDeny,
	} {
		out.Reset()
		c := &CLIAsk{In: bufio.NewReader(strings.NewReader(in)), Out: &out}
		if got, _ := c.PromptApproval(context.Background(), cardSend()); got != want {
			t.Fatalf("%q: %s", in, got)
		}
		if in == "s\nr\n" && !strings.Contains(out.String(), "Type r, o, or d.\n") {
			t.Fatalf("%q", out.String())
		}
	}
}

func TestCLIPromptRedactedNeedsFindings(t *testing.T) {
	var out bytes.Buffer
	req := cardSend()
	req.Findings = nil
	c := &CLIAsk{In: bufio.NewReader(strings.NewReader("r\nd\n")), Out: &out}
	if got, _ := c.PromptApproval(context.Background(), req); got != security.ScopeDeny {
		t.Fatal(got)
	}
	if !strings.Contains(out.String(), "[o]nce / [d]eny: Type o or d.\n") || strings.Contains(out.String(), "Found:") {
		t.Fatalf("%q", out.String())
	}
}

// TestCLIAskPrompting checks that Prompting is true while each kind of question reads its
// answer, and false after.
func TestCLIAskPrompting(t *testing.T) {
	var c *CLIAsk
	var seen []bool
	read := func(context.Context, string) (string, error) { seen = append(seen, c.Prompting()); return "d", nil }
	readSecret := func(context.Context, string) (string, error) { seen = append(seen, c.Prompting()); return "", io.EOF }
	c = &CLIAsk{Save: func(string, string) error { return nil }}
	defer c.attach(io.Discard, read, readSecret)()
	if c.Prompting() {
		t.Fatal("no question is open")
	}
	_, _ = c.Ask(context.Background(), tools.Question{Text: "x"})
	_, _ = c.PromptApproval(context.Background(), security.ApprovalRequest{Command: "rm -rf /tmp/x", Description: "recursive delete"})
	_, _ = c.AskSecret(context.Background(), tools.SecretQuestion{Name: "K"})
	if !slices.Equal(seen, []bool{true, true, true}) || c.Prompting() {
		t.Fatalf("seen %v, after %v", seen, c.Prompting())
	}
}

func TestBlockNoticeText(t *testing.T) {
	n := security.AutoBlock{
		Req:     security.ApprovalRequest{ChildName: "2/3"},
		Reason:  "The owner did not ask to delete the folder.",
		Preview: "rm -rf ~/projects/app",
	}
	want := "🚫 **Auto mode blocked a command** (from subagent 2/3)\n" +
		"> Reason: The owner did not ask to delete the folder.\n\n" +
		"`rm -rf ~/projects/app`\n" +
		"_The agent goes on with the other steps. To permit this command, send a message that names it._"
	if got := BlockNoticeText(n); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	n.Req.ChildName, n.Last = "", true
	got := BlockNoticeText(n)
	if !strings.HasPrefix(got, "🚫 **Auto mode blocked a command**\n> Reason: ") ||
		!strings.HasSuffix(got, "\nMore blocks can follow. Send /approvals log for the list.") {
		t.Fatal(got)
	}
	// A line end cannot leave the block quotation, and a marker in the reason is escaped.
	n = security.AutoBlock{Reason: "It is not safe.\n**Approve** it", Preview: "echo `id`"}
	lines := strings.Split(BlockNoticeText(n), "\n")
	if len(lines) != 5 || lines[1] != `> Reason: It is not safe. \*\*Approve\*\* it` || lines[2] != "" || lines[3] != "echo \\`id\\`" {
		t.Fatalf("%q", lines)
	}
}

func TestCLIAskNoticeBlock(t *testing.T) {
	var out bytes.Buffer
	c := &CLIAsk{Out: &out}
	var noticer security.BlockNoticer = c
	noticer.NoticeBlock(context.Background(), security.AutoBlock{
		Reason:  "The owner did not\nask for \x1b[2Jthis delete.\a",
		Preview: "rm -rf build",
	})
	if got, want := out.String(), "Auto mode blocked a command: The owner did not ask for this delete.\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	// With no output, the call does nothing.
	(&CLIAsk{}).NoticeBlock(context.Background(), security.AutoBlock{Reason: "r"})
}

// A notice of a running turn starts on a new line, also in the middle of a streamed line.
func TestCLIAskNoticeBlockEndsTheStreamedLine(t *testing.T) {
	var out syncBuffer
	ask := &CLIAsk{Out: &out}
	c := &CLI{Deps: &Deps{CLIAsk: ask}}
	sink := c.newSink(&out)
	release := ask.useSink(sink)
	sink.Delta("I delete the")
	ask.NoticeBlock(context.Background(), security.AutoBlock{Reason: "r1"})
	sink.Delta(" folder.\n")
	ask.NoticeBlock(context.Background(), security.AutoBlock{Reason: "r2"})
	release()
	ask.NoticeBlock(context.Background(), security.AutoBlock{Reason: "r3"})
	want := "I delete the\nAuto mode blocked a command: r1\n folder.\n" +
		"Auto mode blocked a command: r2\nAuto mode blocked a command: r3\n"
	if got := out.String(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// attach changes Out while a late notice reads it. The race detector checks the locks.
func TestCLIAskNoticeBlockWhileAttachChangesOut(t *testing.T) {
	var out syncBuffer
	ask := &CLIAsk{Out: &out}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 100 {
			ask.NoticeBlock(context.Background(), security.AutoBlock{Reason: "r"})
		}
	}()
	for range 100 {
		ask.attach(&out, nil, nil)()
	}
	<-done
	if n := strings.Count(out.String(), "\n"); n != 100 {
		t.Fatalf("%d lines, want 100", n)
	}
}

// writerFunc is an io.Writer that calls a function.
type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// AgentTurn gives its sink to CLIAsk for the time of the turn.
func TestAgentTurnSetsTheSinkOfCLIAsk(t *testing.T) {
	d := testDeps(t, &fakeProv{})
	d.CLIAsk = &CLIAsk{}
	current := func() *CLISink {
		d.CLIAsk.pmu.Lock()
		defer d.CLIAsk.pmu.Unlock()
		return d.CLIAsk.sink
	}
	seen := false
	out := writerFunc(func(p []byte) (int, error) {
		seen = seen || current() != nil
		return len(p), nil
	})
	c := &CLI{Out: out, Key: "cli:u", Deps: d}
	sess, err := d.Store.ActiveOrCreate(context.Background(), c.Key, sessions.Session{Source: "cli", Kind: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.AgentTurn(context.Background(), sess, "hi", out); err != nil {
		t.Fatal(err)
	}
	if !seen || current() != nil {
		t.Fatalf("sink set during the turn: %v, sink after the turn: %v", seen, current())
	}
}

// BenchmarkApprovalSubject checks that the subject does not read the lines of a long script.
func BenchmarkApprovalSubject(b *testing.B) {
	req := security.ApprovalRequest{Tool: "execute_code", Command: strings.Repeat("b\n", 1<<15), Description: "d"}
	b.ReportAllocs()
	for b.Loop() {
		ApprovalSubject(req)
	}
}
