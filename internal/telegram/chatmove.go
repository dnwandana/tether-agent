package telegram

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/dnwandana/tether-agent/internal/gateway"
)

// logServiceEvent writes one log line for a service event that concerns the bot. It changes
// no state except the /mode rows of the chat that moves, because only Telegram sends a
// migration message, and only in the chat that moves. Any person can add the bot to a group
// and send the other events, so they only log. handleUpdate always goes on to Gate after it, and Gate drops the event as
// no_content. A message with MigrateFromChatID writes no line, because the
// MigrateToChatID message gives the same facts.
func (ch *Channel) logServiceEvent(ctx context.Context, m Message, n Normalized) {
	switch {
	case m.MigrateToChatID != 0:
		newID := strconv.FormatInt(m.MigrateToChatID, 10)
		if places := ch.oldIDPlaces(ctx, n.ChatID); len(places) > 0 {
			ch.logger().Warn("telegram: the group chat moved to a new chat id. Put the new id in the config.",
				"old_chat", n.ChatID, "new_chat", newID, "old_id_in", strings.Join(places, ", "))
		} else {
			ch.logger().Info("telegram: the group chat moved to a new chat id",
				"old_chat", n.ChatID, "new_chat", newID)
		}
		ch.moveChatModes(ctx, n.ChatID, newID)
	case slices.ContainsFunc(m.NewChatMembers, func(u User) bool { return u.ID == ch.Bot.ID }):
		ch.logger().Info("telegram: the bot was added to a group",
			"chat", n.ChatID, "title", m.Chat.Title, "by", n.UserID)
	case m.LeftChatMember != nil && m.LeftChatMember.ID == ch.Bot.ID:
		ch.logger().Info("telegram: the bot was removed from a group",
			"chat", n.ChatID, "title", m.Chat.Title, "by", n.UserID)
	}
}

// oldIDPlaces returns the names of the places that hold oldID, in a fixed order. The
// operator must put the new chat id in each of these places after a migration.
func (ch *Channel) oldIDPlaces(ctx context.Context, oldID string) []string {
	var places []string
	for _, l := range []struct {
		name string
		list []string
	}{
		{"allowed_chats", ch.Cfg.AllowedChats},
		{"free_response_chats", ch.Cfg.FreeResponseChats},
		{"group_allowed_chats", ch.Cfg.GroupAllowedChats},
	} {
		if inList(l.list, oldID) {
			places = append(places, l.name)
		}
	}
	if strings.TrimSpace(ch.Cfg.HomeChat) == oldID {
		places = append(places, "home_chat")
	}
	if ch.DB != nil {
		if chat, ok, err := ch.DB.KVGet(ctx, homeChatKey); err == nil && ok && chat == oldID {
			places = append(places, "home channel")
		}
	}
	if ch.CronChats != nil {
		if chats, err := ch.CronChats(ctx); err == nil && slices.Contains(chats, oldID) {
			places = append(places, "cron jobs")
		}
	}
	return places
}

// moveChatModes moves the chat modes of the old chat id to the new chat id through the
// MoveModes hook. A failed move writes a warning. With no hook, it does nothing.
func (ch *Channel) moveChatModes(ctx context.Context, oldID, newID string) {
	if ch.MoveModes == nil {
		return
	}
	n, err := ch.MoveModes(ctx, gateway.ScopePrefix("telegram", oldID), gateway.ScopePrefix("telegram", newID))
	if err != nil {
		ch.logger().Warn("telegram: cannot move the chat modes to the new chat id",
			"old_chat", oldID, "new_chat", newID, "err", err.Error())
		return
	}
	if n > 0 {
		ch.logger().Info("telegram: the chat modes now use the new chat id",
			"old_chat", oldID, "new_chat", newID, "rows", n)
	}
}
