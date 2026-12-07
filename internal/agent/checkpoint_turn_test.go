package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/tools"
)

// fakeTurns records the checkpoint turns of an agent. With off set, BeginTurn returns "".
// With block set, EndTurn waits until block closes.
type fakeTurns struct {
	mu     sync.Mutex
	off    bool
	block  chan struct{}
	n      int
	begins []string
	ends   []string
}

func (f *fakeTurns) BeginTurn(sessionID, label string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.off {
		return ""
	}
	f.n++
	f.begins = append(f.begins, sessionID+"|"+label)
	return fmt.Sprintf("t%d", f.n)
}

func (f *fakeTurns) EndTurn(_ context.Context, turnID string) {
	if f.block != nil {
		<-f.block
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ends = append(f.ends, turnID)
}

// waitEnds waits for the checkpoint ends of a, which run after RunTurn returns.
func waitEnds(t *testing.T, a *Agent) {
	t.Helper()
	if !a.WaitCheckpointEnds(5 * time.Second) {
		t.Fatal("the checkpoint ends did not finish")
	}
}

// lists returns copies of the begin records and the end records.
func (f *fakeTurns) lists() (begins, ends []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.begins), slices.Clone(f.ends)
}

// seenTurn returns the CheckpointTurn of the last call of the named tool.
func seenTurn(n namedTool) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.seen.CheckpointTurn
}

func TestCheckpointTurnForEachTurn(t *testing.T) {
	fp := scripted(toolCalls(tc("c1", "rec", `{}`)), text("done"), toolCalls(tc("c2", "rec", `{}`)), text("again"))
	rec := newNamed("rec", tools.SetFile)
	a, sess := newAgent(t, fp, rec)
	ft := &fakeTurns{}
	a.Checkpoints = ft
	env := &tools.Env{SessionID: sess.ID, SessionKey: sess.Key}
	long := "[now: 2026-12-02 09:14 +07] fix the failing tests in the gateway package today"
	if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: long, Toolsets: all(), System: "SYS", Env: env}); err != nil {
		t.Fatal(err)
	}
	if got := seenTurn(rec); got != "t1" {
		t.Fatalf("the tool call of the first turn has turn %q, want t1", got)
	}
	// The same env in a second turn: the stale id must not carry over.
	if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "again", Toolsets: all(), System: "SYS", Env: env}); err != nil {
		t.Fatal(err)
	}
	if got := seenTurn(rec); got != "t2" {
		t.Fatalf("the tool call of the second turn has turn %q, want t2", got)
	}
	waitEnds(t, a)
	begins, ends := ft.lists()
	want := []string{sess.ID + "|fix the failing tests in the gateway pac", sess.ID + "|again"}
	if !slices.Equal(begins, want) {
		t.Fatalf("begins %q, want %q", begins, want)
	}
	if !slices.Equal(ends, []string{"t1", "t2"}) {
		t.Fatalf("ends %q", ends)
	}
}

func TestForegroundChildSharesTheCheckpointTurn(t *testing.T) {
	fp := scripted(toolCalls(tc("c1", "delegate_task", `{"goal":"find x"}`)), toolCalls(tc("c2", "rec", `{}`)),
		text("child done"), text("final"))
	rec := newNamed("rec", tools.SetFile)
	a, _ := delegatorAgent(t, fp, rec)
	ft := &fakeTurns{}
	a.Checkpoints = ft
	sess, _ := a.Store.Create(ctx, sessionsFor("cli:user"))
	if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go", Toolsets: all(), Sink: &recSink{}, System: "SYS"}); err != nil {
		t.Fatal(err)
	}
	if got := seenTurn(rec); got != "t1" {
		t.Fatalf("the child call has turn %q, want the parent turn t1", got)
	}
	waitEnds(t, a)
	begins, ends := ft.lists()
	if !slices.Equal(begins, []string{sess.ID + "|go"}) || !slices.Equal(ends, []string{"t1"}) {
		t.Fatalf("one turn for the parent and the child: begins %q, ends %q", begins, ends)
	}
}

func TestBackgroundChildBeginsItsOwnCheckpointTurn(t *testing.T) {
	fp := scripted(toolCalls(tc("c1", "rec", `{}`)), text("child done"))
	rec := newNamed("rec", tools.SetFile)
	a, dl := delegatorAgent(t, fp, rec)
	ft := &fakeTurns{}
	a.Checkpoints = ft
	q := &enqueued{}
	dl.Batches.Enqueue = q.fn
	parent, _ := a.Store.Create(ctx, sessionsFor("telegram:dm:1"))
	env := &tools.Env{SessionID: parent.ID, SessionKey: parent.Key, CheckpointTurn: "parent-turn"}
	tools.SetTurnTools(env, all(), nil)
	goal := "build the release notes page for the new version"
	if _, err := dl.StartBackground(ctx, env, []tools.ChildSpecLite{{Goal: goal, Name: "1/1", ParentEnv: env}}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { return len(q.list()) == 1 })
	kids := childSessions(t, a, parent.ID)
	if len(kids) != 1 {
		t.Fatal(kids)
	}
	waitEnds(t, a)
	begins, ends := ft.lists()
	if !slices.Equal(begins, []string{kids[0].ID + "|subagent: build the release notes page for the new"}) {
		t.Fatalf("begins %q", begins)
	}
	if !slices.Equal(ends, []string{"t1"}) || seenTurn(rec) != "t1" {
		t.Fatalf("ends %q, seen %q", ends, seenTurn(rec))
	}
	if env.CheckpointTurn != "parent-turn" {
		t.Fatal("the parent env must keep its turn:", env.CheckpointTurn)
	}
}

func TestCheckpointTurnEndsAfterAnError(t *testing.T) {
	fp := scripted(step{err: errors.New("boom")})
	a, sess := newAgent(t, fp)
	ft := &fakeTurns{}
	a.Checkpoints = ft
	if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go", Toolsets: all(), System: "SYS"}); err == nil {
		t.Fatal("want the model error")
	}
	waitEnds(t, a)
	if _, ends := ft.lists(); !slices.Equal(ends, []string{"t1"}) {
		t.Fatalf("the turn must take the after snapshot after an error: %q", ends)
	}
}

func TestCheckpointTurnOffTakesNoTurn(t *testing.T) {
	fp := scripted(toolCalls(tc("c1", "rec", `{}`)), text("done"))
	rec := newNamed("rec", tools.SetFile)
	a, sess := newAgent(t, fp, rec)
	ft := &fakeTurns{off: true}
	a.Checkpoints = ft
	env := &tools.Env{SessionID: sess.ID, SessionKey: sess.Key, CheckpointTurn: "stale"}
	if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go", Toolsets: all(), System: "SYS", Env: env}); err != nil {
		t.Fatal(err)
	}
	if got := seenTurn(rec); got != "" {
		t.Fatalf("checkpoints are off, but the call has turn %q", got)
	}
	waitEnds(t, a)
	if _, ends := ft.lists(); len(ends) != 0 {
		t.Fatal("no EndTurn with no turn:", ends)
	}
}

// The "after" snapshot can take many seconds, so RunTurn must return before EndTurn ends.
func TestRunTurnDoesNotWaitForCheckpointEnd(t *testing.T) {
	fp := scripted(text("done"))
	a, sess := newAgent(t, fp)
	ft := &fakeTurns{block: make(chan struct{})}
	a.Checkpoints = ft
	done := make(chan error, 1)
	go func() {
		_, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go", Toolsets: all(), System: "SYS"})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		close(ft.block)
		t.Fatal("RunTurn waits for the checkpoint end")
	}
	if a.WaitCheckpointEnds(50 * time.Millisecond) {
		t.Fatal("WaitCheckpointEnds must time out while EndTurn runs")
	}
	if _, ends := ft.lists(); len(ends) != 0 {
		t.Fatal("EndTurn is blocked, but it recorded an end:", ends)
	}
	close(ft.block)
	waitEnds(t, a)
	if _, ends := ft.lists(); !slices.Equal(ends, []string{"t1"}) {
		t.Fatalf("ends %q, want t1", ends)
	}
}

// A background child can end its checkpoint turn while WaitCheckpointEnds waits at a stop.
// The wait must then also wait for that end, and it must not panic.
func TestCheckpointEndStartsDuringWait(t *testing.T) {
	a := &Agent{}
	first, second := make(chan struct{}), make(chan struct{})
	a.goCheckpointEnd(ctx, func(context.Context) { <-first })
	waited := make(chan bool, 1)
	go func() { waited <- a.WaitCheckpointEnds(5 * time.Second) }()
	// Give the wait time to start before the second end starts.
	time.Sleep(10 * time.Millisecond)
	a.goCheckpointEnd(ctx, func(context.Context) { <-second })
	close(first)
	select {
	case <-waited:
		t.Fatal("WaitCheckpointEnds returned while an end that started during the wait runs")
	case <-time.After(20 * time.Millisecond):
	}
	close(second)
	if !<-waited {
		t.Fatal("WaitCheckpointEnds timed out after each end returned")
	}

	// Ends that start from zero at the same time as a wait must not race with it.
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				a.goCheckpointEnd(ctx, func(context.Context) {})
			}
		})
	}
	for range 200 {
		a.WaitCheckpointEnds(time.Second)
	}
	close(stop)
	wg.Wait()
	if !a.WaitCheckpointEnds(5 * time.Second) {
		t.Fatal("WaitCheckpointEnds timed out after each end returned")
	}
}
