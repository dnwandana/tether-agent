package agent

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/provider"
)

// limitProv fails each call before the first byte with err while err is not nil. Else it
// answers like fakeProv.
type limitProv struct {
	*fakeProv
	err   error
	calls int
}

func (p *limitProv) Stream(c context.Context, req provider.Request) (<-chan provider.Event, error) {
	p.calls++
	if p.err != nil {
		return nil, p.err
	}
	return p.fakeProv.Stream(c, req)
}

// usedUp returns the error of a call to entry whose plan quota is used up until reset.
func usedUp(entry string, reset time.Time) error {
	return fmt.Errorf("provider %s: %w: %w", entry, provider.ErrBeforeFirstByte, &provider.HTTPStatusError{Code: 429,
		Body: `{"type":"error","error":{"type":"GoUsageLimitError","message":"Go usage limit exceeded"}}`, ResetAt: reset})
}

// Only the first model call of a turn with Force has Force.
func TestForceIsForTheFirstCallOnly(t *testing.T) {
	for _, force := range []bool{true, false} {
		fp := echoRounds(1, text("done"))
		a, sess := newAgent(t, fp, echoTool{})
		if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go", Toolsets: all(), System: "SYS", Force: force}); err != nil {
			t.Fatal(err)
		}
		if len(fp.requests) != 2 || fp.requests[0].Force != force || fp.requests[1].Force {
			t.Fatalf("Force %v: %d requests, %v %v", force, len(fp.requests), fp.requests[0].Force, fp.requests[1].Force)
		}
	}
}

// A turn with Force calls an entry that is in a quota skip.
func TestForceCallsASkippedEntry(t *testing.T) {
	p := &limitProv{fakeProv: scripted(text("back")), err: usedUp("primary", time.Now().Add(2*time.Hour))}
	a, sess := newAgent(t, p.fakeProv)
	useProviders(t, a, map[string]provider.Provider{"primary": p})
	turn := Turn{Session: sess, UserText: "go", System: "SYS"}
	if _, err := a.RunTurn(ctx, turn); err == nil || p.calls != 1 {
		t.Fatal(err, p.calls)
	}
	p.err = nil
	if _, err := a.RunTurn(ctx, turn); err == nil || p.calls != 1 {
		t.Fatal("a turn with no Force makes no call in the skip:", err, p.calls)
	}
	turn.Force = true
	if res, err := a.RunTurn(ctx, turn); err != nil || res.Final != "back" || p.calls != 2 {
		t.Fatal(res, err, p.calls)
	}
}

// OnStream runs one time in the turn, before the first text.
func TestOnStreamRunsOnceBeforeTheFirstText(t *testing.T) {
	fp := scripted(step{text: "a", calls: []provider.ToolCall{tc("c1", "echo", `{"s":"x"}`)}}, text("done"))
	a, sess := newAgent(t, fp, echoTool{})
	sink := &recSink{}
	runs, before := 0, -1
	res, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go", Toolsets: all(), Sink: sink, OnStream: func() {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		runs++
		before = len(sink.deltas)
	}})
	if err != nil || !res.Streamed || runs != 1 || before != 0 {
		t.Fatal(res, err, runs, before)
	}
}

func TestStreamedNeedsAGoodEvent(t *testing.T) {
	boom := errors.New("boom")
	for _, c := range []struct {
		name string
		s    step
		want bool
	}{
		{"only an error", step{err: boom}, false},
		{"text and then an error", step{text: "part", err: boom}, true},
		{"a tool call and then an error", step{calls: []provider.ToolCall{tc("c1", "echo", `{}`)}, err: boom}, true},
		{"an empty answer", text(""), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, sess := newAgent(t, scripted(c.s), echoTool{})
			runs := 0
			res, _ := a.RunTurn(ctx, Turn{Session: sess, UserText: "go", Toolsets: all(), OnStream: func() { runs++ }})
			if res.Streamed != c.want || (runs == 1) != c.want {
				t.Fatal(res.Streamed, runs)
			}
		})
	}
	// A nil OnStream still sets Streamed.
	a, sess := newAgent(t, scripted(text("ok")))
	if res, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go"}); err != nil || !res.Streamed {
		t.Fatal(res, err)
	}
}

// The time of OnStream does not count as idle time of the stream.
func TestSlowOnStreamIsNotIdleTime(t *testing.T) {
	a, sess := newAgent(t, scripted(text("ok")))
	a.streamIdle = 50 * time.Millisecond
	res, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go", OnStream: func() { time.Sleep(150 * time.Millisecond) }})
	if err != nil || res.Final != "ok" {
		t.Fatal(res, err)
	}
}
