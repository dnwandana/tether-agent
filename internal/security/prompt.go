package security

import (
	"context"
	"errors"
)

// PromptAnswer is the end of one approval prompt.
type PromptAnswer int

const (
	// PromptAllowed means that the owner let the call run.
	PromptAllowed PromptAnswer = iota
	// PromptDenied means that the owner denied the call, or that the prompt failed.
	PromptDenied
	// PromptTimedOut means that the owner did not answer in time.
	PromptTimedOut
)

// PromptWait gets the start and the end of each approval prompt of a request. The execute_code
// server pauses the script clock with it. A nil function is not called.
type PromptWait struct {
	Start func()
	End   func(answer PromptAnswer)
}

type promptWaitKey struct{}

type noPromptKey struct{}

// WithPromptWait returns ctx with w. Gate.prompt calls w.Start before it asks and w.End with
// the answer after the wait.
func WithPromptWait(ctx context.Context, w PromptWait) context.Context {
	return context.WithValue(ctx, promptWaitKey{}, w)
}

// WithNoPrompt returns ctx with text. The gate denies each request of ctx that would ask the
// owner, with text as the reason and with no prompt.
func WithNoPrompt(ctx context.Context, text string) context.Context {
	return context.WithValue(ctx, noPromptKey{}, text)
}

// noPromptText returns the text of WithNoPrompt, and false when ctx has none.
func noPromptText(ctx context.Context) (string, bool) {
	text, ok := ctx.Value(noPromptKey{}).(string)
	return text, ok
}

// sourceScriptDenied is the source of a request that WithNoPrompt denied.
const sourceScriptDenied = "script-denied"

// promptAnswer maps the result of Gate.prompt to a PromptAnswer. It gives the final decision
// of the gate, not only the answer of the owner. "Send redacted" with no findings is a denial,
// and so is an Allow answer when the mode changed to read-only during the wait.
func (g *Gate) promptAnswer(ctx context.Context, req ApprovalRequest, scope Scope, err error) PromptAnswer {
	switch {
	case err == nil && (scope == ScopeOnce || scope == ScopeSession || scope == ScopeAlways ||
		scope == ScopeRedacted && len(req.Findings) > 0):
		// Each caller of Gate.prompt reads the mode again after an Allow answer.
		if ctx.Err() != nil || g.ModeOf(ctx, req.Scope) == ModeReadOnly {
			return PromptDenied
		}
		return PromptAllowed
	case scope == ScopeTimeout || errors.Is(err, context.DeadlineExceeded):
		return PromptTimedOut
	}
	return PromptDenied
}

// prompt calls p under the gate timeout. It also stops at the timeout when
// p does not obey its context.
func (g *Gate) prompt(ctx context.Context, req ApprovalRequest, p Prompter) (scope Scope, err error) {
	if w, _ := ctx.Value(promptWaitKey{}).(PromptWait); w.Start != nil || w.End != nil {
		if w.Start != nil {
			w.Start()
		}
		if w.End != nil {
			defer func() { w.End(g.promptAnswer(ctx, req, scope, err)) }()
		}
	}
	pctx, cancel := context.WithTimeout(ctx, g.timeout())
	defer cancel()
	type answer struct {
		scope Scope
		err   error
	}
	ch := make(chan answer, 1)
	go func() {
		s, err := p.PromptApproval(pctx, req)
		ch <- answer{s, err}
	}()
	select {
	case a := <-ch:
		if a.err != nil && pctx.Err() != nil {
			return ScopeTimeout, pctx.Err()
		}
		return a.scope, a.err
	case <-pctx.Done():
		return ScopeTimeout, pctx.Err()
	}
}

// askReason is the reason that askOwner ended. Each caller maps it to its own text for the model.
type askReason int

const (
	// askNoPrompter means that no prompter was present.
	askNoPrompter askReason = iota
	// askPreCheck means that askPolicy.preCheck decided.
	askPreCheck
	// askScriptDenied means that WithNoPrompt denied the request.
	askScriptDenied
	// askStopped means that ctx ended during the wait.
	askStopped
	// askTimeout means that the owner did not answer in time.
	askTimeout
	// askPromptError means that the prompter returned an error.
	askPromptError
	// askReadOnlyAfterWait means that the mode changed to read-only during the wait.
	askReadOnlyAfterWait
	// askOwnerDeny means that the owner denied the request, or gave no allowed answer.
	askOwnerDeny
	// askAllowed means that the owner let the request run.
	askAllowed
	// askChild means that a subagent in an auto chat asked. Such a request gets no card.
	askChild
)

// askOutcome is the result of askOwner. scope is the applied scope. err is set for
// askScriptDenied, askStopped, and askPromptError.
type askOutcome struct {
	scope  Scope
	reason askReason
	err    error
}

// askPolicy sets the rules of one askOwner call.
type askPolicy struct {
	// maxScope is the highest scope that the gate applies.
	maxScope Scope
	// redacted allows the answer ScopeRedacted.
	redacted bool
	// preCheck can decide before the prompt. It writes its own log row.
	preCheck func() (Scope, bool)
	// saveAlways saves an Always answer. A nil function saves nothing.
	saveAlways func() error
}

// scopeRank orders the scopes that the owner can allow.
func scopeRank(s Scope) int {
	switch s {
	case ScopeOnce:
		return 1
	case ScopeSession:
		return 2
	case ScopeAlways:
		return 3
	}
	return 0
}

// askOwner puts the question to the owner and applies the answer. It writes the log rows and
// holds no text for the model.
func (g *Gate) askOwner(ctx context.Context, req ApprovalRequest, p Prompter, ask askPolicy) askOutcome {
	if p == nil {
		g.record(ctx, req, DecisionBlocked, sourceNoPrompter, "")
		return askOutcome{scope: ScopeDeny, reason: askNoPrompter}
	}
	if ask.preCheck != nil {
		if scope, ok := ask.preCheck(); ok {
			return askOutcome{scope: scope, reason: askPreCheck}
		}
	}
	// A subagent in an auto chat never sends a card. Read the mode at this moment, because the
	// owner can change it during the run of the child.
	if childRequest(req) && !req.Member && g.Mode != "off" && g.ModeOf(ctx, req.Scope) == ModeAuto {
		g.record(ctx, req, DecisionBlocked, sourceChild, "")
		return askOutcome{scope: ScopeDeny, reason: askChild}
	}
	if text, ok := noPromptText(ctx); ok {
		g.record(ctx, req, DecisionDenied, sourceScriptDenied, "")
		return askOutcome{scope: ScopeDeny, reason: askScriptDenied, err: blocked("%s", text)}
	}
	scope, err := g.prompt(ctx, req, p)
	switch {
	case ctx.Err() != nil:
		g.record(ctx, req, DecisionDenied, sourceStopped, "")
		return askOutcome{scope: ScopeDeny, reason: askStopped, err: ctx.Err()}
	case scope == ScopeTimeout || errors.Is(err, context.DeadlineExceeded):
		g.record(ctx, req, DecisionDenied, sourceTimeout, "")
		return askOutcome{scope: ScopeDeny, reason: askTimeout}
	case err != nil:
		g.record(ctx, req, DecisionDenied, sourcePromptError, "")
		return askOutcome{scope: ScopeDeny, reason: askPromptError, err: err}
	}
	if scopeRank(scope) > 0 || scope == ScopeRedacted && ask.redacted {
		// The owner can change the mode while the prompt waits. Read it again before the
		// command runs and before the gate saves a grant.
		if g.ModeOf(ctx, req.Scope) == ModeReadOnly {
			g.record(ctx, req, DecisionBlocked, sourceModeReadOnly, "")
			return askOutcome{scope: ScopeDeny, reason: askReadOnlyAfterWait}
		}
	}
	if ask.redacted && scope == ScopeRedacted && len(req.Findings) == 0 {
		scope = ScopeDeny
	}
	if scope == ScopeRedacted && ask.redacted {
		g.record(ctx, req, DecisionAllowed, sourceOwner, string(ScopeRedacted))
		return askOutcome{scope: ScopeRedacted, reason: askAllowed}
	}
	if scopeRank(scope) == 0 {
		g.record(ctx, req, DecisionDenied, sourceOwner, "")
		return askOutcome{scope: ScopeDeny, reason: askOwnerDeny}
	}
	applied := scope
	if scopeRank(applied) > scopeRank(ask.maxScope) {
		applied = ask.maxScope
	}
	if req.NoSession {
		applied = ScopeOnce
	}
	if applied == ScopeSession || applied == ScopeAlways {
		g.approveSession(sessionOf(req), sessionKey(req))
	}
	if applied == ScopeAlways {
		applied = ScopeSession
		if ask.saveAlways != nil && !req.NoAlways {
			if err := ask.saveAlways(); err != nil {
				g.logf("approval: cannot save the Always answer, so it holds for this session only",
					"pattern", req.PatternID, "err", err)
			} else {
				applied = ScopeAlways
			}
		}
	}
	g.record(ctx, req, DecisionAllowed, sourceOwner, string(applied))
	return askOutcome{scope: applied, reason: askAllowed}
}
