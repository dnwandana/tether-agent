package gateway

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/ctxmgr"
	"github.com/dnwandana/tether-agent/internal/obs"
)

func init() {
	for _, c := range []Command{
		{Name: "sessions", Help: "List the recent sessions of this chat", Run: cmdSessions, WhileBusy: true, MemberOK: true},
		{Name: "resume", Help: "Switch to another session: /resume <id>", Run: cmdResume},
		{Name: "new", Help: "Start a new session", Run: cmdNew, WhileBusy: true, StopsKey: true, MemberOK: true, MemberOwnSession: true},
		{Name: "reset", Help: "Start a new session (the same as /new)", Run: cmdNew, WhileBusy: true, StopsKey: true, MemberOK: true, MemberOwnSession: true},
		{Name: "rename", Help: "Rename the current session: /rename <title>", Run: cmdRename, BusyOK: busyOtherSession},
		{Name: "archive", Help: "Hide the current session from /sessions", Run: cmdArchive, BusyOK: busyOtherSession},
		{Name: "unarchive", Help: "Show an archived session in /sessions again: /unarchive [<id>]", Run: cmdUnarchive, WhileBusy: true},
		{Name: "delete", Help: "Delete a session", Run: cmdDelete},
		{Name: "model", Help: "Change the model of this session: /model [<provider>[:<model>] | <provider> config | clear]", Run: cmdModel, Slow: modelSlow},
		{Name: "effort", Help: "Set the reasoning effort of this session: /effort <level> | default", Run: cmdEffort},
		{Name: "prompt", Help: "Set the base prompt of this session: /prompt set <text> | show | clear", Run: cmdPrompt},
		{Name: "fork", Help: "Copy the current session and switch to the copy: /fork [title]", Run: cmdFork},
		{Name: "compact", Help: "Replace the older messages of this session with a summary now", Run: cmdCompact, Slow: func(string) bool { return true }},
		ReloadMCPCommand(nil),
		{Name: "usage", Help: "Show the token use, the cache use, and the cost of each model: /usage [today|7d|30d|all|session]", Run: cmdUsage, WhileBusy: true, MemberOK: true},
		{Name: "help", Help: "Show all commands: /help [skills]", Run: cmdHelp, WhileBusy: true, MemberOK: true},
	} {
		Register(c)
	}
}

// useBasePrompt is the button that removes the custom prompt.
var useBasePrompt = [][]Button{{{Text: "🧹 Use the base prompt", Data: "/prompt clear"}}}

// promptHelp is the reply to /prompt with an argument that is not known.
const promptHelp = "📝 **Prompt commands**\n`/prompt` shows the prompt.\n" +
	"`/prompt set <text>` replaces the base prompt in this session.\n`/prompt clear` goes back to the base prompt."

func cmdPrompt(ctx context.Context, c *CommandCtx, args string) error {
	sub, text, _ := strings.Cut(args, " ")
	text = strings.TrimSpace(text)
	s, err := c.current(ctx)
	if err != nil {
		return err
	}
	switch {
	case sub == "set" && text != "":
		if err := c.store().SetPrompt(ctx, s.ID, text); err != nil {
			return err
		}
		s.PromptOverride = text
		c.send(Reply{Text: "📝 **Custom prompt set**\nIt replaces the base prompt in this session.", Buttons: useBasePrompt})
	case (sub == "" || sub == "show") && text == "":
		if s.PromptOverride == "" {
			c.send(Reply{Text: "📝 **Prompt: base prompt**\nTo replace it in this session, send `/prompt set <text>`."})
		} else {
			c.send(Reply{Text: "📝 **Prompt: custom**\n" + quoteMarkdown(s.PromptOverride), Buttons: useBasePrompt})
		}
	case sub == "clear" && text == "":
		if err := c.store().SetPrompt(ctx, s.ID, ""); err != nil {
			return err
		}
		s.PromptOverride = ""
		c.send(Reply{Text: "📝 **Base prompt again**\nThe custom prompt is removed."})
	default:
		c.send(Reply{Text: promptHelp})
	}
	return nil
}

// quoteMarkdown returns text as a Markdown quote. Each line gets the "> " prefix, and the
// Markdown markers in the text show literally.
func quoteMarkdown(text string) string {
	lines := strings.Split(EscapeMarkdown(text), "\n")
	for i, l := range lines {
		if l == "" {
			lines[i] = ">"
		} else {
			lines[i] = "> " + l
		}
	}
	return strings.Join(lines, "\n")
}

func cmdCompact(ctx context.Context, c *CommandCtx, _ string) error {
	if c.Deps.Agent == nil || c.Deps.Agent.Compactor == nil {
		c.send(Reply{Text: "🗜 **Compaction is not available**"})
		return nil
	}
	s, err := c.current(ctx)
	if err != nil {
		return err
	}
	res, err := c.Deps.Agent.CompactNow(ctx, s)
	c.send(compactReply(res, err, c.Deps.Redact))
	return nil
}

// compactReply returns the reply to /compact after the compaction res, or after the error err.
// redact masks the secrets in the cause of a failure. A nil redact changes nothing.
func compactReply(res ctxmgr.Result, err error, redact func(string) string) Reply {
	// The redactor runs before the escape, because an escape can split a secret.
	cause := func(s string) string {
		if redact != nil {
			s = redact(s)
		}
		return EscapeMarkdown(strings.TrimSuffix(s, "."))
	}
	var failed *ctxmgr.FailedError
	switch {
	case errors.Is(err, agent.ErrCompactStopped):
		return Reply{Text: "🗜 **Compaction stopped**"}
	case errors.Is(err, agent.ErrCompactNoRange):
		return Reply{Text: "🗜 **Nothing to compact**\nThe protected messages fill this session."}
	case errors.As(err, &failed):
		return Reply{Text: fmt.Sprintf("⚠️ **Compaction failed**\nCause: %s. The chat keeps all its messages.", cause(failed.CauseText()))}
	case err != nil:
		return Reply{Text: fmt.Sprintf("⚠️ **Compaction failed**\nCause: %s.", cause(err.Error()))}
	case res.Replaced == 0:
		return Reply{Text: "🗜 **Nothing to compact**\nThis session is still short."}
	default:
		return Reply{Text: fmt.Sprintf("🗜 **Compacted**\n%d messages → 1 summary. Context: ~%s → ~%s tokens. The session keeps the context.",
			res.Replaced, obs.HumanTokens(res.TokensBefore), obs.HumanTokens(res.TokensAfter))}
	}
}
