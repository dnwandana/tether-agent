package agent

import (
	"context"
	"sync"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// turnPolicy holds the yes or no choices that depend on the kind of the turn. turnPolicyOf
// computes them once, so no phase repeats the kind checks.
type turnPolicy struct {
	// review is true for a review run.
	review bool
	// startReviews is true when the turn can start a background review. A review can write
	// the owner memory and the skills, so a member turn and a read-only turn start none.
	startReviews bool
	// rememberShape is true when the turn saves its prompt and schemas for a later review.
	rememberShape bool
	// chatCard is true when the turn sends the change card of a chat turn.
	chatCard bool
	// rollbackNote is true when the turn reads the note of a /rollback restore.
	rollbackNote bool
	// compact is true when the turn can compact the history.
	compact bool
	// checkpoint is true when the turn takes file checkpoints.
	checkpoint bool
}

// turnPolicyOf returns the policy of the turn t in the session sess.
func turnPolicyOf(t *Turn, sess *sessions.Session) turnPolicy {
	review := t.review != nil
	return turnPolicy{
		review:        review,
		startReviews:  !review && !t.Member && t.Mode != security.ModeReadOnly && !noReviews(sess.Kind),
		rememberShape: !review && !noReviews(sess.Kind),
		chatCard:      !review && sess.Kind == "chat",
		rollbackNote:  !review,
		compact:       !review,
		checkpoint:    !review,
	}
}

// quietSink holds the notices of a turn that continues work after a limit. Each other method
// goes to the wrapped sink at once.
type quietSink struct {
	Sink
	mu   sync.Mutex
	open bool
	held []string
}

// Notice keeps the text until release.
func (q *quietSink) Notice(s string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.open {
		q.held = append(q.held, s)
		return
	}
	q.Sink.Notice(s)
}

// release sends the held notices in order. A later notice goes out at once.
func (q *quietSink) release() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.open = true
	for _, s := range q.held {
		q.Sink.Notice(s)
	}
	q.held = nil
}

// turnSetup sets the config values, the sink, and the env of the turn. It empties the outside
// set, the edit list, and the turn tools of the env.
func (a *Agent) turnSetup(_ context.Context, run *turnRun) {
	t := run.t
	run.policy = turnPolicyOf(&t, t.Session)
	run.cfg = a.config()
	run.maxTurns = t.MaxTurns
	if run.maxTurns <= 0 {
		run.maxTurns = run.cfg.Agent.MaxTurns
	}
	if run.maxTurns <= 0 {
		run.maxTurns = config.Default().Agent.MaxTurns
	}
	run.live = liveNotices(t)
	run.sink = t.Sink
	if run.sink == nil {
		run.sink = nopSink{}
	} else if t.Limit {
		// streamStarted sets the wrapped sink back before the first tool call, because the
		// wrapper hides the optional methods of the sink.
		run.sink = &quietSink{Sink: t.Sink}
	}
	env := a.turnEnv(t)
	// Only a sink that shows a tail gets the output of a running terminal call, and only a sink
	// that shows the time gets the time of a tool call. The env of the caller can come from an
	// earlier turn, so a sink with no such method clears the field.
	env.Tail = nil
	if ts, ok := t.Sink.(TailSink); ok {
		env.Tail = sinkTail{ts}
	}
	env.ToolTime = nil
	if ts, ok := t.Sink.(TimeSink); ok {
		env.ToolTime = ts.ToolTime
	}
	tools.ResetTurn(env)
	run.env = env
}

// turnTools sets the provider, the tool schemas, the tool names of the turn, and the system
// prompt.
func (a *Agent) turnTools(ctx context.Context, run *turnRun) {
	t, env := run.t, run.env
	run.prov = a.ProviderFor(t.Session)
	visible, schemas := a.visible(t)
	deny := ""
	visible, schemas, deny = t.review.tools(visible, schemas, deny)
	// A member turn of a shared session keeps the channel schemas. The dispatch, the
	// execute_code RPC, and the children see only the member tools.
	turnSets, turnVisible := t.Toolsets, visible
	if !run.policy.review && t.Member && t.Shared {
		turnSets, turnVisible = t.MemberTools, map[string]bool{}
		if a.Tools != nil {
			turnVisible, _ = a.Tools.Visible(t.MemberTools, t.RemoveTools)
		}
		deny = memberDeny(turnVisible)
	}
	run.schemas, run.deny, run.turnVisible = schemas, deny, turnVisible
	// delegate_task gives the toolsets to the children, and execute_code reads the names.
	tools.SetTurnTools(env, turnSets, turnVisible)
	run.channel = env.Channel
	if run.channel == "" {
		run.channel = t.Session.Source
	}
	run.system, run.frozenAt = a.turnSystem(ctx, t, run.channel)
	if run.policy.rememberShape {
		a.Reviews.remember(t.Session.ID, run.system, schemas, env, t.Notify, t.Card, t.Mode)
	}
}

// toolBatch runs the tool calls of one round, builds the tool rows, and saves them. It returns
// done true when the turn ends after the round.
func (a *Agent) toolBatch(ctx context.Context, run *turnRun, round int, out provider.Result) (done bool, err error) {
	t, res, env, sink, ts := run.t, run.res, run.env, run.sink, run.ts
	sink.Boundary()
	before := tools.Outside(env).Sources
	roundCtx := t.review.gate(ctx)
	results, durs := a.runRoundTimed(roundCtx, out.ToolCalls, env, run.turnVisible, sink, run.deny)
	t.review.observe(out.ToolCalls, results)
	if !run.policy.review {
		for i, c := range out.ToolCalls {
			if h, ok := heldOf(c, results[i]); ok {
				run.heldCalls = append(run.heldCalls, h)
			}
		}
	}
	res.ToolRounds = round
	for _, c := range out.ToolCalls {
		res.usedMemory = res.usedMemory || memoryUse(c)
		res.usedSkills = res.usedSkills || c.Name == "skill_manage"
	}
	stop := false
	contents := make([]string, len(results))
	if a.BeforeToolText != nil {
		a.BeforeToolText()
	}
	for i, c := range out.ToolCalls {
		if run.failures.Observe(a.failureKind(c, run.turnVisible)) {
			stop = true
		}
		contents[i] = a.toolText(a.handleTool(c, env), env.RunRootSession(), results[i])
	}
	// The steer goes into the last result before the save, so no update is necessary.
	// After a cancel, the text goes back into the queue, so the turn returns it as
	// undelivered. In the last round, the steer stays in the queue, so the summary call
	// does not read it, and the turn returns it in PendingSteer.
	if round < run.maxTurns {
		if g, seq := t.Steer.DrainSeq(); g != "" {
			if ctx.Err() == nil {
				contents[len(contents)-1] += SteerMarker + g
				if t.OnSteerRead != nil {
					t.OnSteerRead(seq)
				}
			} else {
				t.Steer.restash(g, seq)
			}
		}
	}
	flags := roundOutside(out.ToolCalls, results, before, tools.Outside(env).Sources)
	// A stop during the round cuts the calls, so their flags and times are not complete.
	interrupted := ctx.Err() != nil
	for i, c := range out.ToolCalls {
		m := provider.Message{Role: provider.RoleTool, Content: contents[i], ToolCallID: c.ID, ToolName: c.Name}
		if _, err := a.save(run.dbCtx, ts, m, toolRowMeta(c.Name, results[i], durs[i], interrupted, flags[i])); err != nil {
			return true, err
		}
		// The page shows the same text as the saved row.
		if d, ok := sink.(ToolDetailSink); ok {
			d.ToolResult(c.ID, contents[i], results[i].IsError, durs[i])
		}
	}
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	if stop {
		res.Final = run.lastText
		return true, run.failures.Err()
	}
	return false, nil
}
