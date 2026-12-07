package gateway

import (
	"testing"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/provider"
)

func TestAdmitLocked(t *testing.T) {
	openRun := func() *RunState { return &RunState{Steer: agent.NewSteerQueue(), owner: true} }
	queued := func(in Inbound) *pendingTurn { return &pendingTurn{in: in, ready: make(chan struct{})} }
	for _, c := range []struct {
		name  string
		setup func(ks *keyState)
		p     *pendingTurn
		limit int
		want  admitOutcome
		check func(t *testing.T, ks *keyState, p *pendingTurn, ad admission)
	}{
		{"free key", func(ks *keyState) {}, &pendingTurn{in: inb("k", "hi")}, 20, admitClaimed,
			func(t *testing.T, ks *keyState, p *pendingTurn, ad admission) {
				if !ks.busy || ks.current != p {
					t.Fatalf("busy=%v current=%v", ks.busy, ks.current)
				}
			}},
		{"system turn", func(ks *keyState) { ks.busy = true },
			&pendingTurn{kind: turnSystem, in: inb("k", "note")}, 0, admitQueuedNoAck,
			func(t *testing.T, ks *keyState, p *pendingTurn, ad admission) {
				if ad.slot != nil || len(ks.queue) != 1 {
					t.Fatalf("slot=%v queue=%d", ad.slot, len(ks.queue))
				}
			}},
		{"goal turn", func(ks *keyState) { ks.busy = true },
			&pendingTurn{kind: turnGoal, in: inb("k", "go on")}, 0, admitQueuedNoAck, nil},
		{"slash text", func(ks *keyState) { ks.busy = true }, &pendingTurn{in: inb("k", "/help")}, 20, admitQueuedNoAck,
			func(t *testing.T, ks *keyState, p *pendingTurn, ad admission) {
				if ad.slot != nil {
					t.Fatalf("slot = %v", ad.slot)
				}
			}},
		{"media", func(ks *keyState) { ks.busy = true }, &pendingTurn{in: media("k")}, 20, admitQueued,
			func(t *testing.T, ks *keyState, p *pendingTurn, ad admission) {
				if ad.slot == nil {
					t.Fatal("no ack slot")
				}
			}},
		{"full queue", func(ks *keyState) {
			ks.busy = true
			ks.queue = []*pendingTurn{queued(inb("k", "a")), queued(inb("k", "b"))}
		}, &pendingTurn{in: media("k")}, 2, admitFull,
			func(t *testing.T, ks *keyState, p *pendingTurn, ad admission) {
				if len(ks.queue) != 2 {
					t.Fatalf("queue = %d", len(ks.queue))
				}
			}},
		{"member merge", func(ks *keyState) {
			ks.busy = true
			ks.running = openRun()
			ks.queue = []*pendingTurn{queued(sharedMember("k", "8", "x"))}
		}, &pendingTurn{in: sharedMember("k", "8", "more")}, 20, admitMerged,
			func(t *testing.T, ks *keyState, p *pendingTurn, ad admission) {
				if got := ks.queue[len(ks.queue)-1].in.Text; got != "x\nmore" {
					t.Fatalf("text = %q", got)
				}
			}},
		{"enqueue on busy key", func(ks *keyState) { ks.busy = true; ks.running = openRun() },
			&pendingTurn{in: inb("k", "go")}, 0, admitQueuedNoAck,
			func(t *testing.T, ks *keyState, p *pendingTurn, ad admission) {
				if ks.running.Steer.Pending() != "" || len(ks.queue) != 1 {
					t.Fatalf("steer=%q queue=%d", ks.running.Steer.Pending(), len(ks.queue))
				}
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := &Gateway{Deps: testDeps(t, &fakeProv{})}
			ks := g.key("k")
			c.setup(ks)
			if c.p.newRenderer == nil {
				c.p.newRenderer = func() Renderer { return &recRenderer{} }
			}
			g.mu.Lock()
			ad := g.admitLocked(ks, c.p, c.limit)
			g.mu.Unlock()
			if ad.after == nil {
				t.Fatal("after is nil")
			}
			ad.after()
			if ad.outcome != c.want {
				t.Fatalf("outcome = %d, want %d", ad.outcome, c.want)
			}
			if c.check != nil {
				c.check(t, ks, c.p, ad)
			}
		})
	}
	t.Run("steer", func(t *testing.T) {
		g := &Gateway{Deps: testDeps(t, &fakeProv{})}
		ks := g.key("k")
		ks.busy = true
		rs := openRun()
		ks.running = rs
		p := &pendingTurn{in: inb("k", "go"), newRenderer: func() Renderer { return &recRenderer{} }}
		g.mu.Lock()
		ad := g.admitLocked(ks, p, 20)
		g.mu.Unlock()
		ad.after()
		if ad.outcome != admitSteered || rs.Steer.Pending() != "go" {
			t.Fatalf("outcome=%d pending=%q", ad.outcome, rs.Steer.Pending())
		}
	})
}

func TestTextTurn(t *testing.T) {
	imgs := []provider.Image{{MIME: "image/png", Data: []byte("x")}}
	got := textTurn(Inbound{Key: "k", Text: "old", Images: imgs, Files: []string{"f"}, Slash: true, UserID: "u"}, "new", false)
	if got.Text != "new" || got.Images != nil || got.Files != nil || !got.IsText || got.Slash || got.Owner ||
		got.Key != "k" || got.UserID != "u" {
		t.Fatalf("got %+v", got)
	}
}
