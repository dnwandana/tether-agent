package gateway

import (
	"context"
	"fmt"
	"strings"
)

// helpTelegram is the reply to /help on a channel with buttons. Telegram shows the
// command /reload-mcp as /reload_mcp in its menu.
const helpTelegram = "📖 **Commands**\n\n" +
	"**Sessions**\n/new · start a new session\n/sessions · see and resume sessions\n" +
	"/rename · change the title\n/fork · copy this session\n/archive · hide this session\n" +
	"/delete · delete a session\n\n" +
	"**This session**\n/model · change the model\n/effort · change the reasoning effort\n/prompt · change the prompt\n" +
	"/compact · make the context shorter\n/usage · see tokens and cost\n/trace · see the time and cost of a turn\n/rollback · undo the file changes of a turn\n\n" +
	"**The current task**\n/stop · stop it\n/steer · send it a note\n/now · run your waiting message now\n/wait · see or stop the wait for a limit\n" +
	"/goal · keep working toward a goal\n/todo · see the task list\n" +
	"/approve · /deny · answer an approval\n\n" +
	"**Memory and skills**\n/memory · see and change the memory\n/skills · see stale and archived skills\n\n" +
	"**Setup**\n/sethome · send cron results to this chat\n/jobs · see and control the cron jobs\n/brief · see what needs you\n/approvals · see and remove the Always answers\n/approvals log [all] · see the approval decisions\n/mode · set the approval mode of this chat or topic\n/secrets · see and save the bound secrets\n/reload_mcp · reload the MCP servers\n/doctor · check the install\n/restart · restart the gateway"

// helpCLI is the reply to /help on a text-only channel. It does not have the Telegram
// commands, and it has /exit.
const helpCLI = "📖 **Commands**\n\n" +
	"**Sessions**\n/new · start a new session\n/sessions · see and resume sessions\n" +
	"/rename · change the title\n/fork · copy this session\n/archive · hide this session\n" +
	"/delete · delete a session\n\n" +
	"**This session**\n/model · change the model\n/effort · change the reasoning effort\n/prompt · change the prompt\n" +
	"/compact · make the context shorter\n/usage · see tokens and cost\n/trace · see the time and cost of a turn\n/rollback · undo the file changes of a turn\n\n" +
	"**The current task**\n/stop · stop it\n/steer · send it a note\n/now · run your waiting message now\n/wait · see or stop the wait for a limit\n" +
	"/goal · keep working toward a goal\n/todo · see the task list\n\n" +
	"**Memory and skills**\n/memory · see and change the memory\n/skills · see stale and archived skills\n\n" +
	"**Setup**\n/jobs · see and control the cron jobs\n/brief · see what needs you\n/approvals · see and remove the Always answers\n/approvals log [all] · see the approval decisions\n/mode · set the approval mode of this chat\n/secrets · see and save the bound secrets\n/reload-mcp · reload the MCP servers\n/exit · leave the chat"

// helpDashboard is the reply to /help on the dashboard. It has /approve and /deny, and it
// has no /sethome and no /exit.
const helpDashboard = "📖 **Commands**\n\n" +
	"**Sessions**\n/new · start a new session\n/sessions · see and resume sessions\n" +
	"/rename · change the title\n/fork · copy this session\n/archive · hide this session\n/unarchive · show a hidden session again\n" +
	"/delete · delete a session\n\n" +
	"**This session**\n/model · change the model\n/effort · change the reasoning effort\n/prompt · change the prompt\n" +
	"/compact · make the context shorter\n/usage · see tokens and cost\n/trace · see the time and cost of a turn\n\n" +
	"**The current task**\n/stop · stop it\n/steer · send it a note\n/now · run your waiting message now\n/wait · see or stop the wait for a limit\n" +
	"/goal · keep working toward a goal\n/todo · see the task list\n" +
	"/approve · /deny · answer an approval\n\n" +
	"**Memory and skills**\n/memory · see and change the memory\n/skills · see stale and archived skills\n\n" +
	"**Setup**\n/jobs · see and control the cron jobs\n/brief · see what needs you\n/approvals · see and remove the Always answers\n/approvals log [all] · see the approval decisions\n/mode · set the approval mode of the dashboard\n/secrets · see and save the bound secrets\n/reload-mcp · reload the MCP servers\n/restart · restart the gateway"

// helpMember is the reply to /help for a member. It lists only the commands that a member
// can run.
const helpMember = "📖 **Commands**\n\n" +
	"**Sessions**\n/new · start a new session\n/sessions · see the sessions\n\n" +
	"**This session**\n/usage · see tokens and cost\n\n" +
	"**The current task**\n/stop · stop it\n/steer · send it a note\n/now · run your waiting message now\n/todo · see the task list\n\n" +
	"Only the owner can use the other commands."

// helpSkillsMax is the number of skill commands that /help shows with no argument. It is the
// fallback when gateway.help_max_skills is not set.
const helpSkillsMax = 10

// helpSkillsLimit returns gateway.help_max_skills, or helpSkillsMax when the key is not set.
// It accepts a nil Deps and a nil Cfg.
func (d *Deps) helpSkillsLimit() int {
	if d != nil && d.Cfg != nil && d.Cfg.Gateway.HelpMaxSkills > 0 {
		return d.Cfg.Gateway.HelpMaxSkills
	}
	return helpSkillsMax
}

// helpDescMax is the maximum length of a skill description in /help, in runes.
const helpDescMax = 60

// cmdHelp sends the main commands and the first skill commands. "/help skills" sends all
// skill commands. Another argument gives the normal reply.
func cmdHelp(_ context.Context, c *CommandCtx, args string) error {
	text, channel := helpCLI, c.channel()
	switch {
	case channel == "dashboard":
		text = helpDashboard
	case c.interactive():
		text = helpTelegram
	}
	if !c.Owner {
		text = helpMember
		if c.Shared {
			text += "\nIn a shared session, only the owner can use /new, /stop, and /now."
		}
	}
	// A member sees only the skill commands that a member turn can run.
	cmds := c.Deps.SkillCommandsForSender(channel, c.Owner)
	lines := skillHelpLines(cmds, c.interactive())
	if strings.EqualFold(strings.TrimSpace(args), "skills") {
		if len(cmds) == 0 {
			c.send(Reply{Text: "⚡ **No skill commands**\nAdd a skill with tether skills install, or ask the agent to make one."})
			return nil
		}
		c.send(Reply{Text: fmt.Sprintf("⚡ **Skills** (%d)\n", len(cmds)) + strings.Join(lines, "\n") +
			"\n\nSend /<skill> <request> to run a skill."})
		return nil
	}
	if len(cmds) > 0 {
		limit := c.Deps.helpSkillsLimit()
		text += fmt.Sprintf("\n\n⚡ **Skills** (%d)\n", len(cmds)) + strings.Join(lines[:min(len(lines), limit)], "\n")
		if n := len(cmds) - limit; n > 0 {
			text += fmt.Sprintf("\n… and %d more. Send /help skills to see all.", n)
		}
	}
	c.send(Reply{Text: text})
	return nil
}

// skillHelpLines returns one line "/<name> · <description>" for each skill command. With
// menuNames, the name is the Telegram menu name, else the slug.
func skillHelpLines(cmds []SkillCommand, menuNames bool) []string {
	lines := make([]string, 0, len(cmds))
	for _, cmd := range cmds {
		name := cmd.Slug
		if menuNames {
			name = cmd.MenuName
		}
		desc := strings.Join(strings.Fields(cmd.Skill.Description), " ")
		if r := []rune(desc); len(r) > helpDescMax {
			desc = string(r[:helpDescMax-1]) + "…"
		}
		// Escape after the cut, so that the cut never separates a "\" from its character.
		line := "/" + EscapeMarkdown(name)
		if desc != "" {
			line += " · " + EscapeMarkdown(desc)
		}
		lines = append(lines, line)
	}
	return lines
}
