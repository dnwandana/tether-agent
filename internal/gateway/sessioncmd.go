package gateway

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/obs"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

func cmdSessions(ctx context.Context, c *CommandCtx, args string) error {
	a := parseListArgs("sessions", args)
	mode := listSessions
	if a.Archived {
		mode = listArchived
	}
	r, err := c.listReply(ctx, mode, a, nowFunc())
	if err != nil {
		return err
	}
	c.send(r)
	return nil
}

func cmdResume(ctx context.Context, c *CommandCtx, args string) error {
	a := parseListArgs("resume", args)
	if a.ID == "" {
		r, err := c.listReply(ctx, listResume, a, nowFunc())
		if err != nil {
			return err
		}
		c.send(r)
		return nil
	}
	s, err := c.ownedOrReply(ctx, a.ID)
	if s == nil || err != nil {
		return err
	}
	// The resume of an archived session takes it out of the archive. The Undo button of
	// /archive uses this.
	if s.Archived {
		if err := c.store().Unarchive(ctx, s.ID); err != nil {
			return err
		}
		s.Archived = false
	}
	n, err := c.messageCount(ctx, s.ID)
	if err != nil {
		return err
	}
	old := c.Session
	moved := old != nil && old.ID != s.ID
	if moved {
		pauseOldGoal(ctx, c, old)
	}
	if err := c.store().SetActive(ctx, c.Key, s.ID); err != nil {
		return err
	}
	c.Session = s
	c.send(backReply(s, n, nowFunc()))
	// The back reply goes out first, and then the goal turn starts. A resume of the
	// same session keeps its goal and starts no turn.
	if moved {
		continueGoal(ctx, c, s)
	}
	return nil
}

// backReply returns the reply after a switch to the session s with msgs messages.
func backReply(s *sessions.Session, msgs int, now time.Time) Reply {
	text := fmt.Sprintf("↩️ **Back to \"%s\"**\n", sessionTitle(s.Title))
	last := formatDay(s.LastActive, now) + " at " + s.LastActive.In(time.Local).Format("15:04")
	switch msgs {
	case 0:
		text += "No messages yet."
	case 1:
		text += "1 message. Last message " + last + "."
	default:
		text += fmt.Sprintf("%d messages. Last message %s.", msgs, last)
	}
	return Reply{Text: text}
}

func cmdNew(ctx context.Context, c *CommandCtx, _ string) error {
	old := c.Session
	if old != nil {
		// A member in a member session starts no review: a review can write the owner
		// memory and the skills.
		hookCtx := ctx
		if !c.Owner && !c.Shared {
			hookCtx = agent.WithNoReview(ctx)
		}
		if c.Deps.BeforeNew != nil {
			c.Deps.BeforeNew(hookCtx, old)
		}
	}
	pauseOldGoal(ctx, c, old)
	tmpl := sessionTemplate(c.Key, old)
	tmpl.Key = c.Key
	s, err := c.store().Create(ctx, tmpl)
	if err != nil {
		return err
	}
	if err := c.store().SetActive(ctx, c.Key, s.ID); err != nil {
		return err
	}
	c.Session = s
	c.send(Reply{Text: newReply(c.Deps, c.channel())})
	return nil
}

// newReply returns the reply to /new and /reset. With no agent, the reply has no model
// and no context lines. When the primary failed, the reply names the model of the served
// entry and adds the warning. The tip is a tip of channel.
func newReply(d *Deps, channel string) string {
	text := "✨ Starting new session.\nSend a message to begin.\n\n"
	if d.Agent != nil {
		ms := d.Agent.CurrentModel(nil)
		mark := ""
		if ms.Fallback.Active {
			mark = " (fallback)"
		}
		text += fmt.Sprintf("Model: %s%s\nContext: %s\n", EscapeMarkdown(ms.Model), mark, formatContext(ms.ContextWindow))
		if w := fallbackWarning(ms.Fallback, nowFunc()); w != "" {
			text += w + "\n"
		}
		text += "\n"
	}
	return text + "💡 Tip: " + pickTip(channel)
}

// fallbackWarning returns the warning line for a first entry that failed, or "" when the
// first entry answers. The line names the served entry. A chain that starts with an entry
// other than primary gets the text for a pinned chain.
func fallbackWarning(st provider.FallbackStatus, now time.Time) string {
	if !st.Active {
		return ""
	}
	ago, cause, served := obs.Ago(now.Sub(st.FailedAt)), EscapeMarkdown(st.Cause), EscapeMarkdown(st.FallbackName)
	if st.FirstName != "primary" {
		first := EscapeMarkdown(st.FirstName)
		return fmt.Sprintf("⚠️ The model %s of %s failed %s (%s). Calls go to %s until %s answers again.",
			EscapeMarkdown(st.PrimaryModel), first, ago, cause, served, first)
	}
	return fmt.Sprintf("⚠️ The primary model %s failed %s (%s). Calls go to %s until the primary answers again.",
		EscapeMarkdown(st.PrimaryModel), ago, cause, served)
}

func cmdRename(ctx context.Context, c *CommandCtx, args string) error {
	if target, rest, ok, err := c.sessionArg(ctx, args); ok {
		if err != nil || target == nil {
			return err
		}
		if rest == "" {
			shown := "none"
			if target.Title != "" {
				shown = EscapeMarkdown(target.Title)
			}
			c.send(Reply{Text: "✏️ **Title: " + shown + "**\nTo change it, send `/rename <id> <new title>`."})
			return nil
		}
		if err := c.store().Rename(ctx, target.ID, rest); err != nil {
			return err
		}
		if c.Session != nil && c.Session.ID == target.ID {
			c.Session.Title = rest
		}
		c.send(Reply{Text: fmt.Sprintf("✏️ **Renamed to \"%s\"**", sessionTitle(rest))})
		return nil
	}
	title := strings.Join(strings.Fields(args), " ")
	if title == "" {
		// Only show the title. A command that shows help must not create a session.
		shown := "none"
		if c.Session != nil && c.Session.Title != "" {
			shown = EscapeMarkdown(c.Session.Title)
		}
		c.send(Reply{Text: "✏️ **Title: " + shown + "**\nTo change it, send `/rename <new title>`."})
		return nil
	}
	s, err := c.current(ctx)
	if err != nil {
		return err
	}
	if err := c.store().Rename(ctx, s.ID, title); err != nil {
		return err
	}
	s.Title = title
	c.send(Reply{Text: fmt.Sprintf("✏️ **Renamed to \"%s\"**", sessionTitle(title))})
	return nil
}

func cmdArchive(ctx context.Context, c *CommandCtx, args string) error {
	s, _, ok, err := c.sessionArg(ctx, args)
	if ok && (err != nil || s == nil) {
		return err
	}
	if !ok {
		if s, err = c.current(ctx); err != nil {
			return err
		}
	}
	undo := "/resume " + s.ID
	if ok {
		undo = "/unarchive " + s.ID
	}
	if err := c.store().Archive(ctx, s.ID); err != nil {
		return err
	}
	s.Archived = true
	pauseOldGoal(ctx, c, s)
	// The review data of the session keeps its frozen prompt. A /resume reads the counts
	// from the store again.
	if ag := c.Deps.Agent; ag != nil {
		ag.Reviews.Forget(s.ID)
	}
	text := fmt.Sprintf("🗄 **Archived \"%s\"**\nThe session list does not show it now.", sessionTitle(s.Title))
	if !c.interactive() {
		text += "\nSend " + undo + " to undo."
	}
	// Undo of an archive by id runs /unarchive, so the chat does not switch.
	// Undo of the current session runs /resume, as in Telegram.
	c.send(Reply{Text: text, Buttons: [][]Button{{
		{Text: "↩️ Undo", Data: undo},
		{Text: "🆕 New session", Data: "/new"},
	}}})
	return nil
}

// cmdUnarchive takes a session out of the archive. It never changes the active session,
// so it runs while the key is busy.
func cmdUnarchive(ctx context.Context, c *CommandCtx, args string) error {
	fields := strings.Fields(args)
	if len(fields) == 0 {
		r, err := c.listReply(ctx, listArchived, parseListArgs("sessions", "archived"), nowFunc())
		if err != nil {
			return err
		}
		c.send(r)
		return nil
	}
	s, err := c.ownedOrReply(ctx, fields[0])
	if err != nil || s == nil {
		return err
	}
	if err := c.store().Unarchive(ctx, s.ID); err != nil {
		return err
	}
	if c.Session != nil && c.Session.ID == s.ID {
		c.Session.Archived = false
	}
	c.send(Reply{Text: fmt.Sprintf("🗄 **Unarchived \"%s\"**", sessionTitle(s.Title))})
	return nil
}

// confirmWord is the last argument of /delete that deletes with no question.
const confirmWord = "confirm"

func cmdDelete(ctx context.Context, c *CommandCtx, args string) error {
	fields := strings.Fields(args)
	confirmed := len(fields) == 2 && fields[1] == confirmWord && isSessionID(fields[0])
	id := ""
	if confirmed {
		id = fields[0]
	} else {
		a := parseListArgs("delete", args)
		if a.ID == "" {
			r, err := c.listReply(ctx, listDelete, a, nowFunc())
			if err != nil {
				return err
			}
			c.send(r)
			return nil
		}
		id = a.ID
	}
	s, err := c.ownedOrReply(ctx, id)
	if s == nil || err != nil {
		return err
	}
	if !confirmed {
		n, err := c.messageCount(ctx, s.ID)
		if err != nil {
			return err
		}
		messages := fmt.Sprintf("This deletes %d messages. You cannot undo this.", n)
		if n == 1 {
			messages = "This deletes 1 message. You cannot undo this."
		}
		question := fmt.Sprintf("🗑 **Delete \"%s\"?**\n%s", sessionTitle(s.Title), messages)
		switch {
		case c.interactive():
			c.send(Reply{Text: question, Buttons: [][]Button{{
				{Text: "🗑 Delete", Data: "/delete " + s.ID + " " + confirmWord},
				{Text: "Cancel", Data: "cancel"},
			}}})
			return nil
		case c.Confirm == nil:
			c.send(Reply{Text: fmt.Sprintf("%s\nTo delete it, send: /delete %s %s", question, s.ID, confirmWord)})
			return nil
		case !c.Confirm(fmt.Sprintf("Delete %q? %s", plainTitle(s.Title), messages)):
			c.send(Reply{Text: "Not deleted."})
			return nil
		}
	}
	if err := c.store().Delete(ctx, s.ID); err != nil {
		return err
	}
	// The frozen prompt of a deleted session must not stay in memory.
	if ag := c.Deps.Agent; ag != nil && ag.Prompts != nil {
		ag.Prompts.Forget(s.ID)
	}
	if c.Deps.AfterDelete != nil {
		c.Deps.AfterDelete(s.ID)
	}
	if c.Session != nil && c.Session.ID == s.ID {
		c.Session = nil
	}
	c.send(Reply{Text: fmt.Sprintf("🗑 **Deleted \"%s\"**", sessionTitle(s.Title)), Edit: true})
	return nil
}

// forkFrom copies the session with the id of args, of any key, into the key of c, and
// makes the copy active. Only the dashboard calls it.
func forkFrom(ctx context.Context, c *CommandCtx, args string) error {
	fields := strings.Fields(args)
	if len(fields) < 2 || !isSessionID(fields[1]) {
		c.send(Reply{Text: forkFromUsage})
		return nil
	}
	id := fields[1]
	src, err := c.store().Get(ctx, id)
	if errors.Is(err, sessions.ErrNotFound) {
		c.send(Reply{Text: notFoundText(id)})
		return nil
	}
	if err != nil {
		return err
	}
	f, err := c.store().ForkInto(ctx, id, c.Key, "dashboard", "owner", strings.Join(fields[2:], " "))
	if err != nil {
		return err
	}
	// The copy gets no goal row.
	pauseOldGoal(ctx, c, c.Session)
	if err := c.store().SetActive(ctx, c.Key, f.ID); err != nil {
		return err
	}
	c.Session = f
	// The source session is of another key, so a /resume button cannot go back to it.
	c.send(Reply{Text: fmt.Sprintf("🍴 **Copied to \"%s\"**\nYou are in the copy now. \"%s\" did not change.",
		sessionTitle(f.Title), sessionTitle(src.Title))})
	return nil
}

func cmdFork(ctx context.Context, c *CommandCtx, args string) error {
	if f := strings.Fields(args); c.Source == "dashboard" && len(f) > 0 && f[0] == "from" {
		return forkFrom(ctx, c, args)
	}
	s, err := c.current(ctx)
	if err != nil {
		return err
	}
	f, err := c.store().Fork(ctx, s.ID, strings.Join(strings.Fields(args), " "))
	if err != nil {
		return err
	}
	// The fork gets no goal row.
	pauseOldGoal(ctx, c, s)
	if err := c.store().SetActive(ctx, c.Key, f.ID); err != nil {
		return err
	}
	c.Session = f
	text := fmt.Sprintf("🍴 **Copied to \"%s\"**\nYou are in the copy now. \"%s\" did not change.",
		sessionTitle(f.Title), sessionTitle(s.Title))
	if !c.interactive() {
		text += fmt.Sprintf("\nSend /resume %s to go back.", s.ID)
	}
	c.send(Reply{Text: text, Buttons: [][]Button{{
		{Text: "↩️ Back to \"" + buttonTitle(s.Title) + "\"", Data: "/resume " + s.ID},
	}}})
	return nil
}
