package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/dbtest"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

var (
	_ agent.TailSink = (*CLISink)(nil)
	_ agent.TimeSink = (*CLISink)(nil)
)

// fakeAfter returns an After function that the test fires. ticks gets the channel of each
// After call, in call order.
func fakeAfter(t *testing.T) (func(time.Duration) <-chan time.Time, chan chan time.Time) {
	ticks := make(chan chan time.Time, 16)
	return func(d time.Duration) <-chan time.Time {
		if d != time.Minute {
			t.Errorf("wait %v, want 1 min", d)
		}
		c := make(chan time.Time, 1)
		ticks <- c
		return c
	}, ticks
}

const (
	cliMin1 = "\x1b[2m┊ ⏳ execute_code still runs · 1 min\x1b[0m\n"
	cliMin2 = "\x1b[2m┊ ⏳ execute_code still runs · 2 min\x1b[0m\n"
)

func TestCLISinkToolTimeEachMinute(t *testing.T) {
	var out syncBuffer
	after, ticks := fakeAfter(t)
	s := &CLISink{W: &out, After: after}
	stop := s.ToolTime("execute_code")
	(<-ticks) <- time.Time{}
	next := <-ticks // the timer wrote the line of minute 1
	if got := out.String(); got != cliMin1 {
		t.Fatalf("got %q, want %q", got, cliMin1)
	}
	next <- time.Time{}
	<-ticks
	stop()
	s.timers.Wait()
	if got := out.String(); got != cliMin1+cliMin2 {
		t.Fatalf("got %q", got)
	}
}

func TestCLISinkTailUsesTerminal(t *testing.T) {
	var out syncBuffer
	after, ticks := fakeAfter(t)
	s := &CLISink{W: &out, After: after}
	stop := s.Tail(func() ([]byte, bool) { return []byte("output"), false })
	(<-ticks) <- time.Time{}
	<-ticks
	stop()
	s.timers.Wait()
	if got, want := out.String(), "\x1b[2m┊ ⏳ terminal still runs · 1 min\x1b[0m\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// TestCLISinkNoLineWhilePrompting checks that an open prompt skips the minute.
func TestCLISinkNoLineWhilePrompting(t *testing.T) {
	var out syncBuffer
	var prompting atomic.Bool
	prompting.Store(true)
	after, ticks := fakeAfter(t)
	s := &CLISink{W: &out, After: after, Prompting: prompting.Load}
	stop := s.ToolTime("execute_code")
	defer stop()
	(<-ticks) <- time.Time{}
	next := <-ticks
	if got := out.String(); got != "" {
		t.Fatalf("no line while a prompt is open: %q", got)
	}
	prompting.Store(false)
	next <- time.Time{}
	<-ticks
	if got := out.String(); got != cliMin2 {
		t.Fatalf("got %q, want only the line of minute 2", got)
	}
}

// TestCLISinkNoLineAfterPromptOpens checks a minute that fires while a question opens: the
// sink waits for pmu, sees the open question, and writes no line.
func TestCLISinkNoLineAfterPromptOpens(t *testing.T) {
	var out syncBuffer
	ask := &CLIAsk{}
	after, ticks := fakeAfter(t)
	s := &CLISink{W: &out, After: after, Prompting: ask.Prompting, promptMu: &ask.pmu}
	stop := s.ToolTime("execute_code")
	defer stop()
	ask.pmu.Lock() // setPrompting(true) has the lock
	(<-ticks) <- time.Time{}
	ask.prompting.Store(true)
	ask.pmu.Unlock()
	<-ticks // the timer waits for the next minute
	if got := out.String(); got != "" {
		t.Fatalf("no line after a question opens: %q", got)
	}
}

// TestCLISinkNoLineAfterStop checks a call that ends at the moment its minute fires: no
// line prints after stop returns.
func TestCLISinkNoLineAfterStop(t *testing.T) {
	for range 50 {
		var out syncBuffer
		after, ticks := fakeAfter(t)
		s := &CLISink{W: &out, After: after}
		stop := s.ToolTime("execute_code")
		(<-ticks) <- time.Time{} // the minute fires
		stop()                   // and the call ends at the same moment
		before := out.String()
		s.timers.Wait()
		if got := out.String(); got != before {
			t.Fatalf("a line printed after stop: %q", got[len(before):])
		}
	}
}

func TestCLISinkGetsPrompting(t *testing.T) {
	ask := &CLIAsk{}
	c := &CLI{Deps: &Deps{CLIAsk: ask}}
	if s := c.newSink(io.Discard); s.Prompting == nil || s.promptMu != &ask.pmu {
		t.Fatal("a CLI with a CLIAsk must give the sink its Prompting and its pmu")
	}
	if (&CLI{Deps: &Deps{}}).newSink(io.Discard).Prompting != nil {
		t.Fatal("a CLI with no CLIAsk gives no Prompting")
	}
}

// fixtureText is the answer text in openai_text_stream.sse.
const fixtureText = "Hello, world."

// openTestDB opens a new state.db in a temporary folder. The test closes it at the end.
func openTestDB(t *testing.T) *db.DB {
	t.Helper()
	return dbtest.Open(t)
}

// fixtureSSE starts a fake provider that answers each request with the SSE file at path.
func fixtureSSE(t *testing.T, path string) *httptest.Server {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCLIStreamsAndPersists(t *testing.T) {
	srv := fixtureSSE(t, "../provider/testdata/openai_text_stream.sse")
	st := sessions.New(openTestDB(t))
	var out bytes.Buffer
	c := &CLI{In: strings.NewReader("hello\n/exit\nnot sent\n"), Out: &out, Deps: providerDeps(t, st, provider.NewOpenAI("p", srv.URL, "k", "m", srv.Client())),
		Key: "cli:test", Interrupts: make(chan os.Signal)}
	if err := c.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), fixtureText+"\n") {
		t.Fatalf("%q", out.String())
	}
	sess, err := st.Active(context.Background(), "cli:test")
	if err != nil || sess == nil || sess.Source != "cli" {
		t.Fatal(sess, err)
	}
	msgs, _ := st.Messages(context.Background(), sess.ID)
	if len(msgs) != 2 || msgs[0].Msg.Content != "hello" || msgs[1].Msg.Content != fixtureText {
		t.Fatalf("%+v", msgs)
	}
	m := msgs[1].Meta
	if m.Model != "m" || m.Provider != "p" || m.Usage.InputTokens != 120 || m.Usage.OutputTokens != 5 || m.FinishReason != "stop" {
		t.Fatalf("%+v", m)
	}
}

func TestCLISendsHistory(t *testing.T) {
	b, err := os.ReadFile("../provider/testdata/openai_text_stream.sse")
	if err != nil {
		t.Fatal(err)
	}
	var last atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body bytes.Buffer
		_, _ = body.ReadFrom(r.Body)
		last.Store(body.String())
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(b)
	}))
	defer srv.Close()
	st := sessions.New(openTestDB(t))
	var out bytes.Buffer
	c := &CLI{In: strings.NewReader("first\n\n  second  \n"), Out: &out, Deps: providerDeps(t, st, provider.NewOpenAI("p", srv.URL, "k", "m", srv.Client())),
		Key: "cli:test", Interrupts: make(chan os.Signal)}
	if err := c.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	req, _ := last.Load().(string)
	if !strings.Contains(req, `"first"`) || !strings.Contains(req, fixtureText) || !strings.Contains(req, `"second"`) {
		t.Fatal(req)
	}
	sess, _ := st.Active(context.Background(), "cli:test")
	if msgs, _ := st.Messages(context.Background(), sess.ID); len(msgs) != 4 {
		t.Fatal(len(msgs))
	}
}

func TestCLIProviderErrorPrintsAndContinues(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, `{"error":{"message":"bad model"}}`, http.StatusBadRequest)
	}))
	defer srv.Close()
	st := sessions.New(openTestDB(t))
	var out bytes.Buffer
	c := &CLI{In: strings.NewReader("one\ntwo\n"), Out: &out, Deps: providerDeps(t, st, provider.NewOpenAI("p", srv.URL, "k", "m", srv.Client())),
		Key: "cli:test", Interrupts: make(chan os.Signal)}
	if err := c.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "error:") != 2 || calls.Load() != 2 {
		t.Fatalf("%d calls: %q", calls.Load(), out.String())
	}
}

// providerDeps returns the deps of an agent with no tools over the provider p.
func providerDeps(t *testing.T, st *sessions.Store, p provider.Provider) *Deps {
	t.Helper()
	cfg := config.Default()
	raw := map[string]provider.Provider{"primary": p}
	ag := &agent.Agent{Chains: provider.NewSet(&cfg, raw), Tools: tools.NewRegistry(), Store: st,
		Cfg: &cfg, SpillDir: t.TempDir()}
	return &Deps{Cfg: &cfg, Store: st, Agent: ag, Providers: raw, Log: slog.New(slog.DiscardHandler)}
}

func TestCLIWithoutAgentFails(t *testing.T) {
	c := &CLI{In: strings.NewReader("hi\n"), Out: io.Discard, Deps: &Deps{Store: sessions.New(openTestDB(t))}, Key: "cli:test"}
	if err := c.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "no agent") {
		t.Fatal(err)
	}
}

func TestCLITurnSeam(t *testing.T) {
	st := sessions.New(openTestDB(t))
	var out bytes.Buffer
	var got []string
	c := &CLI{In: strings.NewReader("a\nb\n"), Out: &out, Deps: &Deps{Store: st}, Key: "cli:test",
		Turn: func(_ context.Context, sess *sessions.Session, text string, w io.Writer) (agent.TurnResult, error) {
			got = append(got, sess.Key+"|"+text)
			_, err := io.WriteString(w, "ok\n")
			return agent.TurnResult{Final: "ok"}, err
		}}
	if err := c.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "cli:test|a,cli:test|b" || out.String() != "ok\nok\n" {
		t.Fatal(got, out.String())
	}
}

// step is one scripted answer of fakeProv: a text, tool calls, or both. A non-nil err
// ends the stream with an EventError after the text and the calls.
type step struct {
	text  string
	calls []provider.ToolCall
	err   error
}

// fakeProv is a scripted provider. Each call takes the next step; after the script it
// answers "ok". Each answer waits delay first. It counts the streams that run at once.
type fakeProv struct {
	delay time.Duration
	// gate holds each answer until release. Nil answers after delay only.
	gate     chan struct{}
	gateOnce sync.Once

	mu        sync.Mutex
	script    []step
	reqs      []provider.Request
	active    int
	maxActive int
}

func (f *fakeProv) Name() string  { return "primary" }
func (f *fakeProv) Model() string { return "fake-model" }

func (f *fakeProv) Stream(ctx context.Context, req provider.Request) (<-chan provider.Event, error) {
	f.mu.Lock()
	st := step{text: "ok"}
	if len(f.script) > 0 {
		st, f.script = f.script[0], f.script[1:]
	}
	f.reqs = append(f.reqs, req)
	f.active++
	f.maxActive = max(f.maxActive, f.active)
	f.mu.Unlock()
	ch := make(chan provider.Event, 8)
	go func() {
		defer close(ch)
		defer func() { f.mu.Lock(); f.active--; f.mu.Unlock() }()
		if f.delay > 0 {
			select {
			case <-time.After(f.delay):
			case <-ctx.Done():
				ch <- provider.Event{Type: provider.EventError, Err: ctx.Err()}
				return
			}
		}
		if f.gate != nil {
			select {
			case <-f.gate:
			case <-ctx.Done():
				ch <- provider.Event{Type: provider.EventError, Err: ctx.Err()}
				return
			}
		}
		if st.text != "" {
			ch <- provider.Event{Type: provider.EventText, Delta: st.text}
		}
		for i := range st.calls {
			ch <- provider.Event{Type: provider.EventToolCall, ToolCall: &st.calls[i]}
		}
		if st.err != nil {
			ch <- provider.Event{Type: provider.EventError, Err: st.err}
			return
		}
		ch <- provider.Event{Type: provider.EventDone, FinishReason: "stop", Usage: &provider.Usage{}}
	}()
	return ch, nil
}

// lastUserTexts returns the last user message of each request.
func (f *fakeProv) lastUserTexts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.reqs {
		for i := len(r.Messages) - 1; i >= 0; i-- {
			if r.Messages[i].Role == provider.RoleUser {
				out = append(out, r.Messages[i].Content)
				break
			}
		}
	}
	return out
}

func (f *fakeProv) max() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.maxActive
}

// testDeps returns a Deps with a real agent over fp and a registry with read_file.
func testDeps(t *testing.T, fp *fakeProv) *Deps {
	t.Helper()
	st := sessions.New(openTestDB(t))
	reg := tools.NewRegistry()
	reg.Register(tools.ReadFileTool{})
	cfg := config.Default()
	raw := map[string]provider.Provider{"primary": fp, "cheap": fp}
	ag := &agent.Agent{Chains: provider.NewSet(&cfg, raw), Tools: reg, Store: st,
		Cfg: &cfg, SpillDir: t.TempDir()}
	return &Deps{Cfg: &cfg, Store: st, Agent: ag, Providers: raw, Log: slog.New(slog.DiscardHandler)}
}

// runCLI runs the CLI with the input lines over the agent of d and returns the output.
func runCLI(t *testing.T, d *Deps, input string) string {
	t.Helper()
	var out bytes.Buffer
	c := &CLI{In: strings.NewReader(input), Out: &out, Key: "cli:test", Deps: d, Interrupts: make(chan os.Signal)}
	if err := c.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestCLIRunsToolLoopAndShowsProgress(t *testing.T) {
	p := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(p, []byte("secret plan\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]string{"path": p})
	fp := &fakeProv{script: []step{
		{text: "Let me look.", calls: []provider.ToolCall{{ID: "c1", Name: "read_file", Args: string(args)}}},
		{text: "done"},
	}}
	d := testDeps(t, fp)
	out := runCLI(t, d, "read the file\n/exit\n")
	if !strings.Contains(out, `read_file: "`) || !strings.Contains(out, "done") {
		t.Fatal(out)
	}
	if !strings.Contains(out, "Let me look.\n\x1b[2m📖 read_file: \"") || !strings.HasSuffix(out, "done\n") {
		t.Fatalf("%q", out)
	}
	sess, _ := d.Store.Active(context.Background(), "cli:test")
	msgs, _ := d.Store.Messages(context.Background(), sess.ID)
	if len(msgs) != 4 || !strings.Contains(msgs[2].Msg.Content, "secret plan") {
		t.Fatalf("%+v", msgs)
	}
	if sess.Title != "read the file" {
		t.Fatalf("auto title: %q", sess.Title)
	}
}

func TestCLISinkLines(t *testing.T) {
	var out bytes.Buffer
	s := &CLISink{W: &out, Line: func(tool, preview string) string { return "💻 " + tool + ": " + preview }}
	s.ToolStart("terminal", "ls")
	s.Delta("abc")
	s.Notice("compacting")
	s.Delta("def\n")
	s.Finish()
	want := "\x1b[2m💻 terminal: ls\x1b[0m\nabc\n\x1b[2mcompacting\x1b[0m\ndef\n"
	if out.String() != want {
		t.Fatalf("%q", out.String())
	}
}

func TestCLISinkNotices(t *testing.T) {
	var out bytes.Buffer
	s := &CLISink{W: &out}
	s.Delta("abc")
	s.Notices("🧩 Skills updated: a, b\n💾 Memory updated")
	want := "abc\n\x1b[2m🧩 Skills updated: a, b\x1b[0m\n\x1b[2m💾 Memory updated\x1b[0m\n"
	if out.String() != want {
		t.Fatalf("%q", out.String())
	}
}

// countWriter counts the Write and WriteString calls. io.WriteString calls WriteString of
// the embedded bytes.Buffer, so countWriter must count it too.
type countWriter struct {
	bytes.Buffer
	n int
}

func (w *countWriter) Write(p []byte) (int, error) { w.n++; return w.Buffer.Write(p) }

func (w *countWriter) WriteString(p string) (int, error) { w.n++; return w.Buffer.WriteString(p) }

func TestCLISinkNoticesOneWrite(t *testing.T) {
	w := &countWriter{}
	s := &CLISink{W: w}
	s.Notices("line one\nline two\x1b[31m")
	if w.n != 1 {
		t.Fatal("want one write for all lines, got", w.n)
	}
	if want := "\x1b[2mline one\x1b[0m\n\x1b[2mline two\x1b[0m\n"; w.String() != want {
		t.Fatalf("termSafe must remove the escape: %q", w.String())
	}
}

func TestCLISinkPlanRow(t *testing.T) {
	items := []tools.TodoItem{
		{ID: "1", Content: "a", Status: "completed"},
		{ID: "2", Content: "b", Status: "in_progress"},
		{ID: "3", Content: "c", Status: "pending"},
	}
	cases := []struct {
		preview string
		items   []tools.TodoItem
		want    string
	}{
		{"planning 3 task(s)", items, "┊ 📋 plan      1/3 task(s)"},
		{"planning 2 task(s)", items[1:], "┊ 📋 plan      2 task(s)"},
		{"updating 1 task(s)", items, "┊ 📋 plan      update 1/3 ✓"},
		{"updating 1 task(s)", items[1:], "┊ 📋 plan      update 2 task(s)"},
		{"reading task list", items, "┊ 📋 plan      reading tasks"},
	}
	for _, c := range cases {
		var b strings.Builder
		s := &CLISink{W: &b, Line: func(tool, preview string) string { return tool }}
		s.ToolStart("todo_list", c.preview)
		s.Plan(nil, c.items)
		lines := strings.Split(strings.TrimSpace(b.String()), "\n")
		got := strings.TrimSuffix(strings.TrimPrefix(lines[len(lines)-1], ansiDim), ansiReset)
		if got != c.want {
			t.Errorf("%q: got %q, want %q", c.preview, got, c.want)
		}
	}
	var _ agent.PlanSink = (*CLISink)(nil)
}

func TestCLISinkStripsControlCharacters(t *testing.T) {
	// Model text and tool previews must not move the cursor, clear the screen, or set the
	// terminal title.
	var out bytes.Buffer
	s := &CLISink{W: &out}
	s.ToolStart("terminal", "ls\x1b[2J\x1b]0;pwned\x07 -la\r\x00")
	s.Delta("red \x1b[31mtext\x1b[0m\tok\b\x7f\u009b1m")
	s.Delta("\x1b")
	s.Delta("[Kend\n")
	s.Notice("note\x1b[1A")
	s.Finish()
	got := out.String()
	want := "\x1b[2m💻 terminal: \"ls -la \"\x1b[0m\nred text\tok1m[Kend\n\x1b[2mnote\x1b[0m\n"
	if got != want {
		t.Fatalf("%q", got)
	}
}

func TestCLICtrlCDuringTurnStopsTurnOnly(t *testing.T) {
	st := sessions.New(openTestDB(t))
	ints := make(chan os.Signal, 1)
	started := make(chan struct{})
	var got []string
	var out bytes.Buffer
	c := &CLI{In: strings.NewReader("slow\nnext\n"), Out: &out, Deps: &Deps{Store: st}, Key: "cli:test", Interrupts: ints,
		Turn: func(ctx context.Context, _ *sessions.Session, text string, _ io.Writer) (agent.TurnResult, error) {
			got = append(got, text)
			if text == "slow" {
				close(started)
				<-ctx.Done()
				return agent.TurnResult{}, ctx.Err()
			}
			return agent.TurnResult{}, nil
		}}
	go func() { <-started; ints <- os.Interrupt }()
	if err := c.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "slow,next" {
		t.Fatal(got)
	}
	if !strings.Contains(out.String(), StoppedReply) || strings.Contains(out.String(), "error:") {
		t.Fatalf("%q", out.String())
	}
}

func TestCLICtrlCAtPromptExits(t *testing.T) {
	st := sessions.New(openTestDB(t))
	pr, pw := io.Pipe()
	defer pw.Close()
	ints := make(chan os.Signal, 1)
	ints <- os.Interrupt
	c := &CLI{In: pr, Out: io.Discard, Deps: &Deps{Store: st}, Key: "cli:test", Interrupts: ints,
		Turn: func(context.Context, *sessions.Session, string, io.Writer) (agent.TurnResult, error) {
			t.Fatal("no turn")
			return agent.TurnResult{}, nil
		}}
	done := make(chan error, 1)
	go func() { done <- c.Run(context.Background()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Ctrl-C at the prompt must end the chat")
	}
}

// AgentTurn returns the result of the agent turn, so that the goal step can read the answer.
func TestCLIAgentTurnReturnsResult(t *testing.T) {
	d := testDeps(t, &fakeProv{script: []step{{text: "done"}}})
	ctx := context.Background()
	sess, err := d.Store.ActiveOrCreate(ctx, "cli:test", sessions.Session{Source: "cli", Kind: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	c := &CLI{Out: io.Discard, Key: "cli:test", Deps: d}
	var out bytes.Buffer
	res, err := c.AgentTurn(ctx, sess, "hi", &out)
	if err != nil || res.Final != "done" || out.String() != "done\n" {
		t.Fatalf("%+v %v %q", res, err, out.String())
	}
}

func TestCLICommandsSwitchSession(t *testing.T) {
	d := testDeps(t, &fakeProv{})
	out := runCLI(t, d, "hello\n/new\nsecond\n/sessions\n/nope\n")
	if !strings.Contains(out, "✨ Starting new session.\nSend a message to begin.\n") ||
		!strings.Contains(out, "💡 Tip: ") || !strings.Contains(out, "Unknown command /nope") {
		t.Fatal(out)
	}
	list, _, _ := d.Store.ListPage(context.Background(), "cli:test", sessions.ListQuery{Limit: 10})
	if len(list) != 2 || list[0].MessageCount != 2 || list[1].MessageCount != 2 {
		t.Fatalf("%+v", list)
	}
}

func TestCLIDeleteAsksToConfirm(t *testing.T) {
	d := testDeps(t, &fakeProv{})
	ctx := context.Background()
	old, _ := d.Store.Create(ctx, sessions.Session{Key: "cli:test", Source: "cli"})
	out := runCLI(t, d, "/delete "+old.ID+"\nn\n/delete "+old.ID+"\ny\n")
	if !strings.Contains(out, "Not deleted.") || !strings.Contains(out, "🗑 Deleted \"New session\"") {
		t.Fatal(out)
	}
	if _, err := d.Store.Get(ctx, old.ID); err == nil {
		t.Fatal("not deleted")
	}
}

// registerTestCommand adds cmd to the command table and removes it at the end of the test.
func registerTestCommand(t *testing.T, cmd Command) {
	t.Helper()
	old, had := lookupCommand(cmd.Name)
	Register(cmd)
	t.Cleanup(func() {
		if had {
			Register(old)
			return
		}
		commandsMu.Lock()
		delete(commands, cmd.Name)
		commandsMu.Unlock()
	})
}

func TestCLIUnknownCommandPointsToHelp(t *testing.T) {
	out := runCLI(t, testDeps(t, &fakeProv{}), "/nope\n")
	if !strings.Contains(out, "Unknown command /nope. Send /help to see the commands.\n") {
		t.Fatal(out)
	}
}

func TestCLIReplyHasNoMarkdownMarkers(t *testing.T) {
	registerTestCommand(t, Command{Name: "t-md", Run: func(_ context.Context, c *CommandCtx, _ string) error {
		c.Reply("🧠 **Model: default**")
		return nil
	}})
	out := runCLI(t, testDeps(t, &fakeProv{}), "/t-md\n")
	if !strings.Contains(out, "🧠 Model: default\n") || strings.Contains(out, "**") {
		t.Fatal(out)
	}
}

// readFileStep returns an answer that calls read_file on a new file.
func readFileStep(t *testing.T) step {
	t.Helper()
	p := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(p, []byte("plan\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]string{"path": p})
	return step{text: "Let me look.", calls: []provider.ToolCall{{ID: "c1", Name: "read_file", Args: string(args)}}}
}

// A CLI turn that uses all its tool rounds and gets two empty summary answers prints the
// fixed text after the stream, because that text does not stream.
func TestCLIAgentTurnNoSummary(t *testing.T) {
	fp := &fakeProv{script: []step{readFileStep(t), {}, {}}}
	d := testDeps(t, fp)
	d.Cfg.Agent.MaxTurns = 1
	out := runCLI(t, d, "read the file\n/exit\n")
	want := fmt.Sprintf(agent.NoteNoSummary, 1)
	if !strings.HasSuffix(out, want+"\n") || strings.Count(out, want) != 1 || strings.Contains(out, "error:") {
		t.Fatalf("%q", out)
	}
	if i := strings.Index(out, "Let me look."); i < 0 || i > strings.Index(out, want) {
		t.Fatalf("the fixed text comes after the stream: %q", out)
	}
	if n := len(fp.reqs); n != 3 {
		t.Fatal("one round, the summary call, and the retry:", n)
	}
}

// A failed summary call on the CLI shows the partial text one time and the error line,
// as for each other failed call.
func TestCLIAgentTurnSummaryError(t *testing.T) {
	fp := &fakeProv{script: []step{readFileStep(t), {text: "partial", err: errors.New("summary boom")}}}
	d := testDeps(t, fp)
	d.Cfg.Agent.MaxTurns = 1
	out := runCLI(t, d, "read the file\n/exit\n")
	if !strings.Contains(out, "partial\nerror: agent: the model call to primary failed: summary boom\n") || strings.Count(out, "partial") != 1 {
		t.Fatalf("%q", out)
	}
	if strings.Contains(out, fmt.Sprintf(agent.NoteNoSummary, 1)) {
		t.Fatalf("a failed call is not a turn with no summary: %q", out)
	}
}

func TestCLICommandIsOwner(t *testing.T) {
	owner, shared := false, true
	registerTestCommand(t, Command{Name: "t-flags",
		Run: func(_ context.Context, c *CommandCtx, _ string) error { owner, shared = c.Owner, c.Shared; return nil }})
	out := runCLI(t, testDeps(t, &fakeProv{}), "/t-flags\n")
	if !owner || shared || strings.Contains(out, "Only the owner") {
		t.Fatal(owner, shared, out)
	}
}

func TestCLIOwnerHelpAndUsage(t *testing.T) {
	d := testDeps(t, &fakeProv{})
	db := openTestDB(t)
	d.Store = sessions.New(db)
	d.Agent.Store, d.Agent.DB = d.Store, db
	out := runCLI(t, d, "/help\n/usage\n")
	for _, want := range []string{"/model · change the model", "/reload-mcp · reload the MCP servers", "Usage: today · all chats"} {
		if !strings.Contains(out, want) {
			t.Fatal(want, "\n", out)
		}
	}
	if strings.Contains(out, "Only the owner") {
		t.Fatal(out)
	}
}

func TestCLIStartLineShowsMode(t *testing.T) {
	for mode, want := range map[string]string{
		security.ModeAuto:     "Mode: auto. Send /mode guarded to turn the approval prompts on again.\n",
		security.ModeReadOnly: "Mode: read-only. Send /mode guarded to let the agent change files and run commands again.\n",
	} {
		d := testDeps(t, &fakeProv{})
		d.SecurityGate = &security.Gate{ChatMode: security.ModeGuarded}
		var scopes []string
		d.ModeOf = func(_ context.Context, scope string) string { scopes = append(scopes, scope); return mode }
		out := runCLI(t, d, "")
		if !strings.Contains(out, want) || len(scopes) != 1 || scopes[0] != "cli" {
			t.Fatalf("mode %q: %q %v", mode, out, scopes)
		}
	}
	for _, mode := range []string{"", security.ModeGuarded} {
		d := testDeps(t, &fakeProv{})
		d.SecurityGate = &security.Gate{ChatMode: security.ModeGuarded}
		d.ModeOf = func(context.Context, string) string { return mode }
		if out := runCLI(t, d, ""); strings.Contains(out, "Mode:") {
			t.Fatalf("mode %q prints no line: %q", mode, out)
		}
	}
	if out := runCLI(t, testDeps(t, &fakeProv{}), ""); strings.Contains(out, "Mode:") {
		t.Fatalf("a nil ModeOf prints no line: %q", out)
	}
}

func TestCLIStartLineDefault(t *testing.T) {
	const (
		autoLine     = "Mode: auto. Send /mode guarded to turn the approval prompts on again.\n"
		readOnlyLine = "Mode: read-only. Send /mode guarded to let the agent change files and run commands again.\n"
		guardedLine  = "Mode: guarded. Send /mode auto to turn the approval prompts off.\n"
	)
	cases := []struct {
		name     string
		chatMode string
		nilGate  bool
		mode     string
		want     string
	}{
		// With no row, ModeOf gives the default of the scope: auto for the CLI.
		{"auto default, no row", security.ModeAuto, false, security.ModeAuto, ""},
		{"auto default, auto row", security.ModeAuto, false, security.ModeAuto, ""},
		{"auto default, guarded row", security.ModeAuto, false, security.ModeGuarded, guardedLine},
		{"auto default, read-only row", security.ModeAuto, false, security.ModeReadOnly, readOnlyLine},
		{"guarded default, auto row", security.ModeGuarded, false, security.ModeAuto, autoLine},
		{"guarded default, no row", security.ModeGuarded, false, "", ""},
		{"nil gate, no row", "", true, "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := testDeps(t, &fakeProv{})
			if !c.nilGate {
				d.SecurityGate = &security.Gate{ChatMode: c.chatMode}
			}
			d.ModeOf = func(context.Context, string) string { return c.mode }
			out := runCLI(t, d, "")
			if c.want == "" {
				if strings.Contains(out, "Mode:") {
					t.Fatalf("no line expected: %q", out)
				}
				return
			}
			if !strings.Contains(out, c.want) {
				t.Fatalf("want %q in %q", c.want, out)
			}
		})
	}
}

func TestCLIModesLineOnce(t *testing.T) {
	const line = "Mode: auto. A command runs with no question, and a check model blocks a dangerous command that you did not ask for. Send /mode guarded to turn the approval prompts on.\n"
	calls := 0
	once := func(context.Context) bool { calls++; return calls == 1 }
	d := testDeps(t, &fakeProv{})
	d.SecurityGate = &security.Gate{ChatMode: security.ModeAuto}
	d.ModeOf = func(context.Context, string) string { return security.ModeAuto }
	d.ModesNoticeOnce = once
	// The first start prints the line one time.
	if out := runCLI(t, d, ""); strings.Count(out, line) != 1 {
		t.Fatalf("first start: %q", out)
	}
	// The key is set, so the next start prints nothing.
	if out := runCLI(t, d, ""); strings.Contains(out, "Mode:") || calls != 2 {
		t.Fatalf("second start: %q, %d calls", out, calls)
	}
	// A mode that is not the auto default does not read the key.
	d.SecurityGate = &security.Gate{ChatMode: security.ModeGuarded}
	if out := runCLI(t, d, ""); !strings.Contains(out, "Mode: auto. Send /mode guarded to turn the approval prompts on again.\n") || calls != 2 {
		t.Fatalf("stored auto in a guarded default: %q, %d calls", out, calls)
	}
	d.SecurityGate = &security.Gate{ChatMode: security.ModeAuto}
	d.ModeOf = func(context.Context, string) string { return security.ModeGuarded }
	if out := runCLI(t, d, ""); strings.Contains(out, line) || calls != 2 {
		t.Fatalf("guarded row: %q, %d calls", out, calls)
	}
}

func TestCLISinkToolLineUsesToolIcon(t *testing.T) {
	var out bytes.Buffer
	s := &CLISink{W: &out}
	s.ToolStart("terminal", "ls -la")
	if got := out.String(); got != "\x1b[2m💻 terminal: \"ls -la\"\x1b[0m\n" {
		t.Fatalf("%q", got)
	}
}

// TestCLITurnErrorIsClean: the text of a turn error can hold bytes of a remote body. The CLI
// must not print an escape sequence or a control character of it.
func TestCLITurnErrorIsClean(t *testing.T) {
	st := sessions.New(openTestDB(t))
	var out bytes.Buffer
	c := &CLI{In: strings.NewReader("a\n"), Out: &out, Deps: &Deps{Store: st}, Key: "cli:test",
		Turn: func(context.Context, *sessions.Session, string, io.Writer) (agent.TurnResult, error) {
			return agent.TurnResult{}, errors.New("provider p: 400: \x1b]0;title\x07bad \x1b[2Jbody\x07")
		}}
	if err := c.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "error: provider p: 400: bad body\n" {
		t.Fatalf("got %q", got)
	}
}

// TestCLICommandErrorIsClean: the same rule applies to the error of a slash command.
func TestCLICommandErrorIsClean(t *testing.T) {
	registerTestCommand(t, Command{Name: "t-err", Run: func(context.Context, *CommandCtx, string) error {
		return errors.New("bad \x1b[2Jtext\x07")
	}})
	out := runCLI(t, testDeps(t, &fakeProv{}), "/t-err\n")
	if !strings.Contains(out, "error: bad text\n") || strings.ContainsAny(out, "\x1b\x07") {
		t.Fatalf("got %q", out)
	}
}

// With approvals.mode off, no check runs, so the line of the start does not promise one.
func TestCLIModesLineWithApprovalsOff(t *testing.T) {
	d := testDeps(t, &fakeProv{})
	d.Cfg.Approvals.Mode = "off"
	d.SecurityGate = &security.Gate{ChatMode: security.ModeAuto}
	d.ModeOf = func(context.Context, string) string { return security.ModeAuto }
	d.ModesNoticeOnce = func(context.Context) bool { return true }
	want := "Mode: auto. A dangerous command runs with no question and no check, because approvals.mode is off. Hardline and human-only rules still apply.\n"
	if out := runCLI(t, d, ""); !strings.Contains(out, want) || strings.Contains(out, "check model") {
		t.Fatalf("%q", out)
	}
}
