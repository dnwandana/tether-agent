package setup

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/dnwandana/tether-agent/internal/app"
	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/telegram"
)

// checkTelegram calls getMe when Telegram is on.
func (d *Doctor) checkTelegram(ctx context.Context, cfg *config.Config) Check {
	c := Check{Name: "telegram", Status: StatusOK}
	tg := cfg.Telegram
	if !tg.Enabled {
		c.Detail = "disabled (telegram.enabled is false)"
		return c
	}
	if strings.TrimSpace(tg.BotToken) == "" {
		c.Status, c.Detail = StatusFail, "telegram.enabled is true, but no bot token is set"
		c.Next = "set TELEGRAM_BOT_TOKEN in .env, or run tether setup"
		return c
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(cfg.Doctor.CheckTimeoutS)*time.Second)
	defer cancel()
	cl := &telegram.Client{Token: tg.BotToken, BaseURL: d.TelegramBase, HC: d.hc()}
	me, err := cl.GetMe(ctx)
	if err != nil {
		c.Status, c.Detail = StatusFail, "getMe failed: "+err.Error()
		c.Next = "check the bot token with @BotFather, then set TELEGRAM_BOT_TOKEN in .env"
		return c
	}
	if needsAllGroupMessages(tg) && !me.CanReadAllGroupMessages {
		c.Status = StatusWarn
		c.Detail = "getMe works for @" + me.Username + ", but privacy mode is on. In a group, the bot gets only commands and mentions, but the config needs every group message."
		c.Next = "turn off privacy mode with /setprivacy in @BotFather, then remove the bot from each group and add it again"
		return c
	}
	c.Detail = "getMe works for @" + me.Username
	return c
}

// checkPendingUpdates reads pending_update_count. One reading over 0 is normal, because a
// message can arrive during the check. It warns when a second reading, 5 s later, is also over
// 0 and a gateway heartbeat is under 2 minutes old.
func (d *Doctor) checkPendingUpdates(ctx context.Context, cfg *config.Config, sdb *db.DB, now time.Time) Check {
	c := Check{Name: "telegram updates", Status: StatusOK}
	cl := &telegram.Client{Token: cfg.Telegram.BotToken, BaseURL: d.TelegramBase, HC: d.hc()}
	read := func() (int, error) {
		rctx, cancel := context.WithTimeout(ctx, time.Duration(cfg.Doctor.CheckTimeoutS)*time.Second)
		defer cancel()
		w, err := cl.GetWebhookInfo(rctx)
		return w.PendingUpdateCount, err
	}
	fail := func(err error) Check {
		c.Status, c.Detail = StatusWarn, "getWebhookInfo failed: "+err.Error()
		c.Next = "check the network and the bot token, then run tether doctor again"
		return c
	}
	first, err := read()
	if err != nil {
		return fail(err)
	}
	c.Detail = "pending_update_count " + strconv.Itoa(first)
	if first == 0 {
		return c
	}
	at, ok := gatewayAliveAt(ctx, sdb)
	if !ok || now.Sub(at) >= aliveWindow {
		c.Detail += "; no gateway runs, so the updates wait for its start"
		return c
	}
	if d.wait(ctx, pendingRecheck) != nil {
		return c
	}
	second, err := read()
	if err != nil {
		return fail(err)
	}
	c.Detail = "pending_update_count " + strconv.Itoa(second)
	if second == 0 {
		return c
	}
	c.Status = StatusWarn
	c.Detail += " in two readings 5 s apart, and the gateway runs"
	c.Next = `check the gateway log for "update ids restarted" and "getUpdates failed", then restart the gateway`
	return c
}

// gatewayAliveAt returns the last heartbeat of a gateway in sdb.
func gatewayAliveAt(ctx context.Context, sdb *db.DB) (time.Time, bool) {
	if sdb == nil {
		return time.Time{}, false
	}
	return app.AliveAt(ctx, sdb)
}

// wait waits for w, or until ctx ends.
func (d *Doctor) wait(ctx context.Context, w time.Duration) error {
	if d.sleep != nil {
		return d.sleep(ctx, w)
	}
	t := time.NewTimer(w)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// needsAllGroupMessages reports whether the config needs the plain group messages that
// BotFather privacy mode blocks. A text that matches a mention pattern is plain text, not a
// mention, so privacy mode also blocks it.
func needsAllGroupMessages(tg config.TelegramConfig) bool {
	return !tg.RequireMention || len(tg.FreeResponseChats) > 0 ||
		tg.ObserveUnmentionedGroupMessages || len(tg.MentionPatterns) > 0
}
