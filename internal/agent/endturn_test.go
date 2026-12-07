package agent

import (
	"slices"
	"testing"
)

// An owner chat turn runs the 5 end steps in order, and the steer drain after them.
func TestEndTurnOrder(t *testing.T) {
	a, sess := newAgent(t, scripted(text("ok")))
	a.Checkpoints = &fakeTurns{}
	var steps []string
	a.endTrace = func(step string) { steps = append(steps, step) }
	q := NewSteerQueue()
	q.Push("later")
	res, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "hi", Toolsets: all(), Sink: &recSink{}, Steer: q})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"media", "card", "outside", "checkpoint", "reviews"}
	if !slices.Equal(steps, want) {
		t.Fatalf("got %v, want %v", steps, want)
	}
	if res.PendingSteer != "later" {
		t.Fatalf("the steer drain runs last: %q", res.PendingSteer)
	}
}

// An end with no setup runs no step and does not panic.
func TestEndTurnBeforeSetup(t *testing.T) {
	a, sess := newAgent(t, scripted(text("ok")))
	var steps []string
	a.endTrace = func(step string) { steps = append(steps, step) }
	var err error
	a.endTurn(ctx, &turnRun{t: Turn{Session: sess}, res: &TurnResult{}}, &err)
	if len(steps) != 0 {
		t.Fatal(steps)
	}
}
