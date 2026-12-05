package gateway

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
)

// slowCmd is the fake command /slowtest. It is slow in all forms. Its Run waits for the gate
// or for the end of its context, and then sends "slow done".
type slowCmd struct {
	started  chan struct{}
	gate     chan struct{}
	ended    chan error
	openOnce sync.Once
}

func (s *slowCmd) open() { s.openOnce.Do(func() { close(s.gate) }) }

func (s *slowCmd) waitStarted(t *testing.T) {
	t.Helper()
	select {
	case <-s.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the slow command did not start")
	}
}

// registerSlowCommand registers /slowtest and removes it at the end of the test.
func registerSlowCommand(t *testing.T) *slowCmd {
	t.Helper()
	s := &slowCmd{started: make(chan struct{}, 4), gate: make(chan struct{}), ended: make(chan error, 4)}
	Register(Command{Name: "slowtest", Help: "A slow test command", Slow: func(string) bool { return true },
		Run: func(ctx context.Context, c *CommandCtx, _ string) error {
			s.started <- struct{}{}
			var err error
			select {
			case <-s.gate:
			case <-ctx.Done():
				err = ctx.Err()
			}
			c.send(Reply{Text: "slow done"})
			s.ended <- err
			return err
		}})
	t.Cleanup(func() { Unregister("slowtest") })
	t.Cleanup(s.open)
	return s
}

// submitNow calls Submit and fails the test when Submit does not return in 2 s.
func submitNow(t *testing.T, g *Gateway, in Inbound, f *recFactory, done func(error)) {
	t.Helper()
	back := make(chan struct{})
	go func() { g.Submit(context.Background(), in, f.new, done); close(back) }()
	select {
	case <-back:
	case <-time.After(2 * time.Second):
		t.Fatal("Submit waited for the slow command")
	}
}

func TestSlowCommandFreesThePollWorker(t *testing.T) {
	s := registerSlowCommand(t)
	g, _ := gatewayWithSlowProvider(t, 0)
	f := &recFactory{}
	bDone := make(chan error, 1)
	go func() {
		// One goroutine sends both messages, like the poll worker of one chat.
		g.Submit(context.Background(), inb("A", "/slowtest"), f.new, nil)
		g.Submit(context.Background(), inb("B", "hi"), f.new, func(err error) { bDone <- err })
	}()
	s.waitStarted(t)
	select {
	case err := <-bDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the turn of key B waited for the slow command of key A")
	}
	s.open()
	if !g.Wait(5 * time.Second) {
		t.Fatal("wait")
	}
}

func TestSlowCommandQueuesTextOfItsKey(t *testing.T) {
	s := registerSlowCommand(t)
	g, fp := gatewayWithSlowProvider(t, 0)
	f := &recFactory{}
	submitNow(t, g, inb("A", "/slowtest"), f, nil)
	s.waitStarted(t)
	// A plain text on a busy key goes to the steer debouncer, so its done callback comes at
	// once. The test checks the provider calls, not the callback.
	submitNow(t, g, inb("A", "hello"), f, nil)
	time.Sleep(500 * time.Millisecond)
	fp.mu.Lock()
	early := len(fp.reqs)
	fp.mu.Unlock()
	if early != 0 {
		t.Fatal("a text of the key ran before the slow command ended")
	}
	s.open()
	waitFor(t, func() bool { return slices.Contains(fp.lastUserTexts(), "hello") })
	if !g.Wait(5 * time.Second) {
		t.Fatal("wait")
	}
}

func TestSlowCommandBusyReplyForOtherCommand(t *testing.T) {
	s := registerSlowCommand(t)
	g, _ := gatewayWithSlowProvider(t, 0)
	f := &recFactory{}
	submitNow(t, g, inb("A", "/slowtest"), f, nil)
	s.waitStarted(t)
	submitNow(t, g, inb("A", "/effort high"), f, nil)
	if want := fmt.Sprintf(BusyCommandReply, "effort"); !slices.Contains(f.acks(), want) {
		t.Fatalf("%q", f.acks())
	}
	s.open()
	if !g.Wait(5 * time.Second) {
		t.Fatal("wait")
	}
}

func TestSlowCommandStopCancelsWithNoReply(t *testing.T) {
	s := registerSlowCommand(t)
	g, _ := gatewayWithSlowProvider(t, 0)
	f := &recFactory{}
	done := make(chan error, 1)
	submitNow(t, g, inb("A", "/slowtest"), f, func(err error) { done <- err })
	s.waitStarted(t)
	submitNow(t, g, inb("A", "/stop"), f, nil)
	if err := <-s.ended; err != context.Canceled {
		t.Fatalf("the context of the slow command: %v, want context.Canceled", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("a stopped slow command gives no error: %v", err)
	}
	if !g.Wait(5 * time.Second) {
		t.Fatal("wait")
	}
	if acks := f.acks(); len(acks) == 0 || acks[len(acks)-1] != StopReply {
		t.Fatalf("no reply may come after the stop reply: %q", acks)
	}
}

func TestSlowCommandMemberRefused(t *testing.T) {
	s := registerSlowCommand(t)
	g, _ := gatewayWithSlowProvider(t, 0)
	f := &recFactory{}
	in := inb("A", "/slowtest")
	in.Owner = false
	submitNow(t, g, in, f, nil)
	if acks := f.acks(); len(acks) != 1 || acks[0] != fmt.Sprintf(ownerOnlyReply, "slowtest") {
		t.Fatalf("%q", acks)
	}
	select {
	case <-s.started:
		t.Fatal("a member started an owner-only slow command")
	default:
	}
}

func TestSlowCommandGatewayStop(t *testing.T) {
	for _, stop := range []bool{true, false} {
		t.Run(fmt.Sprintf("BeginStopping=%v", stop), func(t *testing.T) {
			s := registerSlowCommand(t)
			g, _ := gatewayWithSlowProvider(t, 0)
			f := &recFactory{}
			work, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			g.Submit(work, inb("A", "/slowtest"), f.new, func(err error) { done <- err })
			s.waitStarted(t)
			if stop {
				g.BeginStopping(context.Background())
			}
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("the rest did not return after the stop")
			}
			if !g.Wait(5 * time.Second) {
				t.Fatal("Wait did not return")
			}
			if slices.Contains(f.acks(), "slow done") {
				t.Fatalf("a stopped slow command sent its reply: %q", f.acks())
			}
			g.mu.Lock()
			busy := g.key("A").busy
			g.mu.Unlock()
			// BeginStopping freezes the keys, so only a cancel with no stop frees the key.
			if busy != stop {
				t.Fatalf("key busy %v, want %v", busy, stop)
			}
		})
	}
}
