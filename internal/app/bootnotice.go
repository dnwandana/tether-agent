package app

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/telegram"
)

// LastVersionKey is the kv key of the version that the last gateway run reported.
const LastVersionKey = "gateway.last_version"

// restartNotifyMaxAge is the age after which a saved /restart chat gets no message.
const restartNotifyMaxAge = 10 * time.Minute

// defaultModesKey is the kv key that marks the notice of the approval modes as sent.
const defaultModesKey = "notice_default_modes"

// autoModeKey is the kv key that marks the notice of the change from full to auto as sent.
const autoModeKey = "notice_auto_mode"

// cliModesKey is the kv key that marks the line of the CLI about the approval modes as shown.
const cliModesKey = "notice_cli_modes"

// defaultModesNotice tells the owner about /mode auto and approvals.chat_mode.
const defaultModesNotice = "🧭 **Approval modes**\n" +
	"The CLI, the dashboard, and your private chat run in /mode auto. A command runs there with no question. " +
	"A check model blocks a dangerous command that you did not ask for. " +
	"A change of the config, the database, the secrets, or a program start still asks. Groups stay guarded.\n\n" +
	"To ask each time, send /mode guarded. To change the default, set approvals.chat_mode: guarded in config.yaml, then restart."

// autoModeNotice tells the owner that full mode is now auto mode.
const autoModeNotice = "🧭 **Full mode is now auto mode**\n" +
	"A protected path no longer gives a card each time. A check model allows or blocks the command, " +
	"and you get a message for each block. A change of the config, the database, the secrets, or a program start still asks. " +
	"Send /mode to see the modes."

// The notices for approvals.mode: off, where no check runs and no command asks.
const (
	defaultModesNoticeOff = "🧭 **Approval modes**\n" +
		"The CLI, the dashboard, and your private chat run in /mode auto. " +
		"A dangerous command runs there with no question and no check, because approvals.mode is off. " +
		"Hardline and human-only rules still apply."
	autoModeNoticeOff = "🧭 **Full mode is now auto mode**\n" +
		"A dangerous command runs with no question and no check, because approvals.mode is off. " +
		"Hardline and human-only rules still apply. Send /mode to see the modes."
)

// BootNotice tells the chats that the gateway is back. The chat that sent /restart can be a
// Telegram chat or the dashboard, and it gets one message. The home chat is Telegram only and
// gets one message when the version changed, or the rollback notice after the start script
// put the old binary back. A chat that is both gets only the first message. The function
// sends nothing to a channel that is off. A send error is logged. The two kv keys are
// updated in every case. The approval modes notices are their own messages to the private
// chat of the owner. The notice of the default modes goes out at each start until a send
// works, when approvals.chat_mode is auto. The notice of the change from full to auto goes
// out one time to an install that got the old default modes notice, when the default or a
// stored row reads as auto. A key of a notice is set after a send that worked, or with no
// text when the notice does not apply.
func (a *App) BootNotice(ctx context.Context, version string) {
	// channelOf returns the channel of source. Telegram counts only when telegram.enabled is
	// true, because a test or an old run can leave a channel in the map.
	channelOf := func(source string) (gateway.Channel, bool) {
		switch source {
		case "telegram":
			if !a.Cfg.Telegram.Enabled {
				return nil, false
			}
		case "dashboard":
		default:
			return nil, false
		}
		ch, ok := a.Gateway().Channels[source]
		return ch, ok
	}
	last, _, _ := a.DB.KVGet(ctx, LastVersionKey)
	changed := last != "" && last != version
	// The rollback record comes from the start script of the unit. Its notice goes to the
	// home chat also when the version did not change, and it replaces the "updated" line.
	rollback, rolled := a.rollbackNotice()

	var req gateway.Target
	var reqCh gateway.Channel
	haveReq := false
	if raw, ok, _ := a.DB.KVGet(ctx, RestartNotifyKey); ok {
		var n restartNotify
		if err := json.Unmarshal([]byte(raw), &n); err == nil && n.ChatID != "" {
			if c, ok := channelOf(n.Source); ok {
				reqCh = c
				req = gateway.Target{Source: n.Source, ChatID: n.ChatID, ThreadID: n.ThreadID}
				haveReq = time.Since(time.UnixMilli(n.At)) <= restartNotifyMaxAge
			}
		}
	}
	var home gateway.Target
	haveHome := false
	tgCh, tgOn := channelOf("telegram")
	if tgOn {
		home, haveHome = telegram.HomeTarget(ctx, a.DB, a.Cfg.Telegram, false)
	}

	send := func(ch gateway.Channel, to gateway.Target, text string) {
		if err := ch.Send(ctx, to, gateway.Outbound{Text: text}); err != nil {
			a.Log.Warn("gateway: cannot send the boot notice", "source", to.Source, "chat", to.ChatID, "err", err.Error())
		}
	}
	if haveReq {
		text := "♻ The gateway restarted. Your session continues."
		if changed {
			text = "♻ The gateway restarted on tether " + version + " (before: " + last + "). Your session continues."
		}
		send(reqCh, req, text)
	}
	switch {
	case rolled && haveHome:
		send(tgCh, home, rollback)
	case changed && haveHome && !(haveReq && sameChat(req, home)):
		send(tgCh, home, "♻ Tether updated from "+last+" to "+version+" and restarted.")
	}
	a.sendModesNotice(ctx)

	if _, err := a.DB.ExecContext(ctx, "DELETE FROM kv WHERE key=?", RestartNotifyKey); err != nil {
		a.Log.Warn("gateway: cannot clear the restart notice", "err", err.Error())
	}
	if err := a.DB.KVSet(ctx, LastVersionKey, version); err != nil {
		a.Log.Warn("gateway: cannot save the version", "err", err.Error())
	}
}

// sendModesNotice sends the notices of the approval modes to the owner, when they are due. It
// sets a key after a send that worked, or when the notice does not apply.
func (a *App) sendModesNotice(ctx context.Context) {
	setKey := func(key, warning string) {
		if err := a.DB.KVSet(ctx, key, "1"); err != nil {
			a.Log.Warn(warning, "err", err.Error())
		}
	}
	setDefaults := func() {
		setKey(defaultModesKey, "gateway: cannot save the default modes notice")
		setKey(autoModeKey, "gateway: cannot save the auto mode notice")
	}
	defaultText, autoText := defaultModesNotice, autoModeNotice
	if a.Cfg.Approvals.Mode == "off" {
		defaultText, autoText = defaultModesNoticeOff, autoModeNoticeOff
	}
	// A read error counts as a set key, so a broken DB does not send the notice at each start.
	_, ok, err := a.DB.KVGet(ctx, defaultModesKey)
	if err != nil {
		return
	}
	if !ok {
		// The text says that the private chats run in auto. It is false for another chat_mode.
		if security.NormalizeMode(a.Cfg.Approvals.ChatMode) != security.ModeAuto {
			setDefaults()
			return
		}
		err := a.sendOwnerText(ctx, defaultText)
		switch {
		case err == nil:
			setDefaults()
		case errors.Is(err, telegram.ErrNoOwnerChat):
			a.Log.Info(defaultText)
		default:
			a.Log.Warn("gateway: cannot send the approval modes notice", "err", err.Error())
		}
		return
	}
	if _, ok, err := a.DB.KVGet(ctx, autoModeKey); err != nil || ok {
		return
	}
	due := security.NormalizeMode(a.Cfg.Approvals.ChatMode) == security.ModeAuto
	if !due {
		ok, err := a.Gate.HasAutoScope(ctx)
		if err != nil {
			a.Log.Warn("gateway: cannot read the stored modes", "err", err.Error())
			return
		}
		due = ok
	}
	if !due {
		setKey(autoModeKey, "gateway: cannot save the auto mode notice")
		return
	}
	err = a.sendOwnerText(ctx, autoText)
	switch {
	case err == nil:
		setKey(autoModeKey, "gateway: cannot save the auto mode notice")
	case errors.Is(err, telegram.ErrNoOwnerChat):
		a.Log.Info(autoText)
	default:
		a.Log.Warn("gateway: cannot send the auto mode notice", "err", err.Error())
	}
}

// sendOwnerText sends text to the private chat of the owner, with the default send class. It
// returns telegram.ErrNoOwnerChat when the Telegram channel is off or no owner chat exists.
func (a *App) sendOwnerText(ctx context.Context, text string) error {
	if a.ownerSend != nil {
		return a.ownerSend(ctx, text)
	}
	if a.Telegram == nil {
		return telegram.ErrNoOwnerChat
	}
	return a.Telegram.SendOwnerReply(ctx, gateway.Reply{Text: text})
}

// sameChat reports whether two targets are the same channel, chat, and thread.
func sameChat(x, y gateway.Target) bool {
	return x.Source == y.Source && x.ChatID == y.ChatID && x.ThreadID == y.ThreadID
}
