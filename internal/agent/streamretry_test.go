package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// inStream returns the error that an adapter gives for a used-up quota in the stream of entry.
func inStream(entry string) error {
	return fmt.Errorf("provider %s: the stream failed: %w", entry, &provider.HTTPStatusError{Code: 429,
		Body: `{"type":"GoUsageLimitError","message":"Go usage limit exceeded"}`, ResetAt: time.Now().Add(2 * time.Hour)})
}

// twoEntries returns an Agent whose chain is primary and then fallback, with their scripts.
func twoEntries(t *testing.T, first, second []step) (a *Agent, sess *sessions.Session, p, f *fakeProv) {
	t.Helper()
	p = &fakeProv{name: "primary", model: "m1", stamp: true, script: first}
	f = &fakeProv{name: "fallback", model: "m2", stamp: true, script: second}
	a, sess = newAgent(t, scripted())
	a.Cfg.Providers = map[string]config.Provider{"primary": {Model: "m1"}, "fallback": {Model: "m2"}}
	useProviders(t, a, map[string]provider.Provider{"primary": p, "fallback": f})
	a.Chains.Health.Sleep = func(context.Context, time.Duration) error { return nil }
	return a, sess, p, f
}

func TestStreamLimitGoesToTheFreeEntry(t *testing.T) {
	a, sess, p, f := twoEntries(t, []step{{err: inStream("primary")}}, []step{text("hi")})
	runs := 0
	res, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "q", OnStream: func() { runs++ }})
	if err != nil || res.Final != "hi" || !res.Streamed || runs != 1 || p.reqCount() != 1 || f.reqCount() != 1 {
		t.Fatal(res, err, runs, p.reqCount(), f.reqCount())
	}
	msgs := messages(t, a, sess.ID)
	if len(msgs) != 2 || msgs[1].Meta.Provider != "fallback" {
		t.Fatalf("one user row and one answer of the fallback: %+v", msgs)
	}
	// The failure is in Health, so the next turn skips the primary.
	f.script = []step{text("again")}
	if res, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "q2"}); err != nil || res.Final != "again" || p.reqCount() != 1 {
		t.Fatal(res, err, p.reqCount())
	}
}

func TestStreamLimitAfterTextEndsTheTurn(t *testing.T) {
	a, sess, p, f := twoEntries(t, []step{{text: "part", err: inStream("primary")}}, []step{text("hi")})
	res, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "q"})
	l, ok := provider.LimitOf(err)
	if !ok || l.Entry != "primary" || l.ResetAt.IsZero() || res.Final != "part" || p.reqCount() != 1 || f.reqCount() != 0 {
		t.Fatal(l, ok, res, err, p.reqCount(), f.reqCount())
	}
}

func TestStreamLimitWithNoFreeEntry(t *testing.T) {
	fp := &fakeProv{name: "primary", model: "test-model", stamp: true, script: []step{{err: inStream("primary")}}}
	a, sess := newAgent(t, fp)
	res, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "q"})
	if l, ok := provider.LimitOf(err); !ok || l.Entry != "primary" || res.Streamed || fp.reqCount() != 1 {
		t.Fatal(l, ok, res, err, fp.reqCount())
	}
}

// The second call also fails in the stream. The error then has both entries, and no third call comes.
func TestStreamLimitOfBothEntries(t *testing.T) {
	a, sess, p, f := twoEntries(t, []step{{err: inStream("primary")}}, []step{{err: inStream("fallback")}})
	_, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "q"})
	if _, ok := provider.LimitOf(err); !ok || p.reqCount() != 1 || f.reqCount() != 1 {
		t.Fatal(ok, err, p.reqCount(), f.reqCount())
	}
	if s := err.Error(); !strings.Contains(s, "provider primary") || !strings.Contains(s, "provider fallback") {
		t.Fatal(s)
	}
}

func TestOtherStreamErrorGetsNoSecondCall(t *testing.T) {
	a, sess, p, f := twoEntries(t, []step{{err: errors.New("the stream was cut")}}, []step{text("hi")})
	_, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "q"})
	if err == nil || !strings.Contains(err.Error(), "the stream was cut") || p.reqCount() != 1 || f.reqCount() != 0 {
		t.Fatal(err, p.reqCount(), f.reqCount())
	}
}
