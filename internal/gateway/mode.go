package gateway

import (
	"context"
	"strings"

	"github.com/dnwandana/tether-agent/internal/security"
)

const (
	modeHelp        = "Set the approval mode of this chat or topic: /mode [read-only | guarded | full]"
	modeUnavailable = "⚠️ /mode is not available here."
	modeMenuTail    = "\n\nSend /mode read-only, /mode guarded, or /mode full."
	modeSaveFailed  = "⚠️ Could not save the mode. This chat stays full. Set approvals.chat_mode: guarded in config.yaml and restart Tether Agent."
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
				// In a default full chat, only this row turns the prompts on again. The owner
				// must know when the write fails and the chat stays full. The reply names
				// approvals.chat_mode, which does not change a stored row.
				mode, isDefault := gate.ModeInfo(ctx, scope)
				if err := gate.SetMode(ctx, scope, security.ModeGuarded); err != nil {
					if mode != security.ModeFull || !isDefault {
						return err
					}
					c.send(Reply{Text: modeSaveFailed})
					return nil
				}
				sendModeMenu(ctx, c, gate, scope)
			case len(f) == 1 && f[0] == security.ModeFull:
				am := approvalsModeOf(c)
				switch {
				case c.interactive():
					c.send(Reply{Text: modeConfirmText(am), Edit: true, Buttons: [][]Button{
						{{Text: "❌ Cancel", Data: "/mode"}},
						{{Text: "⚡ Confirm full", Data: "/mode full confirm"}},
					}})
				case c.Confirm == nil:
					c.send(Reply{Text: modeConfirmText(am) + "\nSend /mode full confirm to confirm."})
				case !c.Confirm(modeAskPrompt(am)):
					sendModeMenu(ctx, c, gate, scope)
				default:
					if err := gate.SetMode(ctx, scope, security.ModeFull); err != nil {
						return err
					}
					sendModeMenu(ctx, c, gate, scope)
				}
			case len(f) == 2 && f[0] == security.ModeFull && f[1] == "confirm":
				if err := gate.SetMode(ctx, scope, security.ModeFull); err != nil {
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
	if current != security.ModeReadOnly && current != security.ModeFull {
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
		"**full**: " + fullLine(approvalsMode)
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
		{Text: "⚡ Full", Data: "/mode full"},
	}
	for i, m := range []string{security.ModeReadOnly, security.ModeGuarded, security.ModeFull} {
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

// modeAskPrompt returns the y/N question of /mode full. With approvals.mode: off, the
// sentence about the protected path is left out, because the gate asks for nothing.
func modeAskPrompt(approvalsMode string) string {
	const head = "Full mode runs dangerous commands in this topic with no question. "
	if approvalsMode == "off" {
		return head + "Confirm?"
	}
	return head + "A protected path that the gate can see still asks. Confirm?"
}

// modeConfirmText returns the confirm text of /mode full: modeAskPrompt with the Markdown
// mark and the bold name.
func modeConfirmText(approvalsMode string) string {
	return "⚠️ " + strings.Replace(modeAskPrompt(approvalsMode), "Full mode", "**Full mode**", 1)
}

// fullLine returns the text of the full mode in the menu for an approvals.mode value.
func fullLine(approvalsMode string) string {
	if approvalsMode == "off" {
		return "no approval prompts in this topic. Hardline and human-only rules still apply."
	}
	return "no approval prompts in this topic. A protected path, a command that the gate cannot read, " +
		"and a request of a group member still ask. Hardline and human-only rules still apply."
}
