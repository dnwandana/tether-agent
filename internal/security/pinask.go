package security

import (
	"context"
	"errors"
)

// ErrNoPrompter tells that no user can answer a pin question in this run.
var ErrNoPrompter = errors.New("no prompter")

// ErrChildCannotAsk tells that a subagent in an auto chat asked a pin question. Such a
// request gets no card.
var ErrChildCannotAsk = errors.New("a subagent cannot ask the owner")

// The tools and the rules of the pin rows and the handle rows of approval_log.
const (
	toolSecretPin    = "exec_secret_pin"
	toolSecretHandle = "exec_secret_handle"
)

// AskPin asks the owner to allow one program for a bound secret (req.PinName), or to allow the
// printed credentials of req.HandleNames after the run read outside content. The answers are
// allow and deny. The request is tap-only: no typed approve answers it. It writes one log row for
// each target of a pin request. It never reads or writes a grant.
func (g *Gate) AskPin(ctx context.Context, req ApprovalRequest, p Prompter) (bool, error) {
	if req.PinName != "" {
		req.Tool, req.PatternID = toolSecretPin, toolSecretPin
		req.Description = "a bound secret for a program with no pin"
	} else {
		req.Tool, req.PatternID = toolSecretHandle, toolSecretHandle
		req.Description = "a printed credential after outside content"
	}
	req.NoAlways, req.NoSession, req.TapOnly = true, true, true
	out := g.askOwner(ctx, req, p, askPolicy{maxScope: ScopeOnce, preCheck: func() (Scope, bool) {
		if !req.Member {
			return ScopeDeny, false
		}
		g.record(ctx, req, DecisionBlocked, sourceMember, "")
		return ScopeDeny, true
	}})
	switch out.reason {
	case askNoPrompter:
		return false, ErrNoPrompter
	case askChild:
		return false, ErrChildCannotAsk
	case askScriptDenied, askStopped:
		return false, out.err
	case askAllowed:
		return true, nil
	}
	return false, nil
}

// RecordDecision writes one row of approval_log for a decision that the gate did not make.
func (g *Gate) RecordDecision(ctx context.Context, req ApprovalRequest, decision, source, answer string) {
	g.record(ctx, req, decision, source, answer)
}
