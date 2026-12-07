package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dnwandana/tether-agent/internal/ctxmgr"
	"github.com/dnwandana/tether-agent/internal/obs"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// View returns the model view of the session history, as the last turn sent it: the
// observed group messages are in the block of the last addressed user message (withObserved).
func (a *Agent) View(ctx context.Context, sessionID string) ([]provider.Message, error) {
	stored, err := a.viewStored(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	return plain(withObserved(stored, lastAddressed(stored))), nil
}

func plain(stored []sessions.StoredMessage) []provider.Message {
	out := make([]provider.Message, len(stored))
	for i, m := range stored {
		out[i] = m.Msg
	}
	return out
}

// viewStored returns the messages of the model view, with their stored ids. The latest
// compaction replaces the messages that it covers with one summary message, which has id 0.
// Meta.Observed is the only metadata that each message keeps. A tool call with no result
// gets a synthetic result with id 0.
func (a *Agent) viewStored(ctx context.Context, sessionID string) ([]sessions.StoredMessage, error) {
	msgs, err := a.Store.Messages(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("agent: read the history: %w", err)
	}
	return a.viewOf(ctx, sessionID, msgs, nil)
}

// viewOf is viewStored with the stored messages of the session that the caller read. A
// non-nil comps holds the latest compaction that the caller read, so viewOf does not read
// it again. A nil comps makes viewOf read the latest compaction.
func (a *Agent) viewOf(ctx context.Context, sessionID string, msgs []sessions.StoredMessage, comps *[]ctxmgr.Compaction) ([]sessions.StoredMessage, error) {
	if comps == nil {
		if a.compactionRead != nil {
			a.compactionRead()
		}
		read, err := ctxmgr.LatestCompaction(ctx, a.DB, sessionID)
		if err != nil {
			return nil, fmt.Errorf("agent: read the history: %w", err)
		}
		comps = &read
	}
	if len(*comps) == 0 {
		return repairToolCalls(msgs), nil
	}
	latest := (*comps)[len(*comps)-1]
	observed := map[int64]bool{}
	outside := map[int64][]string{}
	for _, m := range msgs {
		if m.Meta.Observed {
			observed[m.ID] = true
		}
		outside[m.ID] = m.Meta.Outside
	}
	view := ctxmgr.BuildStoredView(msgs, *comps)
	out := make([]sessions.StoredMessage, len(view))
	for i, v := range view {
		out[i] = sessions.StoredMessage{ID: v.ID, Msg: v.Msg, Meta: sessions.MessageMeta{Observed: observed[v.ID], Outside: outside[v.ID]}}
		if v.ID == 0 && strings.HasPrefix(v.Msg.Content, ctxmgr.SummaryPrefix) {
			out[i].Meta.Outside = ctxmgr.OutsideIn(msgs, latest.FromMessageID, latest.UptoMessageID)
		}
	}
	return repairToolCalls(out), nil
}

// compact runs the compactor before a model call. did is true when the session was
// compacted. When read is true, comps is the latest compaction of the session that the
// check read. A failure does not stop the turn. After a compaction, the sink gets a notice
// with the numbers when context.compact_notice is true. When automatic compaction stops,
// the sink gets a warning. After the third failure in a row, the sink tells the user. In a
// chat turn, the summary call sends the notices of the chain to sink.
func (a *Agent) compact(ctx context.Context, t Turn, prov provider.Provider, sink Sink, stored []sessions.StoredMessage, fixed int) (did bool, comps []ctxmgr.Compaction, read bool) {
	// A review run reads a copy of the parent view, so it does not compact.
	if a.Compactor == nil || !turnPolicyOf(&t, t.Session).compact {
		return false, nil, false
	}
	ctx = withNotices(ctx, liveNotices(t), sink)
	res, comps, err := a.Compactor.Maybe(ctx, t.Session, prov, a.servedWindow(prov), false, stored, fixed)
	did = res.Replaced > 0
	switch {
	case errors.Is(err, ctxmgr.ErrCompactionStopped):
		// context.compact_notice does not stop this warning. The comps of the check are valid.
		// A cap stop also wraps ErrCompactionStopped, so test it first.
		limit := a.Compactor.IneffectiveLimit()
		capStop := errors.Is(err, ctxmgr.ErrCompactionCapStopped)
		var text string
		switch {
		case capStop && limit == 1:
			text = NoteCompactionCapStoppedOne
		case capStop:
			text = fmt.Sprintf(NoteCompactionCapStopped, limit)
		case limit == 1:
			text = NoteCompactionStoppedOne
		default:
			text = fmt.Sprintf(NoteCompactionStopped, limit)
		}
		sink.Notice(text)
		return false, comps, true
	case errors.Is(err, ctxmgr.ErrCompactionFailed):
		sink.Notice("⚠️ " + err.Error())
	case err != nil:
		a.logger().Warn("agent: cannot check the compaction", "session", t.Session.ID, "err", err.Error())
	case did && a.config().Context.CompactNotice:
		sink.Notice(fmt.Sprintf(NoteCompacted, res.Replaced, obs.HumanTokens(res.TokensBefore), obs.HumanTokens(res.TokensAfter)))
	}
	// After an error, the read can be absent. After a compaction, the new row makes the
	// read old.
	if err != nil || did {
		return did, nil, false
	}
	return false, comps, true
}

// ErrNoCompactor is the error of CompactNow when the agent has no compactor.
var ErrNoCompactor = errors.New("agent: compaction is not configured")

// CompactNow compacts the session now, below the compaction trigger too (the /compact command). It
// returns what the compaction did. The result is the zero value and the error is nil when
// the session is too short to compact. A summary call that fails is an error.
func (a *Agent) CompactNow(ctx context.Context, s *sessions.Session) (ctxmgr.Result, error) {
	if a.Compactor == nil {
		return ctxmgr.Result{}, ErrNoCompactor
	}
	stored, err := a.Store.Messages(ctx, s.ID)
	if err != nil {
		return ctxmgr.Result{}, fmt.Errorf("agent: read the history: %w", err)
	}
	view, err := a.viewOf(ctx, s.ID, stored, nil)
	if err != nil {
		return ctxmgr.Result{}, err
	}
	cfg := a.Compactor.Cfg
	if _, _, ok := ctxmgr.SelectRange(plain(view), cfg.ProtectFirstN, cfg.ProtectLastN); !ok {
		return ctxmgr.Result{}, nil
	}
	// The shape that the last turn of the session remembered gives the size of the system
	// prompt and the tools. With no shape, for example after a restart, fixed is 0.
	fixed := 0
	if sh := a.Reviews.shape(s.ID); sh.haveShape {
		fixed = ctxmgr.EstimateFixed(sh.system, sh.schemas)
	}
	prov := a.ProviderFor(s)
	res, _, err := a.Compactor.Maybe(ctx, s, prov, a.servedWindow(prov), true, stored, fixed)
	if err != nil {
		return ctxmgr.Result{}, err
	}
	if res.Replaced == 0 {
		// Maybe logs the cause of a failed summary call and returns no error for it.
		return ctxmgr.Result{}, errors.New("agent: the compaction did not complete. The log has the cause")
	}
	return res, nil
}
