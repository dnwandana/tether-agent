package app

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// statusFake is a "telegram" channel that records each status send.
type statusFake struct {
	fakeChannel
	mu   sync.Mutex
	sent []string
	to   gateway.Target
}

func (f *statusFake) SendStatus(_ context.Context, to gateway.Target, text string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.to = to
	f.sent = append(f.sent, text)
	return "42", nil
}

func (f *statusFake) EditStatus(context.Context, gateway.Target, string, string) error { return nil }

func (f *statusFake) EndStatus(context.Context, gateway.Target, string, string, agent.BatchEnd) error {
	return nil
}

const runText = "⏳ Background delegation still runs · 3 min · 1 of 4 tasks done"

// statusApp returns a gateway-role App with statusFake as "telegram" and an active
// session on the key telegram:dm:5.
func statusApp(t *testing.T) (*App, *statusFake) {
	t.Helper()
	a := gatewayApp(t, "", "")
	f := &statusFake{}
	a.Gateway().Channels["telegram"] = f
	if _, err := a.Store.ActiveOrCreate(ctx, "telegram:dm:5",
		sessions.Session{Source: "telegram", ChatID: "5", Kind: "chat"}); err != nil {
		t.Fatal(err)
	}
	return a, f
}

func TestBatchesShowStatusWired(t *testing.T) {
	a, f := statusApp(t)
	if a.Batches.ShowStatus == nil {
		t.Fatal("the gateway role must set Batches.ShowStatus")
	}
	ref, err := a.Batches.ShowStatus(ctx, agent.BatchStatus{Key: "telegram:dm:5", Text: runText})
	if err != nil || ref != "42" {
		t.Fatalf("ref %q, err %v", ref, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sent) != 1 || f.sent[0] != runText || f.to != (gateway.Target{Source: "telegram", ChatID: "5"}) {
		t.Fatalf("sent %q to %+v", f.sent, f.to)
	}
}

func TestBatchesShowStatusOffWhenStopping(t *testing.T) {
	a, f := statusApp(t)
	a.Gateway().StopStarted()
	_, err := a.Batches.ShowStatus(ctx, agent.BatchStatus{Key: "telegram:dm:5", Text: runText})
	if !errors.Is(err, agent.ErrStatusOff) {
		t.Fatalf("err %v, want ErrStatusOff", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sent) != 0 {
		t.Fatalf("a status message after the stop: %q", f.sent)
	}
}

func TestStatusErrMapsStopping(t *testing.T) {
	if err := statusErr(fmt.Errorf("send: %w", gateway.ErrStopping)); !errors.Is(err, agent.ErrStatusOff) {
		t.Fatalf("wrapped ErrStopping: %v", err)
	}
	if err := statusErr(agent.ErrStatusHeld); !errors.Is(err, agent.ErrStatusHeld) {
		t.Fatalf("ErrStatusHeld: %v", err)
	}
	if err := statusErr(nil); err != nil {
		t.Fatalf("nil: %v", err)
	}
}
