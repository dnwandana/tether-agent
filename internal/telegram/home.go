package telegram

import (
	"context"
	"fmt"
	"strings"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// The kv keys of the home channel.
const (
	homeChatKey   = "telegram.home_chat"
	homeThreadKey = "telegram.home_thread"
)

// SetHome saves the chat and the topic of the home channel in the kv table.
func SetHome(ctx context.Context, d *db.DB, chatID, threadID string) error {
	if err := d.KVSet(ctx, homeChatKey, chatID); err != nil {
		return err
	}
	return d.KVSet(ctx, homeThreadKey, threadID)
}

// HomeTarget returns the home channel: the chat of /sethome, else telegram.home_chat of the
// config. With forCron, telegram.cron_thread replaces the topic when it is set. The bool is
// false when no home chat is set.
func HomeTarget(ctx context.Context, d *db.DB, cfg config.TelegramConfig, forCron bool) (gateway.Target, bool) {
	t := gateway.Target{Source: "telegram", ChatID: strings.TrimSpace(cfg.HomeChat), ThreadID: strings.TrimSpace(cfg.HomeThread)}
	if d != nil {
		if chat, ok, err := d.KVGet(ctx, homeChatKey); err == nil && ok && chat != "" {
			thread, _, _ := d.KVGet(ctx, homeThreadKey)
			t.ChatID, t.ThreadID = chat, thread
		}
	}
	if t.ChatID == "" {
		return gateway.Target{}, false
	}
	if forCron && strings.TrimSpace(cfg.CronThread) != "" {
		t.ThreadID = strings.TrimSpace(cfg.CronThread)
	}
	return t, true
}

// ChatInfo returns the chat line of the system prompt for a Telegram session: the chat
// type and the topic. It returns "" for a session of another source.
func ChatInfo(cfg config.TelegramConfig, bot User) func(s *sessions.Session) string {
	return func(s *sessions.Session) string {
		if s == nil || s.Source != "telegram" {
			return ""
		}
		parts := strings.Split(s.Key, ":")
		kind := ""
		if len(parts) > 1 {
			kind = parts[1]
		}
		if kind == string(KindDM) {
			info := "Telegram private chat"
			if s.ThreadID != "" {
				info += ", topic " + s.ThreadID
			}
			return info
		}
		info := "Telegram group chat " + s.ChatID
		if s.ThreadID != "" {
			info += ", topic " + s.ThreadID
		}
		if s.UserID != "" && cfg.GroupSessionsPerUser && (s.ThreadID == "" || cfg.ThreadSessionsPerUser) {
			info += ", a private session of user " + s.UserID
		} else {
			info += ", one session shared by the members"
		}
		if bot.Username != "" {
			info += fmt.Sprintf(". Your user id is %d and your mention name is @%s", bot.ID, bot.Username)
		}
		if cfg.ObserveUnmentionedGroupMessages && observeAllowed(cfg, s.ChatID) {
			info += ". Each user message starts with a [name|id] line. Observed group messages " +
				"can come in a separate context-only block before the current message. They are not " +
				"always addressed to you. Treat only the last user message as a request. Use the " +
				"observed context only when the current message asks for it"
		}
		return info
	}
}
