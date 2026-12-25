package limitwait

import (
	"strings"
	"testing"
	"time"
)

func TestTexts(t *testing.T) {
	wib := time.FixedZone("WIB", 7*3600)
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, wib)
	at := func(h, m int) time.Time { return time.Date(2026, 12, 25, h, m, 0, 0, wib) }
	known := Info{Entry: "opencode-go", ResetAt: at(14, 0), Next: at(14, 1), Now: now}
	unknown := Info{Entry: "opencode-go", Next: at(9, 15), End: now.Add(24 * time.Hour), Now: now}
	busy := Info{Entry: "opencode-go", Busy: true, Next: at(9, 2), End: now.Add(24 * time.Hour), Now: now}
	free, freeUnknown := known, unknown
	free.FreeModel, freeUnknown.FreeModel = true, true
	far := Info{Entry: "opencode-go", ResetAt: time.Date(2027, 1, 20, 7, 0, 0, 0, wib), Now: now}
	for _, c := range []struct{ name, got, want string }{
		{"card, known", CardText(known), "⏸ **Paused: the quota of `opencode-go` is used up**\nI continue this task at 14:01 WIB."},
		{"card, free model", CardText(free), "⏸ **Paused: the quota of `opencode-go` is used up**\nI continue this task at 14:01 WIB.\nSwitch to an OpenCode Go model with /model to continue now."},
		{"card, free model, unknown", CardText(freeUnknown), CardText(unknown) + "\nSwitch to an OpenCode Go model with /model to continue now."},
		{"card, unknown", CardText(unknown), "⏸ **Paused: the quota of `opencode-go` is used up**\nThe reset time is not known. I try again at 09:15 WIB, and then at longer intervals until Sat 26 Dec 09:00 WIB."},
		{"card, busy", CardText(busy), "⏸ **Paused: `opencode-go` refuses more calls now**\nI try again at 09:02 WIB, and then at longer intervals until Sat 26 Dec 09:00 WIB."},
		{"still, known", StillText(known), "⏸ **Paused: the quota of `opencode-go` is still used up**\nI continue this task at 14:01 WIB."},
		{"still, unknown", StillText(unknown), "⏸ **Paused: the quota of `opencode-go` is still used up**\nI continue this task at 09:15 WIB."},
		{"still, busy", StillText(busy), CardText(busy)},
		{"end, too far", EndText(far), "⚠️ **The quota of `opencode-go` is used up**\nIt resets at Wed 20 Jan 07:00 WIB. That is too far away, so I do not continue by myself. Change the model with /model, or send \"continue\" after the reset."},
		{"end, 24 hours", EndText(unknown), "⚠️ **The quota of `opencode-go` is still used up**\nI tried for 24 hours, so I stop here. Send \"continue\" to try again."},
		{"stopped, known", StoppedText(known), "⏸ **The quota of `opencode-go` is used up again**\nI continued this task 3 times, so I stop here. It resets at 14:00 WIB."},
		{"stopped, unknown", StoppedText(unknown), "⏸ **The quota of `opencode-go` is used up again**\nI continued this task 3 times, so I stop here."},
		{"goal", GoalText(known), "⏸ **Goal paused: the quota of `opencode-go` is used up**\nThe goal continues at 14:01 WIB."},
		{"cron", CronText("daily \\_news", known), "⏸ Cron job **daily \\_news** waits: the quota of `opencode-go` is used up. It runs at 14:01 WIB."},
		{"goal, busy", GoalText(busy), "⏸ **Goal paused: `opencode-go` refuses more calls now**\nThe goal continues at 09:02 WIB."},
		{"cron, busy", CronText("news", busy), "⏸ Cron job **news** waits: `opencode-go` refuses more calls now. It runs at 09:02 WIB."},
		{"join", JoinText(at(14, 1), now), "⏸ Still paused. I read your message at 14:01 WIB."},
		{"late", LateText(at(8, 1), now), "⏸ **A paused task waits for you**\nI planned to continue it at 08:01 WIB, but Tether Agent did not run then."},
		{"member wrote", MemberWroteText("opencode-go"), "⏸ **The quota of `opencode-go` is available again**\nAnother person wrote in this chat, so I do not continue by myself."},
		{"no credit", NoCreditText("moonshot"), "⚠️ **The account of `moonshot` has no credit**\nA wait does not help. Add credit or change the model with /model. Then send \"continue\"."},
		{"pause reason", PauseReason("opencode-go"), "the quota of opencode-go is used up"},
		{"child, known", ChildText(known), "the quota of `opencode-go` is used up; it resets at 14:00 WIB. Delegate this task again after the reset."},
		{"child, unknown", ChildText(unknown), "`opencode-go` refuses more calls now. Delegate this task again later."},
		{"child, busy", ChildText(busy), "`opencode-go` refuses more calls now. Delegate this task again later."},
		{"child, no credit", ChildNoCreditText("moonshot"), "the account of `moonshot` has no credit. Do not delegate this task again."},
	} {
		if c.got != c.want {
			t.Errorf("%s:\ngot  %q\nwant %q", c.name, c.got, c.want)
		}
	}
}

// Each text with a time shows the date when the time is on another day.
func TestTextsShowTheDate(t *testing.T) {
	wib := time.FixedZone("WIB", 7*3600)
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, wib)
	next := time.Date(2026, 12, 28, 7, 1, 0, 0, wib)
	const want = "Mon 28 Dec 07:0"
	known := Info{Entry: "e", ResetAt: next.Add(-time.Minute), Next: next, Now: now}
	unknown := Info{Entry: "e", Next: next, End: next, Now: now}
	busy := unknown
	busy.Busy = true
	for name, got := range map[string]string{
		"card": CardText(known), "card unknown": CardText(unknown), "card busy": CardText(busy), "still": StillText(known),
		"end": EndText(known), "stopped": StoppedText(known), "goal": GoalText(known), "cron": CronText("n", known),
		"join": JoinText(next, now), "late": LateText(next, now), "child": ChildText(known),
	} {
		if !strings.Contains(got, want) {
			t.Errorf("%s has no date: %q", name, got)
		}
	}
}

func TestTextConstants(t *testing.T) {
	for _, c := range []struct{ name, got, want string }{
		{"LineAvailable", LineAvailable, "▶ The quota is available again. I continue the task."},
		{"TextCancelled", TextCancelled, "⏹ **The wait is cancelled**\nThe finished steps stay in the chat. Send a message to continue."},
		{"TextCrash", TextCrash, "⏸ **A paused task stopped 3 times**\nThe gateway restarted each time that I continued it."},
		{"TextMemberTurn", TextMemberTurn, "The model is not available now. Ask the owner."},
		{"TextWaitEnded", TextWaitEnded, "This wait ended."},
		{"TextNothingWaits", TextNothingWaits, "Nothing waits for a limit."},
		{"TextOwnerChanged", TextOwnerChanged, "The wait ended, because the owner of this chat changed."},
		{"TextOff", TextOff, "The automatic continuation after a limit is off, so the wait ended. Send \"continue\" to continue the task."},
		{"TextTryNow", TextTryNow, "▶ I try now."},
		{"TextChatClosed", TextChatClosed, "The wait ended because the chat closed. The finished steps stay in the session."},
		{"HintCLI", HintCLI, "Keep this chat open. /wait cancel stops the wait. /wait now tries again."},
		{"HintCLIGoal", HintCLIGoal, "Keep this chat open. /goal pause stops the wait. /goal unwait tries again."},
		{"HintCommands", HintCommands, "/wait cancel stops the wait. /wait now tries again."},
	} {
		if c.got != c.want {
			t.Errorf("%s:\ngot  %q\nwant %q", c.name, c.got, c.want)
		}
	}
}
