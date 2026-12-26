package gateway

import (
	"context"
	"strings"

	"github.com/dnwandana/tether-agent/internal/security"
)

const (
	modeHelp        = "Set the approval mode of this chat or topic: /mode [read-only | guarded | auto]"
	modeUnavailable = "⚠️ /mode is not available here."
	modeMenuTail    = "\n\nSend /mode read-only, /mode guarded, or /mode auto."
	modeSaveFailed  = "⚠️ Could not save the mode. This chat stays auto. Set approvals.chat_mode: guarded in config.yaml and restart Tether Agent."
)

// ModeCommand returns the owner-only /mode command. It shows and sets the approval mode of
// the chat or the topic of the session. The mode belongs to the scope, not to the session.
// Each mode, also guarded, stores a row, so a chat can leave the default.
func ModeCommand(gate *security.Gate) Command {
	return Command{
		Name:      "mode",
		Help:      modeHelp,
		WhileBusy: true,
		Run: func(ctx context.Context, c *CommandCtx, args string) error {
			scope := ModeScope(c.Session)
			if gate == nil || c.Session == nil || scope == "" {
				c.send(Reply{Text: modeUnavailable})
				return nil
			}
			f := strings.Fields(args)
			switch {
			case len(f) == 0:
				sendModeMenu(ctx, c, gate, scope)
			case len(f) == 1 && f[0] == security.ModeReadOnly:
				if err := gate.SetMode(ctx, scope, f[0]); err != nil {
					return err
				}
				sendModeMenu(ctx, c, gate, scope)
			case len(f) == 1 && f[0] == security.ModeGuarded:
				// In a default auto chat, only this row turns the prompts on again. The owner
				// must know when the write fails and the chat stays auto. The reply names
				// approvals.chat_mode, which does not change a stored row.
				mode, isDefault := gate.ModeInfo(ctx, scope)
				if err := gate.SetMode(ctx, scope, security.ModeGuarded); err != nil {
					if mode != security.ModeAuto || !isDefault {
						return err
					}
					c.send(Reply{Text: modeSaveFailed})
					return nil
				}
				sendModeMenu(ctx, c, gate, scope)
			case len(f) == 1 && security.NormalizeMode(f[0]) == security.ModeAuto:
				am := approvalsModeOf(c)
				switch {
				case c.interactive():
					c.send(Reply{Text: modeConfirmText(am), Edit: true, Buttons: [][]Button{
						{{Text: "❌ Cancel", Data: "/mode"}},
						{{Text: "⚡ Confirm auto", Data: "/mode auto confirm"}},
					}})
				case c.Confirm == nil:
					c.send(Reply{Text: modeConfirmText(am) + "\nSend /mode auto confirm to confirm."})
				case !c.Confirm(modeAskPrompt(am)):
					sendModeMenu(ctx, c, gate, scope)
				default:
					if err := gate.SetMode(ctx, scope, security.ModeAuto); err != nil {
						return err
					}
					sendModeMenu(ctx, c, gate, scope)
				}
			case len(f) == 2 && security.NormalizeMode(f[0]) == security.ModeAuto && f[1] == "confirm":
				if err := gate.SetMode(ctx, scope, security.ModeAuto); err != nil {
					return err
				}
				sendModeMenu(ctx, c, gate, scope)
			default:
				c.send(Reply{Text: modeHelp})
			}
			return nil
		},
	}
}

// sendModeMenu sends the menu with the current mode of scope.
func sendModeMenu(ctx context.Context, c *CommandCtx, gate *security.Gate, scope string) {
	current, isDefault := gate.ModeInfo(ctx, scope)
	if current != security.ModeReadOnly && current != security.ModeAuto {
		current = security.ModeGuarded
	}
	title := current
	if isDefault {
		title += " (default)"
	}
	approvalsMode := approvalsModeOf(c)
	text := "🧭 **Mode of this topic: " + title + "**\n\n" +
		"**read-only**: the agent reads, searches, and answers. It cannot write files, run commands, or change memory, skills, or cron jobs.\n" +
		"**guarded**: " + guardedLine(approvalsMode) + "\n" +
		"**auto**: " + autoLine(approvalsMode)
	if isDefault {
		if gate.SingleOwner(ctx, scope) {
			text += "\n\nThe default comes from approvals.chat_mode."
		} else {
			text += "\n\nA group or forum topic starts at guarded."
		}
	}
	if !c.interactive() {
		c.send(Reply{Text: text + modeMenuTail})
		return
	}
	row := []Button{
		{Text: "👁 Read-only", Data: "/mode read-only"},
		{Text: "🛡 Guarded", Data: "/mode guarded"},
		{Text: "⚡ Auto", Data: "/mode auto"},
	}
	for i, m := range []string{security.ModeReadOnly, security.ModeGuarded, security.ModeAuto} {
		if m == current {
			row[i].Text += " ✓"
		}
	}
	c.send(Reply{Text: text, Edit: true, Buttons: [][]Button{row}})
}

// guardedLine returns the text of the guarded mode for an approvals.mode value. An unknown
// value gives the manual line.
func guardedLine(approvalsMode string) string {
	switch approvalsMode {
	case "smart":
		return "the smart judge checks dangerous commands first, then asks you (approvals.mode: smart)."
	case "off":
		return "dangerous commands run with no question (approvals.mode: off). Hardline and human-only rules still apply."
	}
	return "the approval gate asks for dangerous commands (approvals.mode: manual)."
}

// approvalsModeOf returns approvals.mode of the config of c, or "" when c has no config.
func approvalsModeOf(c *CommandCtx) string {
	if c.Deps != nil && c.Deps.Cfg != nil {
		return c.Deps.Cfg.Approvals.Mode
	}
	return ""
}

// modeAskPrompt returns the y/N question of /mode auto. With approvals.mode: off, the question
// says that no check runs.
func modeAskPrompt(approvalsMode string) string {
	if approvalsMode == "off" {
		return "Auto mode runs dangerous commands in this topic with no question and no check, because approvals.mode is off. Confirm?"
	}
	return "Auto mode runs commands in this topic with no question. " +
		"A check model blocks a dangerous command that you did not ask for. " +
		"The check can be wrong, and it sends your messages of this chat to the default model. Confirm?"
}

// modeConfirmText returns the confirm text of /mode auto: modeAskPrompt with the Markdown
// mark and the bold name.
func modeConfirmText(approvalsMode string) string {
	return "⚠️ " + strings.Replace(modeAskPrompt(approvalsMode), "Auto mode", "**Auto mode**", 1)
}

// autoLine returns the text of the auto mode in the menu for an approvals.mode value.
func autoLine(approvalsMode string) string {
	if approvalsMode == "off" {
		return "no approval prompts and no check in this topic, because approvals.mode is off. Hardline and human-only rules still apply."
	}
	return "commands run with no approval prompt. A check model reads a command that is hard to undo or that changes a skill or the memory, " +
		"and blocks it when you did not ask for it. " +
		"After outside content in the turn, it also reads each inline script, and a shell write to a skill or to the memory asks you. " +
		"A change of the config, the database, the secrets, or a program start still asks. " +
		"A request of a group member still asks. Hardline and human-only rules still apply."
}
