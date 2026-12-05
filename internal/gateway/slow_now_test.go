package gateway

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// TestNowCancelsASlowCommand checks that /now stops a slow command that holds the key, drops
// its reply, and lets the queued message run at once.
func TestNowCancelsASlowCommand(t *testing.T) {
	s := registerSlowCommand(t)
	g, _ := gatewayWithSlowProvider(t, 0)
	f := &recFactory{}
	submitNow(t, g, inb("A", "/slowtest"), f, nil)
	s.waitStarted(t)
	queued := make(chan error, 1)
	g.Submit(context.Background(), inb("A", "hello"), f.new, func(err error) { queued <- err })
	waitFor(t, func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return len(g.key("A").queue) == 1
	})
	if took, waiting, _ := g.takeOver("A", 0, 0); !took || waiting != 1 {
		t.Fatalf("/now took %v with %d waiting, want true with 1", took, waiting)
	}
	select {
	case err := <-s.ended:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the slow command ended with %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("/now did not cancel the slow command")
	}
	select {
	case <-queued:
	case <-time.After(5 * time.Second):
		t.Fatal("the queued message did not run after /now")
	}
	if slices.Contains(f.acks(), "slow done") {
		t.Fatalf("a slow command that /now stopped sent its reply: %q", f.acks())
	}
}
