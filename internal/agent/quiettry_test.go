package agent

import (
	"context"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/provider"
)

// noticeCount returns the number of notices of sink.
func noticeCount(sink *noticeSink) int {
	sink.mu.Lock()
	defer sink.mu.Unlock()
	return len(sink.notices)
}

// A busy entry gives one wait notice. A try with Limit shows none.
func TestTryShowsNoNotice(t *testing.T) {
	for _, limit := range []bool{false, true} {
		p := &limitProv{fakeProv: scripted(), err: busyFor("primary", 30*time.Second)}
		a, sess := newAgent(t, p.fakeProv)
		useProviders(t, a, map[string]provider.Provider{"primary": p})
		a.Chains.Health.Sleep = func(context.Context, time.Duration) error { return nil }
		sink := &noticeSink{}
		res, err := a.RunTurn(ctx, Turn{Session: sess, UserText: LimitNote, Sink: sink, Limit: limit})
		if err == nil || res.Streamed || p.calls != 3 {
			t.Fatal(res, err, p.calls)
		}
		want := 1
		if limit {
			want = 0
		}
		if n := noticeCount(sink); n != want {
			t.Fatalf("Limit %v: %q", limit, sink.notices)
		}
	}
}

// The held notices go out after OnStream, in order.
func TestLimitTurnHoldsNoticesUntilTheStream(t *testing.T) {
	a, sess := quotaAgent(t, 1)
	sink := &noticeSink{}
	atStream := -1
	_, err := a.RunTurn(ctx, Turn{Session: sess, UserText: LimitNote, Sink: sink, Limit: true,
		OnStream: func() { atStream = noticeCount(sink) }})
	if err != nil || atStream != 0 || len(quotaNotices(sink)) != 1 {
		t.Fatal(err, atStream, sink.notices)
	}
}

// After the first event, the tool rounds see the original sink with its optional methods.
func TestLimitTurnKeepsTheOptionalSinks(t *testing.T) {
	fp := scripted(toolCalls(tc("c1", "echo", `{"s":"x"}`)), text("done"))
	a, sess := newAgent(t, fp, echoTool{})
	sink := &detailSink{}
	if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: LimitNote, Toolsets: all(), Sink: sink, Limit: true}); err != nil {
		t.Fatal(err)
	}
	if len(sink.durs) != 1 || len(sink.order) < 3 || sink.order[0] != `call c1 echo {"s":"x"}` {
		t.Fatalf("%q", sink.order)
	}
	if len(sink.deltas) != 1 || sink.deltas[0] != "done" {
		t.Fatal(sink.deltas)
	}
}

func TestLimitTurnAddsNoUserTurn(t *testing.T) {
	a, sess, _ := reviewAgent(t, scriptedForever(text("ok")))
	limitTurn := func() {
		t.Helper()
		if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: LimitNote, Toolsets: all(), System: "SYS", Limit: true}); err != nil {
			t.Fatal(err)
		}
	}
	userTurn(t, a, sess, "hi")
	limitTurn()
	limitTurn()
	if n := memoryCount(a, sess.ID); n != 1 {
		t.Fatal("a limit turn is not a user turn:", n)
	}
	userTurn(t, a, sess, "hi")
	if n := memoryCount(a, sess.ID); n != 2 {
		t.Fatal(n)
	}
	// The stored note rows do not count.
	if n, err := a.userTurns(ctx, sess.ID); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	// After a restart, a limit turn starts the count from the two user turns.
	a.Reviews.Forget(sess.ID)
	limitTurn()
	if n := memoryCount(a, sess.ID); n != 2 {
		t.Fatal(n)
	}
	// The limit turn of a goal has its own user row. The row counts from the next restart, but not
	// for the turn that just ended.
	a.Reviews.Forget(sess.ID)
	if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go on", Toolsets: all(), System: "SYS", Limit: true}); err != nil {
		t.Fatal(err)
	}
	if n := memoryCount(a, sess.ID); n != 2 {
		t.Fatal(n)
	}
	// After a restart, a user turn counts itself one time.
	a.Reviews.Forget(sess.ID)
	userTurn(t, a, sess, "hi")
	if n := memoryCount(a, sess.ID); n != 4 {
		t.Fatal(n)
	}
}

// busyFor returns a 429 with no quota signal and a Retry-After of d.
func busyFor(entry string, d time.Duration) error {
	return &provider.HTTPStatusError{Code: 429, Body: entry + " is overloaded", RetryAfter: d}
}
