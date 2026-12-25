package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/cron"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// cronTurn returns the turn error with its wraps, so the cron retry can find the HTTP status
// and the connection error. The no-op sleep keeps the retries of the chain fast.
func TestCronTurnKeepsProviderErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }))
	dir := t.TempDir()
	writeConfig(t, dir, srv.URL)
	var slept atomic.Int32
	sleep := func(context.Context, time.Duration) error { slept.Add(1); return nil }
	a, err := New(ctx, Options{DataDir: dir, ProviderSleep: sleep})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	sess, err := a.Store.Create(ctx, sessions.Session{Source: "cron", Kind: "cron", Key: "cron:j1"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.cronTurn(ctx, cron.CronTurn{Session: sess, Text: "report"})
	var se *provider.HTTPStatusError
	if !errors.As(err, &se) || se.Code != 503 {
		t.Fatal(err)
	}
	if slept.Load() == 0 {
		t.Fatal("the chain must wait through Options.ProviderSleep before a retry")
	}
	srv.Close()
	if _, err = a.cronTurn(ctx, cron.CronTurn{Session: sess, Text: "report"}); !errors.Is(err, provider.ErrConnection) {
		t.Fatal(err)
	}
}

// Force makes the chain call an entry that is in a quota skip.
func TestCronTurnForce(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			calls.Add(1)
		}
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(429)
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	writeConfig(t, dir, srv.URL)
	sleep := func(context.Context, time.Duration) error { return nil }
	a, err := New(ctx, Options{DataDir: dir, ProviderSleep: sleep})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	for i, c := range []struct {
		force bool
		want  int32
	}{{false, 1}, {false, 1}, {true, 2}} {
		sess, err := a.Store.Create(ctx, sessions.Session{Source: "cron", Kind: "cron", Key: "cron:j1"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.cronTurn(ctx, cron.CronTurn{Session: sess, Text: "report", Force: c.force}); err == nil {
			t.Fatalf("turn %d: no error", i)
		}
		if got := calls.Load(); got != c.want {
			t.Fatalf("turn %d: %d calls, want %d", i, got, c.want)
		}
	}
}
