package agent

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"testing"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/dbtest"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

func TestTurnBenchFixture(t *testing.T) {
	f := newTurnBench(t)
	if f.sess.Key != dbtest.SeedBigSessionKey {
		t.Fatalf("the session key is %q, want %q", f.sess.Key, dbtest.SeedBigSessionKey)
	}
	res := f.run(t)
	if res.Final != "done" || res.ToolRounds != 19 {
		t.Fatalf("got final %q after %d tool rounds, want \"done\" after 19", res.Final, res.ToolRounds)
	}
	var added int
	if err := f.d.QueryRow(`SELECT count(*) FROM messages WHERE id > ?`, f.seedMax).Scan(&added); err != nil || added == 0 {
		t.Fatalf("the turn saved no row: %d, %v", added, err)
	}
	f.reset(t)
	if err := f.d.QueryRow(`SELECT count(*) FROM messages WHERE id > ?`, f.seedMax).Scan(&added); err != nil || added != 0 {
		t.Fatalf("reset left %d rows: %v", added, err)
	}
}

// BenchmarkTurn20Rounds runs one turn of 20 rounds on the 1,000-row seeded session. It
// reports the rows and the queries of one turn.
func BenchmarkTurn20Rounds(b *testing.B) {
	f := newTurnBench(b)
	dbtest.ResetCounts(f.d)
	var total dbtest.QueryCounts
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		f.run(b)
		b.StopTimer()
		c := dbtest.Counts(f.d)
		total.Queries += c.Queries
		total.Rows += c.Rows
		f.reset(b)
		dbtest.ResetCounts(f.d)
		b.StartTimer()
	}
	b.StopTimer()
	b.ReportMetric(float64(total.Rows)/float64(b.N), "rows/turn")
	b.ReportMetric(float64(total.Queries)/float64(b.N), "queries/turn")
}

// turnBenchRounds is the number of model calls in one turn of the benchmark.
const turnBenchRounds = 20

// turnBenchProv asks for one tool call in rounds 1 to 19 and answers in round 20. It keeps
// no request.
type turnBenchProv struct {
	mu    sync.Mutex
	round int
}

func (p *turnBenchProv) Name() string  { return "primary" }
func (p *turnBenchProv) Model() string { return "test-model" }

func (p *turnBenchProv) Stream(ctx context.Context, req provider.Request) (<-chan provider.Event, error) {
	p.mu.Lock()
	p.round++
	round := p.round
	p.mu.Unlock()
	out := make(chan provider.Event, 4)
	go func() {
		defer close(out)
		if round < turnBenchRounds {
			out <- provider.Event{Type: provider.EventToolCall, ToolCall: &provider.ToolCall{
				ID: "b" + itoa(round), Name: "bench_echo", Args: `{"s":"x"}`,
			}}
			out <- provider.Event{Type: provider.EventDone, FinishReason: "tool_calls", Usage: &provider.Usage{}}
			return
		}
		out <- provider.Event{Type: provider.EventText, Delta: "done"}
		out <- provider.Event{Type: provider.EventDone, FinishReason: "stop", Usage: &provider.Usage{}}
	}()
	return out, nil
}

// itoa writes a small positive number in decimal.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

// turnBenchTool is a cheap tool that returns one character.
type turnBenchTool struct{}

func (turnBenchTool) Name() string    { return "bench_echo" }
func (turnBenchTool) Toolset() string { return tools.SetTerminal }
func (turnBenchTool) Schema() provider.ToolSchema {
	return provider.ToolSchema{
		Name:        "bench_echo",
		Description: "Returns one character.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"s":{"type":"string"}}}`),
	}
}
func (turnBenchTool) ParallelSafe() bool { return false }
func (turnBenchTool) Run(ctx context.Context, args json.RawMessage, env *tools.Env) (string, error) {
	return "x", nil
}

// turnBenchSink is a Sink that does nothing.
type turnBenchSink struct{}

func (turnBenchSink) Delta(string)             {}
func (turnBenchSink) ToolStart(string, string) {}
func (turnBenchSink) ToolEnd(string, bool)     {}
func (turnBenchSink) Boundary()                {}
func (turnBenchSink) Notice(string)            {}

// turnBench holds the fixture of the turn benchmark.
type turnBench struct {
	d       *db.DB
	a       *Agent
	sess    *sessions.Session
	seedMax int64
}

func newTurnBench(tb testing.TB) *turnBench {
	tb.Helper()
	d := dbtest.Open(tb, dbtest.Seeded(), dbtest.Counted())
	reg := tools.NewRegistry()
	reg.Register(turnBenchTool{})
	cfg := config.Default()
	cfg.Providers = map[string]config.Provider{"primary": {Format: "openai", Model: "test-model"}}
	a := &Agent{
		Tools:     reg,
		Store:     sessions.New(d),
		DB:        d,
		Cfg:       &cfg,
		SpillDir:  tb.TempDir(),
		Log:       slog.New(slog.DiscardHandler),
		Providers: map[string]provider.Provider{},
	}
	sess, err := a.Store.Get(context.Background(), dbtest.SeedBigSessionID)
	if err != nil {
		tb.Fatal(err)
	}
	var seedMax int64
	if err := d.QueryRow(`SELECT max(id) FROM messages`).Scan(&seedMax); err != nil {
		tb.Fatal(err)
	}
	return &turnBench{d: d, a: a, sess: sess, seedMax: seedMax}
}

// run runs one turn with a new provider.
func (f *turnBench) run(tb testing.TB) TurnResult {
	tb.Helper()
	p := &turnBenchProv{}
	f.a.Prov = p
	f.a.Providers["primary"] = p
	res, err := f.a.RunTurn(context.Background(), Turn{
		Session:  f.sess,
		UserText: "go",
		Toolsets: tools.Resolve([]string{tools.SetAll}, nil, nil),
		Sink:     turnBenchSink{},
		System:   "SYS",
	})
	if err != nil {
		tb.Fatal(err)
	}
	return res
}

// reset deletes the messages that the turns added after the seed.
func (f *turnBench) reset(tb testing.TB) {
	tb.Helper()
	if _, err := f.d.Exec(`DELETE FROM messages WHERE id > ?`, f.seedMax); err != nil {
		tb.Fatal(err)
	}
}
