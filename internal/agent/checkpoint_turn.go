package agent

import (
	"context"
	"time"
)

// checkpointLabelMax is the maximum number of runes of the task text in a checkpoint label.
const checkpointLabelMax = 40

// beginCheckpointTurn starts the checkpoint turn of the run and puts its id into the env. It
// sets run.ckEnd, the function that ends the turn, or leaves it nil when the run owns no turn.
func (a *Agent) beginCheckpointTurn(run *turnRun) {
	t, env := run.t, run.env
	if !run.policy.checkpoint {
		env.CheckpointTurn = ""
		return
	}
	if t.Session.Kind == KindSubagent && env.CheckpointTurn != "" {
		return
	}
	env.CheckpointTurn = ""
	if a.Checkpoints == nil {
		return
	}
	id := a.Checkpoints.BeginTurn(t.Session.ID, checkpointLabel(t))
	if id == "" {
		return
	}
	env.CheckpointTurn = id
	run.ckEnd = func(ctx context.Context) { a.Checkpoints.EndTurn(ctx, id) }
}

// goCheckpointEnd runs end in a new goroutine and counts it until it returns. A
// background child can call it while WaitCheckpointEnds waits, so it uses a counter and not
// a sync.WaitGroup: an Add from zero during a Wait can make a WaitGroup panic.
func (a *Agent) goCheckpointEnd(ctx context.Context, end func(context.Context)) {
	a.ckEndMu.Lock()
	a.ckEndRun++
	a.ckEndMu.Unlock()
	go func() {
		defer func() {
			a.ckEndMu.Lock()
			a.ckEndRun--
			if a.ckEndRun == 0 && a.ckEndIdle != nil {
				close(a.ckEndIdle)
				a.ckEndIdle = nil
			}
			a.ckEndMu.Unlock()
		}()
		end(ctx)
	}()
}

// WaitCheckpointEnds waits until the "after" snapshot of each returned turn ends, or until
// timeout. It returns false at the timeout. Call it before the process exits, else the
// last snapshot can stop half done. An end that starts during the wait also delays the
// return.
func (a *Agent) WaitCheckpointEnds(timeout time.Duration) bool {
	a.ckEndMu.Lock()
	if a.ckEndRun == 0 {
		a.ckEndMu.Unlock()
		return true
	}
	if a.ckEndIdle == nil {
		a.ckEndIdle = make(chan struct{})
	}
	idle := a.ckEndIdle
	a.ckEndMu.Unlock()
	return waitClosed(idle, timeout)
}

// checkpointLabel returns the label of the checkpoint turn of t: the owner words of the
// user text, or "subagent: " and the task text for a child.
func checkpointLabel(t Turn) string {
	if t.Session.Kind == KindSubagent {
		return "subagent: " + capRunes(oneLine(t.UserText), checkpointLabelMax)
	}
	return capRunes(oneLine(OwnerWords(t.UserText)), checkpointLabelMax)
}
