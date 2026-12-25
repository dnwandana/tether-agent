package telegram

import (
	"context"
	"slices"
	"strconv"
	"time"
)

// memberCheckTTL is the time that ChatHasMember keeps the result of a chat.
const memberCheckTTL = 10 * time.Minute

// memberCheck is the kept result of ChatHasMember for one chat.
type memberCheck struct {
	at  time.Time
	has bool
}

// ChatHasMember reports whether a chat has a user who is not an owner. The count of the
// users of the chat is used, because a text in the chat reaches each user. An API error gives
// true, because the safe place for a card is the private chat.
func (ch *Channel) ChatHasMember(ctx context.Context, chatID int64) bool {
	if chatID > 0 {
		return false
	}
	allowed, group := trimmed(ch.Cfg.AllowedUsers), trimmed(ch.Cfg.GroupAllowedUsers)
	if ch.Cfg.AllowAllUsers || slices.Contains(allowed, "*") || slices.Contains(group, "*") {
		return false
	}
	ch.memberMu.Lock()
	seen, ok := ch.memberSeen[chatID]
	ch.memberMu.Unlock()
	if ok && time.Since(seen.at) < memberCheckTTL {
		return seen.has
	}
	has := ch.countMember(ctx, chatID, allowed, group)
	ch.memberMu.Lock()
	if ch.memberSeen == nil {
		ch.memberSeen = map[int64]memberCheck{}
	}
	ch.memberSeen[chatID] = memberCheck{at: time.Now(), has: has}
	ch.memberMu.Unlock()
	return has
}

// countMember asks the Bot API for the users of a chat and the owners among them.
func (ch *Channel) countMember(ctx context.Context, chatID int64, allowed, group []string) bool {
	var n int
	if err := ch.C.Call(ctx, "getChatMemberCount", map[string]any{"chat_id": chatID}, &n); err != nil {
		ch.logger().Debug("telegram: cannot count the chat members", "chat", chatID, "err", err.Error())
		return true
	}
	var owners []int64
	add := func(id int64) {
		if id > 0 && !slices.Contains(owners, id) {
			owners = append(owners, id)
		}
	}
	for _, s := range slices.Concat(allowed, group) {
		if id, err := strconv.ParseInt(s, 10, 64); err == nil {
			add(id)
		}
	}
	paired, _ := ch.pairedUserIDs(ctx)
	for _, id := range paired {
		add(id)
	}
	inChat := 0
	for _, id := range owners {
		var m struct {
			Status   string `json:"status"`
			IsMember bool   `json:"is_member"`
		}
		err := ch.C.Call(ctx, "getChatMember", map[string]any{"chat_id": chatID, "user_id": id}, &m)
		if err != nil {
			ch.logger().Debug("telegram: cannot read a chat member", "chat", chatID, "err", err.Error())
			return true
		}
		switch m.Status {
		case "creator", "administrator", "member":
			inChat++
		case "restricted":
			if m.IsMember {
				inChat++
			}
		}
	}
	// n - 1 leaves out the bot.
	return n-1 > inChat
}
