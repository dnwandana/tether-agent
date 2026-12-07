package gateway

import "github.com/dnwandana/tether-agent/internal/sessions"

// ScopeFor returns the scope of a chat or a topic: "cli" for the CLI, else
// "telegram:<chatID>:<threadID>", with "0" for an empty threadID. All users of a group topic
// share one scope.
func ScopeFor(source, chatID, threadID string) string {
	if source == "cli" {
		return "cli"
	}
	if threadID == "" {
		threadID = "0"
	}
	return source + ":" + chatID + ":" + threadID
}

// ScopePrefix returns the start of each mode scope of a chat: source:chat:. The trailing colon
// keeps chat -100 apart from chat -1001234.
func ScopePrefix(source, chatID string) string {
	return source + ":" + chatID + ":"
}

// ModeScope returns the scope of the chat or the topic of s. It reads Source, ChatID, and
// ThreadID, never the session key. The dashboard gives "dashboard", because it has one key.
// A nil session, a session with no chat, and a cron run give "".
func ModeScope(s *sessions.Session) string {
	switch {
	case s == nil:
		return ""
	case s.Source == "cli":
		return "cli"
	case s.Source == "dashboard":
		return "dashboard"
	case s.Source == "telegram" && s.ChatID != "":
		return ScopeFor(s.Source, s.ChatID, s.ThreadID)
	}
	return ""
}
