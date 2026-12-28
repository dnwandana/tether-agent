package gateway

import (
	"context"
	"fmt"
	"strings"

	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/obs"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// goOnText ends each notice of a pause that the owner can resume or clear.
const goOnText = " Use /goal resume to keep going, or /goal clear to stop."

// StopButtons returns the buttons of a notice that stops the goal loop. Each action is a
// typed command, so a tap runs it through Gateway.Submit.
func StopButtons() [][]Button {
	return [][]Button{{{Text: "Resume", Data: "/goal resume"}, {Text: "Clear", Data: "/goal clear"}}}
}

// goalLimitKeyboard returns the buttons of the notice of a goal that waits for a limit.
func goalLimitKeyboard() [][]Button {
	return [][]Button{{{Text: "❌ Cancel", Data: "/goal pause"}}, {{Text: "▶ Try now", Data: "/goal unwait"}}}
}

// FormatNotice returns the reply of a goal notice. The texts come from Hermes. The judge
// failure texts name goals.judge_provider, because the Hermes config path does not exist
// here. The limit texts come from limitwait. Each user or model string goes through
// EscapeMarkdown. An unknown kind gives an empty Reply.
func FormatNotice(n goals.Notice) Reply {
	reason := EscapeMarkdown(n.Reason)
	var text string
	switch n.Kind {
	case goals.NoticeDone:
		text = "✓ Goal achieved: " + reason
	case goals.NoticeBlocked:
		text = "🚫 Goal judged unachievable — paused: " + reason + " Re-scope with /goal set, or override with /goal resume."
	case goals.NoticeBudget:
		text = fmt.Sprintf("⏸ Goal paused — %d/%d turns used.", n.Used, n.Max) + goOnText
	case goals.NoticeBudgetGate:
		text = fmt.Sprintf("⏸ Goal paused — %d/%d turns used (a quality gate is still failing).", n.Used, n.Max) + goOnText
	case goals.NoticeParseFail:
		text = fmt.Sprintf("⏸ Goal paused — the judge reply could not be parsed %d times. Check the model of goals.judge_provider, then /goal resume.", n.Count)
	case goals.NoticeTransportFail:
		text = fmt.Sprintf("⏸ Goal paused — the judge call failed %d times. Check goals.judge_provider and its key, then /goal resume.", n.Count)
	case goals.NoticeParkedJudge:
		text = "⏳ Goal parked (judge) — waiting on " + EscapeMarkdown(n.Target) + ": " + reason
	case goals.NoticeStillParked:
		text = "⏳ Goal parked — waiting on " + EscapeMarkdown(n.Target) + ": " + reason
	case goals.NoticeGateFailed:
		text = fmt.Sprintf("✗ Quality gate failed (%d/%d turns, attempt %d/%d): $ ", n.Used, n.Max, n.Attempt, n.MaxRetries) + EscapeMarkdown(n.Command)
	case goals.NoticeGateExhausted:
		text = fmt.Sprintf("⏸ Goal paused — quality gate still failing after %d retries: $ ", n.MaxRetries) + EscapeMarkdown(n.Command) +
			fmt.Sprintf(" (exit %d). Fix it manually or /goal gate remove <N>, then /goal resume.", n.ExitCode)
	case goals.NoticeGateRefused:
		text = "⏸ Goal paused — a quality gate cannot run: $ " + EscapeMarkdown(n.Command) + ". " + reason +
			" Remove it with /goal gate remove <N>, then /goal resume."
	case goals.NoticeTurnFailed:
		text = "⏸ Goal paused — the last turn failed: " + EscapeMarkdown(n.Err) + "." + goOnText
	case goals.NoticeRestartPause:
		text = "⏸ Goal paused — the gateway was down for " + obs.FormatMinutes(n.Down) + "." + goOnText
	case goals.NoticeLoopPause:
		text = "⏸ Goal paused — " + reason + "." + goOnText
	// The limit texts hold an entry name in a code span, so they get no escape.
	case goals.NoticeParkedLimit:
		return Reply{Text: limitwait.GoalText(n.Limit), Buttons: goalLimitKeyboard()}
	case goals.NoticeLimitPause:
		text = limitwait.EndText(n.Limit)
	case goals.NoticeNoCredit:
		text = limitwait.NoCreditText(n.Limit.Entry)
	default:
		return Reply{}
	}
	rep := Reply{Text: text}
	if n.StopButtons {
		rep.Buttons = StopButtons()
	}
	return rep
}

// sendGoalNotice sends a goal notice to the owner of key with sendReplyNotice. A group gets
// the short text of an error, because each member can read it.
func (g *Gateway) sendGoalNotice(ctx context.Context, key string, sess *sessions.Session, r Renderer, n goals.Notice) {
	if groupKey(key) {
		n = n.ForGroup()
	}
	g.sendReplyNotice(ctx, key, sess, r, FormatNotice(n))
}

// sendReplyNotice sends rep to the owner of key. A ReplyRenderer r shows it in the turn
// with its buttons. Else Deps.SendNotice sends it with the buttons. Else r shows the text,
// or with no turn the channel of sess gets the text only, because Channel.Send puts the raw
// data into a button. An empty text sends nothing.
func (g *Gateway) sendReplyNotice(ctx context.Context, key string, sess *sessions.Session, r Renderer, rep Reply) {
	if rep.Text == "" {
		return
	}
	if rr, ok := r.(ReplyRenderer); ok {
		rr.AckReply(rep)
		return
	}
	log := g.Deps.logger()
	if g.Deps.SendNotice != nil {
		if err := g.Deps.SendNotice(ctx, key, sess, rep); err != nil {
			log.Warn("cannot send the notice", "key", key, "err", err.Error())
		}
		return
	}
	text := textWithHint(rep)
	if r != nil {
		// The CLI renderer is one of these. It has no buttons.
		r.Ack(text)
		return
	}
	if sess == nil {
		log.Warn("cannot send the notice: no session", "key", key)
		return
	}
	ch := g.Channels[sess.Source]
	if ch == nil {
		log.Warn("cannot send the notice: no channel for the source", "key", key, "source", sess.Source)
		return
	}
	to := Target{Source: sess.Source, ChatID: sess.ChatID, ThreadID: sess.ThreadID}
	if err := ch.Send(ctx, to, Outbound{Text: text}); err != nil {
		log.Warn("cannot send the notice", "key", key, "err", err.Error())
	}
}

// textWithHint returns the text of rep for a path that shows no buttons. The other notices
// name their commands, but a limit notice does not, so it gets one more line.
func textWithHint(rep Reply) string {
	for _, row := range rep.Buttons {
		for _, b := range row {
			if strings.HasPrefix(b.Data, "/wait ") || b.Data == "/goal unwait" {
				return rep.Text + "\n" + limitwait.HintCommands
			}
		}
	}
	return rep.Text
}
