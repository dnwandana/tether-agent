package gateway

import (
	"context"
	"testing"
	"time"
)

// withGate makes f hold each answer until release. The cleanup opens the gate, which lets
// all held answers go, and then waits for g. A nil g skips the wait.
func (f *fakeProv) withGate(t *testing.T, g *Gateway) *fakeProv {
	t.Helper()
	f.gate = make(chan struct{}, 64)
	t.Cleanup(func() {
		f.openGate()
		if g != nil {
			g.Wait(5 * time.Second)
		}
	})
	return f
}

// openGate lets all held and later answers go. Call release before it, not after it.
func (f *fakeProv) openGate() { f.gateOnce.Do(func() { close(f.gate) }) }

// release lets one held answer go.
func (f *fakeProv) release() { f.gate <- struct{}{} }

// activeCount returns the number of streams that run now.
func (f *fakeProv) activeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.active
}

// gatewayWithGatedProvider builds a gateway whose fake provider holds each answer until release.
func gatewayWithGatedProvider(t *testing.T) (*Gateway, *fakeProv) {
	t.Helper()
	fp := &fakeProv{}
	g := &Gateway{Deps: testDeps(t, fp)}
	fp.withGate(t, g)
	return g, fp
}

// TestGatedProviderHoldsTheAnswer checks that a gated fake answers only after release.
func TestGatedProviderHoldsTheAnswer(t *testing.T) {
	g, fp := gatewayWithGatedProvider(t)
	f := &recFactory{}
	done := make(chan error, 1)
	g.Submit(context.Background(), inb("k1", "hi"), f.new, func(err error) { done <- err })
	waitFor(t, func() bool { return fp.activeCount() == 1 })
	select {
	case err := <-done:
		t.Fatal("the turn ended before the release:", err)
	default:
	}
	fp.release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the turn did not end after the release")
	}
	if got := f.finals(); len(got) != 1 || got[0] != "ok" {
		t.Fatal(got)
	}
}

// TestZeroFakeProvAnswersAtOnce checks that the zero fakeProv has no gate.
func TestZeroFakeProvAnswersAtOnce(t *testing.T) {
	g := &Gateway{Deps: testDeps(t, &fakeProv{})}
	f := &recFactory{}
	if err := g.Handle(context.Background(), inb("k1", "hi"), f.new); err != nil {
		t.Fatal(err)
	}
	if got := f.finals(); len(got) != 1 || got[0] != "ok" {
		t.Fatal(got)
	}
}
