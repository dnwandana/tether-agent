package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dnwandana/tether-agent/internal/ctxmgr"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// turnRound runs one round of the turn. It returns done true when the turn ends, with the
// error that RunTurn returns.
func (a *Agent) turnRound(ctx context.Context, run *turnRun, round int) (done bool, err error) {
	t, sink, ts := run.t, run.sink, run.ts
	// The pass after the last round makes the summary call.
	summary := round == run.maxTurns+1
	if err := ctx.Err(); err != nil {
		return true, err
	}
	if summary {
		sink.Notice(fmt.Sprintf(NoteLimitNotice, run.maxTurns))
		a.logger().Info("agent: the turn used all tool rounds, so the model writes a summary", "session", ts.sessionID, "rounds", run.maxTurns)
	}
	if a.beforeCall != nil {
		a.beforeCall(round)
	}
	// The summary pass leaves the steer in the queue, so the gateway runs it as the
	// next turn.
	if !summary {
		a.steerStored(run.dbCtx, t.Steer, ts, t.OnSteerRead)
	}
	req, err := a.roundRequest(ctx, run, round, summary)
	if err != nil {
		return true, err
	}
	run.lastReq = req
	if summary {
		return true, a.summaryPass(ctx, run, req)
	}
	return a.modelRound(ctx, run, round, req)
}

// roundRequest reads the stored messages, compacts the session when necessary, and builds the
// request of the round.
func (a *Agent) roundRequest(ctx context.Context, run *turnRun, round int, summary bool) (provider.Request, error) {
	t, ts := run.t, run.ts
	// Round 1 reads all stored messages. Each later round reads only the new messages,
	// after the steer update. One list serves the compaction check and the request. A
	// compaction does not change the stored messages.
	var err error
	if round == 1 {
		err = run.hist.load(run.dbCtx)
	} else {
		err = run.hist.refresh(run.dbCtx)
	}
	if err != nil {
		return provider.Request{}, fmt.Errorf("agent: read the history: %w", err)
	}
	stored := run.hist.rows()
	// A turn with Force also gives it to the compaction before its first model call. Else the
	// summary call fails in a skip.
	compactCtx := ctx
	if t.Force && round == 1 {
		compactCtx = ctxmgr.WithForcedCall(ctx)
	}
	did, comps, read := a.compact(compactCtx, t, run.prov, run.sink, stored, ctxmgr.EstimateFixed(run.system, run.schemas))
	if did && t.System == "" {
		// The compaction count is part of the prompt key, so the prompt is rebuilt.
		run.system, _ = a.turnSystem(ctx, t, run.channel)
		if run.policy.rememberShape {
			a.Reviews.remember(t.Session.ID, run.system, run.schemas, run.env, t.Notify, t.Card, t.Mode)
		}
	}
	// The check read the compaction in use in this round. No other writer adds a
	// compaction row to the session during the turn, so the request uses that read.
	// Compactor.DB and Agent.DB are the same handle.
	var known *[]ctxmgr.Compaction
	if read {
		known = &comps
	}
	msgs, err := a.requestMessages(run.dbCtx, ts, stored, known)
	if err != nil {
		return provider.Request{}, err
	}
	req := provider.Request{System: run.system, Messages: msgs, Tools: run.schemas,
		CacheKey: run.cacheKey, Effort: t.Session.Effort, StartAt: ts.served, Force: t.Force && round == 1,
		SystemStable: systemStable(run.system), CacheTTL: a.roundCacheTTL(t.Session, round)}
	if summary {
		// The nudge goes only into the request. It is never saved.
		req.Messages = append(req.Messages, provider.Message{Role: provider.RoleUser, Content: NoteSummaryRequest})
	}
	return req, nil
}

// summaryPass makes the summary call after the last tool round. It always ends the turn. It
// returns the error that RunTurn returns.
func (a *Agent) summaryPass(ctx context.Context, run *turnRun, req provider.Request) error {
	t, res, ts, dbCtx := run.t, run.res, run.ts, run.dbCtx
	// The pass saves at most one row, and that row has the usage of all attempts.
	// The usage report reads only the stored assistant rows, so it does not count an
	// attempt that has no row.
	out, usage, cerr := a.callSummary(ctx, run.prov, req, run.sink, run.live)
	addUsage(&res.Usage, usage, false)
	out.Usage = usage
	meta := a.Meta(run.prov, out)
	// Each row of the summary pass ends a turn that used all its tool rounds.
	meta.FinishReason = sessions.FinishRoundLimit
	switch {
	case cerr != nil:
		// The rule of a failed round: only the text is saved.
		if out.Text != "" {
			res.Final = out.Text
			if _, err := a.save(dbCtx, ts, provider.Message{Role: provider.RoleAssistant, Content: out.Text}, meta); err != nil {
				a.logger().Error("agent: cannot save the partial answer", "session", ts.sessionID, "err", err.Error())
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		res.HitLimit = true
		return fmt.Errorf("agent: the model call to %s failed: %w", meta.Provider, cerr)
	case strings.TrimSpace(out.Text) == "":
		a.logger().Warn("agent: the summary at the round limit was empty two times, so the turn ends with a fixed text", "session", ts.sessionID)
		// The empty row keeps the usage. It has no text, no tool calls, and no reasoning.
		if _, err := a.save(dbCtx, ts, provider.Message{Role: provider.RoleAssistant, Content: ""}, meta); err != nil {
			return err
		}
		note := NoteNoSummary
		if t.Session.Kind == "cron" {
			note = NoteNoSummaryCron
		}
		res.Final = fmt.Sprintf(note, run.maxTurns)
		res.HitLimit, res.NoSummary = true, true
		return nil
	}
	// The tool calls and the reasoning of the summary answer are discarded. A tool
	// call with no result, or a replayed reasoning item, breaks the next request.
	if _, err := a.save(dbCtx, ts, provider.Message{Role: provider.RoleAssistant, Content: out.Text}, meta); err != nil {
		return err
	}
	res.Final, res.HitLimit = out.Text, true
	return nil
}

// streamStarted records the first good stream event of the turn, runs Turn.OnStream, and then
// sends the notices that a quietSink holds. Only the first call does this.
func (run *turnRun) streamStarted() {
	if run.res.Streamed {
		return
	}
	run.res.Streamed = true
	if run.t.OnStream != nil {
		run.t.OnStream()
	}
	if q, ok := run.sink.(*quietSink); ok {
		q.release()
		run.sink = q.Sink
	}
}

// callAgain reports whether the round makes its call one more time: the stream of the first
// call ended with an error of a known class before a good event, and another entry is free.
func callAgain(ctx context.Context, prov provider.Provider, w *streamWatch, err error) bool {
	if ctx.Err() != nil || !w.opened || w.good {
		return false
	}
	ce, ok := errors.AsType[*provider.ClassedError](err)
	if !ok || ce.Class == provider.ClassStop {
		return false
	}
	chain, ok := prov.(*provider.Chain)
	return ok && chain.HasFree()
}

// modelRound makes the model call of a round, saves the answer, and runs the tool calls of the
// answer. It returns done true when the turn ends.
func (a *Agent) modelRound(ctx context.Context, run *turnRun, round int, req provider.Request) (done bool, err error) {
	res, ts, dbCtx := run.res, run.ts, run.dbCtx
	w := streamWatch{onGood: run.streamStarted}
	out, cerr := a.callModel(ctx, run.prov, req, run.sink, run.live, &w)
	addUsage(&res.Usage, out.Usage, round == 1)
	if callAgain(ctx, run.prov, &w, cerr) {
		// The first call sent no good event, so the sink and the store have nothing of it.
		first := cerr
		w = streamWatch{onGood: run.streamStarted}
		out, cerr = a.callModel(ctx, run.prov, req, run.sink, run.live, &w)
		addUsage(&res.Usage, out.Usage, round == 1)
		if cerr != nil {
			// The join keeps both entries in the limit of the turn.
			cerr = errors.Join(first, cerr)
		}
	}
	meta := a.Meta(run.prov, out)
	if cerr != nil {
		// A tool call of a failed stream has no result, so only the text is saved.
		if out.Text != "" {
			res.Final = out.Text
			if _, err := a.save(dbCtx, ts, provider.Message{Role: provider.RoleAssistant, Content: out.Text}, meta); err != nil {
				a.logger().Error("agent: cannot save the partial answer", "session", ts.sessionID, "err", err.Error())
			}
		}
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		return true, fmt.Errorf("agent: the model call to %s failed: %w", meta.Provider, cerr)
	}
	ts.served = out.Provider
	answer := provider.Message{Role: provider.RoleAssistant, Content: out.Text, ToolCalls: out.ToolCalls, Reasoning: out.Reasoning}
	if _, err := a.save(dbCtx, ts, answer, meta); err != nil {
		return true, err
	}
	if out.Text != "" {
		run.lastText = out.Text
	}
	if len(out.ToolCalls) == 0 {
		res.Final = out.Text
		return true, nil
	}
	return a.toolBatch(ctx, run, round, out)
}
