package gateway

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/obs"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

const (
	// traceTools is the number of tools that the reply shows.
	traceTools = 5
	// traceTitleRunes is the length of the user text in the title line.
	traceTitleRunes = 40
	// traceNameRunes is the width of the name column of a tool line.
	traceNameRunes = 13
)

func init() {
	Register(Command{Name: "trace", Help: "Show the time, the cost, and the slowest tools of the last turn: /trace [N]",
		Run: cmdTrace, WhileBusy: true})
}

// cmdTrace replies with the trace of one finished turn of the current session. It only reads.
func cmdTrace(ctx context.Context, c *CommandCtx, args string) error {
	n := 1
	if a := strings.TrimSpace(args); a != "" {
		v, err := strconv.Atoi(a)
		if err != nil || v < 1 {
			c.send(Reply{Text: "⚠️ **Unknown argument: " + EscapeMarkdown(a) + "**\n" +
				"Send /trace for the last turn, or /trace <n> for an earlier turn."})
			return nil
		}
		n = v
	}
	none := "No finished turn in this session yet."
	sess := c.Session
	if sess == nil {
		s, err := c.store().Active(ctx, c.Key)
		if err != nil {
			return err
		}
		sess = s
	}
	if sess == nil {
		c.send(Reply{Text: none})
		return nil
	}
	markers, err := c.store().Markers(ctx)
	if err != nil {
		return err
	}
	running := false
	for _, m := range markers {
		if m.SessionKey == c.Key && m.SessionID == sess.ID {
			running = true
			break
		}
	}
	tr, err := c.store().Trace(ctx, sess.ID, n, running)
	if errors.Is(err, sessions.ErrNoTurn) {
		if n == 1 {
			c.send(Reply{Text: none})
			return nil
		}
		c.send(Reply{Text: fmt.Sprintf("This session has fewer than %d finished turns.", n)})
		return nil
	}
	if err != nil {
		return err
	}
	c.send(Reply{Text: traceReply(tr, n)})
	return nil
}

// traceReply returns the head line, the title line, and the block in a code fence.
func traceReply(tr sessions.Trace, back int) string {
	head := "Last turn"
	if back != 1 {
		head = fmt.Sprintf("Turn %d from the end", back)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "🔍 **%s · %s · $%.2f**\n", head, obs.FormatElapsed(tr.End.Sub(tr.Start)), tr.Cost)
	fmt.Fprintf(&b, "\"%s\"\n```\n", EscapeMarkdown(traceTitle(tr.UserText)))
	fmt.Fprintln(&b, tracePartLine("model", tr.Model.Count, "call", "calls", tr.Model.Time, tr.Model.Cost))
	if tr.Subagents.Count > 0 {
		fmt.Fprintln(&b, tracePartLine("subagents", tr.Subagents.Count, "run", "runs", tr.Subagents.Time, tr.Subagents.Cost))
	}
	if tr.Reviews.Count > 0 {
		fmt.Fprintln(&b, tracePartLine("reviews", tr.Reviews.Count, "run", "runs", tr.Reviews.Time, tr.Reviews.Cost))
	}
	// The script line is part of the tools block. A turn whose only script has no tool row
	// still gets the header.
	if len(tr.Tools) > 0 || tr.Script.Calls > 0 {
		if tr.NoTimes {
			b.WriteString("tools (time: no data)\n")
		} else {
			b.WriteString("tools (slowest)\n")
		}
		for i, t := range tr.Tools {
			if i == traceTools {
				break
			}
			fmt.Fprintln(&b, traceToolLine(t, tr.NoTimes))
		}
	}
	if tr.Script.Calls > 0 {
		unit := "calls"
		if tr.Script.Calls == 1 {
			unit = "call"
		}
		fmt.Fprintf(&b, "  script: %d %s, %d failed\n", tr.Script.Calls, unit, tr.Script.Failed)
	}
	if len(tr.Approvals) > 0 {
		type part struct {
			src string
			n   int
		}
		parts := make([]part, 0, len(tr.Approvals))
		for s, n := range tr.Approvals {
			parts = append(parts, part{s, n})
		}
		sort.Slice(parts, func(i, j int) bool {
			if parts[i].n != parts[j].n {
				return parts[i].n > parts[j].n
			}
			return parts[i].src < parts[j].src
		})
		out := make([]string, len(parts))
		for i, p := range parts {
			out[i] = fmt.Sprintf("%d by %s", p.n, strings.ReplaceAll(p.src, "-", " "))
		}
		fmt.Fprintf(&b, "approvals: %s\n", strings.Join(out, ", "))
	}
	b.WriteString("```")
	return b.String()
}

// tracePartLine returns one line of a model, subagent, or review part. The widths add up to 34.
func tracePartLine(label string, n int, one, many string, d time.Duration, cost float64) string {
	unit := many
	if n == 1 {
		unit = one
	}
	t := "—"
	if d > 0 {
		t = obs.FormatElapsed(d)
	}
	return tracePadRight(label, 9) + tracePadLeft(strconv.Itoa(n), 4) + " " + tracePadRight(unit, 5) +
		tracePadLeft(t, 7) + tracePadLeft(fmt.Sprintf("$%.2f", cost), 8)
}

// traceToolLine returns one line of the tool list. The widths add up to 34.
func traceToolLine(t sessions.TraceTool, noTimes bool) string {
	name := t.Name
	if utf8.RuneCountInString(name) > traceNameRunes {
		name = string([]rune(name)[:traceNameRunes-1]) + "…"
	}
	errs := strings.Repeat(" ", 6)
	if t.Errors > 0 {
		errs = tracePadLeft(strconv.Itoa(t.Errors), 4) + " ✗"
	}
	line := tracePadRight(name, traceNameRunes) + tracePadLeft("×"+strconv.Itoa(t.Count), 5) + errs
	if noTimes {
		return strings.TrimRight(line, " ")
	}
	return line + tracePadLeft(obs.FormatElapsed(t.Time), 10)
}

// traceTitle returns the start of the owner words of a user row, cut at 40 runes.
func traceTitle(text string) string {
	s := strings.TrimSpace(agent.OwnerWords(text))
	if s == "" {
		s = strings.TrimSpace(text)
	}
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if r := []rune(s); len(r) > traceTitleRunes {
		s = string(r[:traceTitleRunes-1]) + "…"
	}
	return s
}

func tracePadRight(s string, w int) string {
	return s + strings.Repeat(" ", max(0, w-utf8.RuneCountInString(s)))
}

func tracePadLeft(s string, w int) string {
	return strings.Repeat(" ", max(0, w-utf8.RuneCountInString(s))) + s
}
