package gateway

import (
	"context"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// steerInto admits in as a busy text of the key "k" and returns the outcome.
func steerInto(g *Gateway, ks *keyState, in Inbound) admitOutcome {
	p := &pendingTurn{in: in, newRenderer: func() Renderer { return &recRenderer{} }}
	g.mu.Lock()
	ad := g.admitLocked(ks, p, 20)
	g.mu.Unlock()
	ad.after()
	return ad.outcome
}

func TestOwnerSteers(t *testing.T) {
	g := &Gateway{Deps: testDeps(t, &fakeProv{})}
	ks := g.key("k")
	ks.busy = true
	ks.running = &RunState{Steer: agent.NewSteerQueue(), SessionID: "s1", owner: true}
	if texts, newest := g.OwnerSteers("s1"); len(texts) != 0 || newest != 0 {
		t.Fatalf("a session with no steer: %q %d", texts, newest)
	}
	if got := steerInto(g, ks, inb("k", "yes, delete it")); got != admitSteered {
		t.Fatalf("outcome = %d", got)
	}
	texts, first := g.OwnerSteers("s1")
	if !reflect.DeepEqual(texts, []string{"yes, delete it"}) || first <= math.MaxInt64/2 {
		t.Fatalf("%q %d", texts, first)
	}
	// The same text again is a new owner message: the number grows.
	steerInto(g, ks, inb("k", "yes, delete it"))
	texts, second := g.OwnerSteers("s1")
	if !reflect.DeepEqual(texts, []string{"yes, delete it", "yes, delete it"}) || second <= first {
		t.Fatalf("%q %d then %d", texts, first, second)
	}
	if texts, newest := g.OwnerSteers("s2"); len(texts) != 0 || newest != 0 {
		t.Fatalf("another session: %q %d", texts, newest)
	}
	// The result is a copy.
	texts[0] = "changed"
	if again, _ := g.OwnerSteers("s1"); again[0] != "yes, delete it" {
		t.Fatal(again)
	}
	// The clear removes the texts and gives a higher number.
	g.mu.Lock()
	g.clearOwnerSteersLocked("s1")
	g.clearOwnerSteersLocked("s2") // a session with no entry gets none
	g.mu.Unlock()
	if texts, third := g.OwnerSteers("s1"); len(texts) != 0 || third <= second {
		t.Fatalf("after the clear: %q %d (before %d)", texts, third, second)
	}
	if _, newest := g.OwnerSteers("s2"); newest != 0 {
		t.Fatal(newest)
	}
}

func TestOwnerSteersKeepTheLastTen(t *testing.T) {
	g := &Gateway{Deps: testDeps(t, &fakeProv{})}
	g.mu.Lock()
	for _, s := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l"} {
		g.addOwnerSteerLocked("s1", s)
	}
	g.mu.Unlock()
	texts, _ := g.OwnerSteers("s1")
	if len(texts) != 10 || texts[0] != "c" || texts[9] != "l" {
		t.Fatal(texts)
	}
}

func TestOwnerSteersSkipAMember(t *testing.T) {
	g := &Gateway{Deps: testDeps(t, &fakeProv{})}
	ks := g.key("k")
	ks.busy = true
	// A member turn of a shared session takes the steer of a member.
	ks.running = &RunState{Steer: agent.NewSteerQueue(), SessionID: "s1", owner: false}
	if got := steerInto(g, ks, sharedMember("k", "8", "delete it")); got != admitSteered {
		t.Fatalf("outcome = %d", got)
	}
	if texts, newest := g.OwnerSteers("s1"); len(texts) != 0 || newest != 0 {
		t.Fatalf("a member steer is kept: %q %d", texts, newest)
	}
}

func TestOwnerSteersFromTheSteerCommand(t *testing.T) {
	g, f, _, _ := busyGateway(t)
	if err := g.Handle(context.Background(), inb("k", "/steer also check the error log"), f.new); err != nil {
		t.Fatal(err)
	}
	rs := g.mustRun(t, "k")
	if texts, _ := g.OwnerSteers(rs.SessionID); !reflect.DeepEqual(texts, []string{"also check the error log"}) {
		t.Fatal(texts)
	}
}

func TestOwnerTurnClearsTheOwnerSteers(t *testing.T) {
	ctx := context.Background()
	g, _ := gatewayWithSlowProvider(t, 0)
	f := &recFactory{}
	if err := g.Handle(ctx, inb("k", "first"), f.new); err != nil {
		t.Fatal(err)
	}
	sess, err := g.Deps.Store.Active(ctx, "k")
	if err != nil || sess == nil {
		t.Fatal(sess, err)
	}
	g.mu.Lock()
	g.addOwnerSteerLocked(sess.ID, "yes")
	g.mu.Unlock()
	_, before := g.OwnerSteers(sess.ID)
	// A system turn (a batch result) writes no owner row, so the steers stay.
	if err := g.EnqueueAs(ctx, "k", "[Background delegation bg_1 finished]\n{}", true, tools.OutsideFacts{}); err != nil {
		t.Fatal(err)
	}
	g.Wait(5 * time.Second)
	if texts, newest := g.OwnerSteers(sess.ID); len(texts) != 1 || newest != before {
		t.Fatalf("after a system turn: %q %d (before %d)", texts, newest, before)
	}
	// The next message of the owner writes a user row, so the steers go.
	if err := g.Handle(ctx, inb("k", "second"), f.new); err != nil {
		t.Fatal(err)
	}
	if texts, after := g.OwnerSteers(sess.ID); len(texts) != 0 || after <= before {
		t.Fatalf("after an owner turn: %q %d (before %d)", texts, after, before)
	}
}

func TestForgetOwnerSteers(t *testing.T) {
	g := &Gateway{Deps: testDeps(t, &fakeProv{})}
	g.mu.Lock()
	g.addOwnerSteerLocked("s1", "yes")
	g.addOwnerSteerLocked("s2", "no")
	g.mu.Unlock()
	g.ForgetOwnerSteers("s1")
	if texts, newest := g.OwnerSteers("s1"); len(texts) != 0 || newest != 0 {
		t.Fatalf("%q %d", texts, newest)
	}
	if texts, _ := g.OwnerSteers("s2"); len(texts) != 1 {
		t.Fatal("another session must keep its steers", texts)
	}
}

// The first turn of a new goal is a new instruction of the owner. A later turn of the goal and
// a resume are not.
func TestNewGoalClearsTheOwnerSteers(t *testing.T) {
	ctx := context.Background()
	const goal = "fix the flaky cron test and keep the other tests of the package as they are now"
	for _, c := range []struct {
		name  string
		start func(g *Gateway, sessionID string) error
		clear bool
	}{
		{"a new goal", func(g *Gateway, _ string) error {
			return g.Handle(ctx, inb("k", "/goal "+goal), (&recFactory{}).new)
		}, true},
		{"a continuation", func(g *Gateway, id string) error {
			st, err := g.Deps.Goals.Update(ctx, id, func(st *goals.State, _ bool) error {
				*st = goals.NewState(goal, goals.Contract{}, 20, time.Now())
				return nil
			})
			if err != nil {
				return err
			}
			return g.enqueueGoal(ctx, "k", goals.Continuation{SessionID: id, Text: goals.ContinuationPrompt(st, nil),
				Epoch: st.Epoch, LineKind: goals.LineContinue, Reason: goalStartReason, Used: 1, Max: 20})
		}, false},
		{"a resume", func(g *Gateway, id string) error {
			if _, err := g.Deps.Goals.Update(ctx, id, func(st *goals.State, _ bool) error {
				*st = goals.NewState(goal, goals.Contract{}, 20, time.Now())
				st.SetStatus(goals.StatusPaused, "")
				return nil
			}); err != nil {
				return err
			}
			return g.Handle(ctx, inb("k", "/goal resume"), (&recFactory{}).new)
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			fp := &fakeProv{}
			g := &Gateway{Deps: goalDeps(t, fp, fixedJudge{reply: doneVerdict})}
			if err := g.Handle(ctx, inb("k", "first"), (&recFactory{}).new); err != nil {
				t.Fatal(err)
			}
			sess, err := g.Deps.Store.Active(ctx, "k")
			if err != nil || sess == nil {
				t.Fatal(sess, err)
			}
			g.mu.Lock()
			g.addOwnerSteerLocked(sess.ID, "yes")
			g.mu.Unlock()
			_, before := g.OwnerSteers(sess.ID)
			turns := len(fp.lastUserTexts())
			if err := c.start(g, sess.ID); err != nil {
				t.Fatal(err)
			}
			waitFor(t, func() bool { return len(fp.lastUserTexts()) > turns })
			if !g.Wait(5 * time.Second) {
				t.Fatal("wait")
			}
			texts, after := g.OwnerSteers(sess.ID)
			if cleared := len(texts) == 0 && after > before; cleared != c.clear || (!c.clear && after != before) {
				t.Fatalf("steers %q, number %d then %d, want a clear: %v", texts, before, after, c.clear)
			}
		})
	}
}
