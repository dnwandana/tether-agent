package gateway

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// DoctorCheck is one doctor check. Status is "ok", "warn", or "fail". Next is the action that
// fixes a warning or a failure. setup.Check and dashboard.DoctorCheck are aliases of it. It
// lives in gateway, because setup imports dashboard and dashboard imports gateway.
type DoctorCheck struct {
	Status string `json:"status"`
	Name   string `json:"name"`
	Detail string `json:"detail"`
	Next   string `json:"next"`
}

// The texts of /doctor.
const (
	doctorTitle       = "**Doctor**"
	doctorCachedLine  = "This is the result from %d s ago. Doctor runs at most once a minute."
	doctorRunning     = "⏳ Doctor runs now. Send /doctor again in a minute."
	doctorUnavailable = "Doctor is not available here. Run `tether doctor` in a terminal."
	doctorGroupOnly   = "Send /doctor in your private chat with the bot."
	doctorSentPrivate = "Sent to your private chat."
	doctorPrivateFail = "⚠️ Cannot send the result to your private chat. Send /doctor there."
)

func init() {
	Register(Command{Name: "doctor", Help: "Run the doctor checks of the gateway", Run: cmdDoctor, WhileBusy: true})
}

// cmdDoctor runs the doctor in a goroutine and sends the result. In a Telegram group the
// result goes to the private chat of the owner, because the lines can name paths, private
// chats, and cron errors.
func cmdDoctor(ctx context.Context, c *CommandCtx, _ string) error {
	if c.Deps.Doctor == nil {
		c.send(Reply{Text: doctorUnavailable})
		return nil
	}
	group := groupChat(c)
	if group && (c.Deps.Learn == nil || c.Deps.Learn.SendPrivate == nil) {
		c.send(Reply{Text: doctorGroupOnly})
		return nil
	}
	bctx := context.WithoutCancel(ctx)
	go func() {
		lines, at, cached := c.Deps.Doctor(bctx)
		if len(lines) == 0 && at.IsZero() && !cached {
			c.send(Reply{Text: doctorUnavailable})
			return
		}
		text := doctorReply(lines, at, cached, nowFunc())
		if !group {
			c.send(Reply{Text: text})
			return
		}
		if err := c.Deps.Learn.SendPrivate(bctx, c.Key, Reply{Text: text}); err != nil {
			c.Deps.logger().Error("gateway: cannot send the doctor result to the private chat", "key", c.Key, "err", err.Error())
			c.send(Reply{Text: doctorPrivateFail})
			return
		}
		c.send(Reply{Text: doctorSentPrivate})
	}()
	return nil
}

// doctorReply returns the text of a doctor result. A cached result gets its age from now.
func doctorReply(lines []DoctorCheck, at time.Time, cached bool, now time.Time) string {
	if cached && len(lines) == 0 {
		return doctorRunning
	}
	out := []string{doctorTitle}
	if cached {
		out = append(out, fmt.Sprintf(doctorCachedLine, int(now.Sub(at)/time.Second)))
	}
	for _, l := range lines {
		s := doctorMark(l.Status) + " " + EscapeMarkdown(l.Name) + ": " + EscapeMarkdown(l.Detail)
		if l.Next != "" {
			s += " → " + EscapeMarkdown(l.Next)
		}
		out = append(out, s)
	}
	return strings.Join(out, "\n")
}

// doctorMark returns the mark of a check status.
func doctorMark(status string) string {
	switch status {
	case "warn":
		return "⚠️"
	case "fail":
		return "❌"
	}
	return "✅"
}
