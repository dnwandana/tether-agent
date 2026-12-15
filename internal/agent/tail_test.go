package agent

import (
	"slices"
	"sync"
	"testing"

	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// tailSink is a Sink that also shows a tail. It counts the Tail calls and their stops.
type tailSink struct {
	nopSink
	mu            sync.Mutex
	starts, stops int
}

func (s *tailSink) Tail(func() ([]byte, bool)) func() {
	s.mu.Lock()
	s.starts++
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		s.stops++
		s.mu.Unlock()
	}
}

// staleTail is a TailRegistry that a caller left in an env.
type staleTail struct{}

func (staleTail) Start(func() ([]byte, bool)) func() { return func() {} }

func TestTurnEnvTailOnlyForTailSink(t *testing.T) {
	cases := []struct {
		name string
		sink Sink
		want bool
	}{
		{"tail sink", &tailSink{}, true},
		{"plain sink", &recSink{}, false},
		{"no sink", nil, false},
	}
	for _, c := range cases {
		probe := newNamed("probe", tools.SetTerminal)
		a, sess := newAgent(t, scripted(toolCalls(tc("c1", "probe", `{}`)), text("done")), probe)
		// An env from the caller with an old tail must not keep it for a sink with no tail.
		env := &tools.Env{SessionID: sess.ID, SessionKey: sess.Key, Tail: staleTail{}}
		if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go", Toolsets: all(), Sink: c.sink, Env: env, System: "SYS"}); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		probe.mu.Lock()
		seen := *probe.seen
		probe.mu.Unlock()
		if (seen.Tail != nil) != c.want {
			t.Fatalf("%s: Tail set is %v, want %v", c.name, seen.Tail != nil, c.want)
		}
		if !c.want {
			continue
		}
		seen.Tail.Start(func() ([]byte, bool) { return nil, false })()
		ts := c.sink.(*tailSink)
		if ts.starts != 1 || ts.stops != 1 {
			t.Fatalf("%s: starts %d, stops %d, want 1 and 1", c.name, ts.starts, ts.stops)
		}
	}
}

func TestChildEnvCopiesChildTimeNotTail(t *testing.T) {
	ct := tools.ChildTimeFunc(func(uint64, string, string) func() { return func() {} })
	parent := &tools.Env{SessionID: "p", Tail: staleTail{}, ChildTime: ct}
	child := childEnv(parent, &sessions.Session{ID: "c1", Kind: KindSubagent}, tools.TodoLimits{})
	if child.Tail != nil {
		t.Fatal("a child run shows no output tail")
	}
	if child.ChildTime == nil {
		t.Fatal("a child run keeps the child time of its parent")
	}
}

// timeSink is a Sink that shows the time of each tool call. It records the tool names and
// counts the stops.
type timeSink struct {
	nopSink
	mu    sync.Mutex
	tools []string
	stops int
}

func (s *timeSink) ToolTime(tool string) func() {
	s.mu.Lock()
	s.tools = append(s.tools, tool)
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		s.stops++
		s.mu.Unlock()
	}
}

func TestTurnEnvToolTimeOnlyForTimeSink(t *testing.T) {
	cases := []struct {
		name string
		sink Sink
		want bool
	}{
		{"time sink", &timeSink{}, true},
		{"tail sink", &tailSink{}, false},
		{"plain sink", &recSink{}, false},
		{"no sink", nil, false},
	}
	for _, c := range cases {
		probe := newNamed("probe", tools.SetTerminal)
		a, sess := newAgent(t, scripted(toolCalls(tc("c1", "probe", `{}`)), text("done")), probe)
		// An env from the caller with an old ToolTime must not keep it for a sink with no time.
		stale := tools.ToolTimeFunc(func(string) func() {
			t.Errorf("%s: the old ToolTime of the env ran", c.name)
			return func() {}
		})
		env := &tools.Env{SessionID: sess.ID, SessionKey: sess.Key, ToolTime: stale}
		if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go", Toolsets: all(), Sink: c.sink, Env: env, System: "SYS"}); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		probe.mu.Lock()
		seen := *probe.seen
		probe.mu.Unlock()
		if (seen.ToolTime != nil) != c.want {
			t.Fatalf("%s: ToolTime set is %v, want %v", c.name, seen.ToolTime != nil, c.want)
		}
		if !c.want {
			continue
		}
		// Dispatch started one entry for the probe call and stopped it at the end of the call.
		ts := c.sink.(*timeSink)
		ts.mu.Lock()
		names, stops := slices.Clone(ts.tools), ts.stops
		ts.mu.Unlock()
		if !slices.Equal(names, []string{"probe"}) || stops != 1 {
			t.Fatalf("%s: entries %v, stops %d, want [probe] and 1", c.name, names, stops)
		}
	}
}

// TestChildEnvHasNoToolTime: a child run gets no ToolTime from its parent. The time of a
// child call goes through ChildTime.
func TestChildEnvHasNoToolTime(t *testing.T) {
	parent := &tools.Env{SessionID: "p", ToolTime: func(string) func() { return func() {} }}
	child := childEnv(parent, &sessions.Session{ID: "c1", Kind: KindSubagent}, tools.TodoLimits{})
	if child.ToolTime != nil {
		t.Fatal("a child run shows no time through ToolTime")
	}
}
