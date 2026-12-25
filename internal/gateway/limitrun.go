package gateway

import (
	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// limitRun marks a continuation, which is a turn that the gateway starts after a usage limit.
type limitRun struct {
	// waitID and stamp name the wait row. A waitID of 0 is a wait with no row, for example
	// the wake of a goal.
	waitID int64
	stamp  string
	// byOwner is true after "Try now".
	byOwner bool
	// line shows before the first text of the answer. It can be "".
	line string
	// outside holds the outside facts of the turn that stopped.
	outside tools.OutsideFacts
}

// limitTry reports whether the continuation p got no model output, because the limit is
// still active or the provider does not answer.
func limitTry(p *pendingTurn, res agent.TurnResult, err error) bool {
	if p.limit == nil || err == nil || res.Streamed {
		return false
	}
	if _, ok := provider.LimitOf(err); ok {
		return true
	}
	switch provider.ErrorClass(err) {
	case provider.ClassRetry, provider.ClassBusy, provider.ClassTimeout:
		return true
	}
	return false
}
