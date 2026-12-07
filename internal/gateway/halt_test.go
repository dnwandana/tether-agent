package gateway

import (
	"slices"
	"testing"
)

func TestHaltRunsTheEffectsInOrder(t *testing.T) {
	for _, c := range []struct {
		q    queuePolicy
		want []string
	}{
		{queueDrop, []string{"run", "step", "work", "key"}},
		{queueKeep, []string{"run", "step", "work"}},
		{queueFront, []string{"run", "step", "work"}},
	} {
		var got []string
		rec := func(s string) func() { return func() { got = append(got, s) } }
		g := &Gateway{Deps: &Deps{CancelKey: func(string) { got = append(got, "key") }}}
		ks := g.key("k")
		cur := &pendingTurn{in: inb("k", "first"), cancel: rec("work")}
		ks.claim(cur)
		rs := &RunState{Cancel: rec("run"), StepCancel: rec("step")}
		ks.running = rs
		queued := &pendingTurn{in: inb("k", "later"), ready: make(chan struct{})}
		ks.queue = []*pendingTurn{queued}
		front := &pendingTurn{in: inb("k", "now")}
		g.mu.Lock()
		after := g.haltLocked(ks, "k", c.q, front)
		g.mu.Unlock()
		after()
		if !slices.Equal(got, c.want) || !rs.stopped || !cur.dropped() {
			t.Fatalf("policy %d: %v stopped=%v", c.q, got, rs.stopped)
		}
		switch c.q {
		case queueDrop:
			if cur.tookOver() || len(ks.queue) != 0 || !queued.dropped() {
				t.Fatalf("drop: %v", ks.queue)
			}
			<-queued.ready // closed
		case queueKeep:
			if !cur.tookOver() || len(ks.queue) != 1 || ks.queue[0] != queued {
				t.Fatalf("keep: %v", ks.queue)
			}
		case queueFront:
			if !cur.tookOver() || len(ks.queue) != 2 || ks.queue[0] != front {
				t.Fatalf("front: %v", ks.queue)
			}
		}
	}
}
