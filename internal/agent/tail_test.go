package agent

import (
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
		env := &tools.Env{SessionID: sess.ID, SessionKey: sess.Key, Values: map[string]any{}, Tail: staleTail{}}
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
	ct := tools.ChildTimeFunc(func(uint64, string) func() { return func() {} })
	parent := &tools.Env{SessionID: "p", Tail: staleTail{}, ChildTime: ct}
	child := childEnv(parent, &sessions.Session{ID: "c1", Kind: KindSubagent})
	if child.Tail != nil {
		t.Fatal("a child run shows no output tail")
	}
	if child.ChildTime == nil {
		t.Fatal("a child run keeps the child time of its parent")
	}
}
