package limitwait

import "time"

// Info holds the facts that the texts of a wait show.
type Info struct {
	// Entry is the name of the provider entry with the limit.
	Entry string
	// Busy marks a limit of a busy provider. FreeModel marks a limit that a change to another
	// model of the same entry ends.
	Busy, FreeModel bool
	// ResetAt is the reset time of the limit, where zero means not known. Next is the next
	// start, End is the end of a wait with no known reset, and Now is the current time.
	ResetAt, Next, End, Now time.Time
}

const (
	// LineAvailable shows at the start of a continuation.
	LineAvailable = "▶ The quota is available again. I continue the task."
	// TextCancelled shows when the owner cancels a wait.
	TextCancelled = "⏹ **The wait is cancelled**\nThe finished steps stay in the chat. Send a message to continue."
	// TextCrash shows when the gateway restarted during each continuation of a task.
	TextCrash = "⏸ **A paused task stopped 3 times**\nThe gateway restarted each time that I continued it."
	// TextMemberTurn shows to a person who is not the owner when the model has a limit.
	TextMemberTurn = "The model is not available now. Ask the owner."
	// TextWaitEnded shows for a button or a command of a wait that is gone.
	TextWaitEnded = "This wait ended."
	// TextNothingWaits shows for /wait when the chat has no wait.
	TextNothingWaits = "Nothing waits for a limit."
	// TextOwnerChanged shows when the person who started the task is not the owner now.
	TextOwnerChanged = "The wait ended, because the owner of this chat changed."
	// TextOff shows when the config turns the continuation off during a wait.
	TextOff = "The automatic continuation after a limit is off, so the wait ended. Send \"continue\" to continue the task."
	// TextTryNow shows when the owner asks for a try before the planned time.
	TextTryNow = "▶ I try now."
	// TextChatClosed shows when `tether chat` exits during a wait.
	TextChatClosed = "The wait ended because the chat closed. The finished steps stay in the session."
	// HintCLI shows below the card of a chat wait in `tether chat`.
	HintCLI = "Keep this chat open. " + HintCommands
	// HintCLIGoal shows below the card of a goal wait in `tether chat`.
	HintCLIGoal = "Keep this chat open. /goal pause stops the wait. /goal unwait tries again."
	// HintCommands shows below a card on a channel with no buttons.
	HintCommands = "/wait cancel stops the wait. /wait now tries again."
)

// CardText returns the card that shows when a chat wait starts.
func CardText(i Info) string {
	var text string
	switch {
	case !i.ResetAt.IsZero():
		text = "⏸ **Paused: the quota of " + code(i.Entry) + " is used up**\nI continue this task at " + i.at(i.Next) + "."
	case i.Busy:
		text = "⏸ **Paused: " + code(i.Entry) + " refuses more calls now**\nI try again at " + i.longer()
	default:
		text = "⏸ **Paused: the quota of " + code(i.Entry) + " is used up**\nThe reset time is not known. I try again at " + i.longer()
	}
	if i.FreeModel {
		text += "\nSwitch to an OpenCode Go model with /model to continue now."
	}
	return text
}

// StillText returns the text that shows when a try of the owner gets the limit again.
func StillText(i Info) string {
	// A busy limit uses up no quota.
	if i.ResetAt.IsZero() && i.Busy {
		return CardText(i)
	}
	return "⏸ **Paused: the quota of " + code(i.Entry) + " is still used up**\nI continue this task at " + i.at(i.Next) + "."
}

// EndText returns the text that shows when no wait starts, because the known reset is too far
// away or the tries with no known reset reached their end.
func EndText(i Info) string {
	if !i.ResetAt.IsZero() {
		return "⚠️ **The quota of " + code(i.Entry) + " is used up**\nIt resets at " + i.at(i.ResetAt) +
			". That is too far away, so I do not continue by myself. Change the model with /model, or send \"continue\" after the reset."
	}
	return "⚠️ **The quota of " + code(i.Entry) + " is still used up**\nI tried for 24 hours, so I stop here. Send \"continue\" to try again."
}

// StoppedText returns the text that shows when a task reached the limit of continuations.
func StoppedText(i Info) string {
	text := "⏸ **The quota of " + code(i.Entry) + " is used up again**\nI continued this task 3 times, so I stop here."
	if !i.ResetAt.IsZero() {
		text += " It resets at " + i.at(i.ResetAt) + "."
	}
	return text
}

// GoalText returns the text that shows when a goal waits for a limit.
func GoalText(i Info) string {
	if i.ResetAt.IsZero() && i.Busy {
		return "⏸ **Goal paused: " + code(i.Entry) + " refuses more calls now**\nThe goal continues at " + i.at(i.Next) + "."
	}
	return "⏸ **Goal paused: the quota of " + code(i.Entry) + " is used up**\nThe goal continues at " + i.at(i.Next) + "."
}

// CronText returns the text that shows when a cron job waits for a limit. The caller escapes
// name.
func CronText(name string, i Info) string {
	if i.ResetAt.IsZero() && i.Busy {
		return "⏸ Cron job **" + name + "** waits: " + code(i.Entry) + " refuses more calls now. It runs at " + i.at(i.Next) + "."
	}
	return "⏸ Cron job **" + name + "** waits: the quota of " + code(i.Entry) + " is used up. It runs at " + i.at(i.Next) + "."
}

// JoinText returns the text that shows when a message arrives during a wait.
func JoinText(next, now time.Time) string {
	return "⏸ Still paused. I read your message at " + ResetText(next, now) + "."
}

// LateText returns the text that asks the owner, when a planned start is too old to run with
// no question.
func LateText(planned, now time.Time) string {
	return "⏸ **A paused task waits for you**\nI planned to continue it at " + ResetText(planned, now) + ", but Tether Agent did not run then."
}

// MemberWroteText returns the text that shows when the quota is available again, but another
// person wrote in the chat during the wait.
func MemberWroteText(entry string) string {
	return "⏸ **The quota of " + code(entry) + " is available again**\nAnother person wrote in this chat, so I do not continue by myself."
}

// NoCreditText returns the text that shows when the account of an entry has no credit.
func NoCreditText(entry string) string {
	return "⚠️ **The account of " + code(entry) + " has no credit**\nA wait does not help. Add credit or change the model with /model. Then send \"continue\"."
}

// PauseReason returns the plain reason that a paused goal shows.
func PauseReason(entry string) string {
	return "the quota of " + entry + " is used up"
}

// ChildText returns the error that a parent agent gets when a subagent stops at a limit.
func ChildText(i Info) string {
	if !i.ResetAt.IsZero() {
		return "the quota of " + code(i.Entry) + " is used up; it resets at " + i.at(i.ResetAt) + ". Delegate this task again after the reset."
	}
	return code(i.Entry) + " refuses more calls now. Delegate this task again later."
}

// ChildNoCreditText returns the error that a parent agent gets when the account of a subagent
// has no credit.
func ChildNoCreditText(entry string) string {
	return "the account of " + code(entry) + " has no credit. Do not delegate this task again."
}

// code puts an entry name in a code span, where Markdown needs no escape.
func code(entry string) string { return "`" + entry + "`" }

func (i Info) at(t time.Time) string { return ResetText(t, i.Now) }

// longer ends a sentence about the tries of a limit with no known reset.
func (i Info) longer() string {
	return i.at(i.Next) + ", and then at longer intervals until " + i.at(i.End) + "."
}
