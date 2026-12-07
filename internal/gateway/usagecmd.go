package gateway

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/dnwandana/tether-agent/internal/obs"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// usageRange is one range of /usage: the argument and the button label.
type usageRange struct{ arg, label string }

// usageRanges are the ranges of /usage in button order. The header text of a range comes from
// obs.UsageRangeHead, not from the label, so that /usage and tether usage use the same words.
var usageRanges = []usageRange{{"today", "Today"}, {"7d", "7 days"}, {"30d", "30 days"}, {"all", "All"}, {"session", "Session"}}

// usageButtons returns the range buttons of /usage in two rows with a check mark on the
// current range. The first three ranges go in the first row, so that each label has space.
func usageButtons(current string) [][]Button {
	rows := [][]Button{nil, nil}
	for i, u := range usageRanges {
		label := u.label
		if u.arg == current {
			label = "✓ " + label
		}
		row := 0
		if i >= 3 {
			row = 1
		}
		rows[row] = append(rows[row], Button{Text: label, Data: "/usage " + u.arg})
	}
	return rows
}

// usageArgs returns the arguments of usageRanges in button order.
func usageArgs() []string {
	names := make([]string, len(usageRanges))
	for i, u := range usageRanges {
		names[i] = u.arg
	}
	return names
}

// memberUsageReply refuses a usage range to a member, because a range shows the totals of
// all chats.
const memberUsageReply = "⛔ Only the owner can see the usage of all chats. Send /usage session."

func cmdUsage(ctx context.Context, c *CommandCtx, args string) error {
	if c.Deps.Agent == nil || c.Deps.Agent.DB == nil {
		c.send(Reply{Text: "📊 **Usage is not available**"})
		return nil
	}
	scope := strings.ToLower(strings.TrimSpace(args))
	if scope == "" {
		scope = "today"
		if !c.Owner {
			scope = "session"
		}
	}
	if !c.Owner && scope != "session" {
		c.send(Reply{Text: memberUsageReply})
		return nil
	}
	var since time.Time
	var head string
	var session *sessions.Session
	if scope == "session" {
		s, err := c.current(ctx)
		if err != nil {
			return err
		}
		session = s
		head = fmt.Sprintf("📊 **Usage: this session, \"%s\"**", sessionTitle(s.Title))
	} else {
		var ok bool
		if since, ok = obs.UsageSince(scope, time.Now()); !ok {
			c.send(Reply{Text: fmt.Sprintf("⚠️ **Unknown range: %s**\nThe ranges are: %s.",
				EscapeMarkdown(scope), strings.Join(usageArgs(), ", "))})
			return nil
		}
		head = "📊 **Usage: " + obs.UsageRangeHead(scope) + " · all chats**"
	}
	sessionID := ""
	if session != nil {
		sessionID = session.ID
	}
	rows, compactions, err := obs.UsageReport(ctx, c.Deps.Agent.DB, since, sessionID)
	if err != nil {
		return err
	}
	r := Reply{Edit: args != ""}
	if c.interactive() && c.Owner {
		r.Buttons = usageButtons(scope)
	}
	// tail is the last line of a session report.
	tail := ""
	if session != nil {
		tail = fmt.Sprintf("Compactions: %d", compactions)
	}
	switch {
	case len(rows) == 0 && session != nil:
		unit := "compactions"
		if compactions == 1 {
			unit = "compaction"
		}
		r.Text = fmt.Sprintf("%s\nNo model calls yet. %d %s.", head, compactions, unit)
	case len(rows) == 0:
		r.Text = head + "\nNo model calls in this range."
	case !c.interactive():
		// The CLI keeps the wide table with the tok/s column.
		r.Text = head + "\n" + obs.FormatUsage(rows)
		if tail != "" {
			r.Text += "\n" + tail
		}
	default:
		// Telegram shows the narrow table in a fixed-width font only in a code block. A
		// line right after a Markdown table becomes a table row, so a blank line comes
		// before the tail of the rich message.
		r.Rich = head + "\n\n" + obs.FormatUsageMarkdown(rows)
		r.Text = head + "\n```\n" + obs.FormatUsageNarrow(rows) + "\n```"
		if tail != "" {
			r.Rich += "\n\n" + tail
			r.Text += "\n" + tail
		}
	}
	if !c.interactive() {
		// The CLI shows no buttons, so the last line names the ranges.
		r.Text += "\nRanges: /usage " + strings.Join(usageArgs(), "|")
	}
	c.send(r)
	return nil
}
