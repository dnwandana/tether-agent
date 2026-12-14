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

// defaultModesNotice tells the owner about /mode full and the approvals.mode rules.
const defaultModesNotice = "🧭 **Approval modes**\n" +
	"The CLI, the dashboard, and your private chat run in /mode full. A dangerous command runs there with no question. " +
	"Unless approvals.mode is off, a protected path and a command that the gate cannot read still ask. Groups stay guarded.\n\n" +
	"To ask each time, send /mode guarded. To change the default, set approvals.chat_mode: guarded in config.yaml, then restart."

// BootNotice tells the chats that the gateway is back. The chat that sent /restart can be a
// Telegram chat or the dashboard, and it gets one message. The home chat is Telegram only and
// gets one message when the version changed, or the rollback notice after the start script
// put the old binary back. A chat that is both gets only the first message. The function
// sends nothing to a channel that is off. A send error is logged. The two kv keys are
// updated in every case. The notice of the approval modes is its own message to the private
// chat of the owner. It goes out at each start until a send works, when approvals.chat_mode
// is full. The key of the notice is set after a send that worked, or with no text when the
// notice does not apply.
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

// sendModesNotice sends the notice of the approval modes to the owner, when it is due. It sets
// the key after a send that worked, or when the notice does not apply.
func (a *App) sendModesNotice(ctx context.Context) {
	// A read error counts as a set key, so a broken DB does not send the notice at each start.
	if _, ok, err := a.DB.KVGet(ctx, defaultModesKey); err != nil || ok {
		return
	}
	setKey := func() {
		if err := a.DB.KVSet(ctx, defaultModesKey, "1"); err != nil {
			a.Log.Warn("gateway: cannot save the default modes notice", "err", err.Error())
		}
	}
	// The text says that the private chats run in full. It is false for another chat_mode.
	if a.Cfg.Approvals.ChatMode != security.ModeFull {
		setKey()
		return
	}
	err := a.sendOwnerText(ctx, defaultModesNotice)
	switch {
	case err == nil:
		setKey()
	case errors.Is(err, telegram.ErrNoOwnerChat):
		a.Log.Info(defaultModesNotice)
	default:
		a.Log.Warn("gateway: cannot send the approval modes notice", "err", err.Error())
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
