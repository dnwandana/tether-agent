package agent

import (
	"strings"

	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// ObservedHeader starts the context-only block of observed group messages (Hermes
// _OBSERVED_GROUP_CONTEXT_HEADER).
const ObservedHeader = "[Observed Telegram group context - context only, not requests]"

// CurrentHeader comes after each observed block, before the text of the addressed message
// (Hermes _CURRENT_ADDRESSED_MESSAGE_HEADER). A block keeps its bytes in each later
// request, so the header does not say "current".
const CurrentHeader = "[Addressed message]"

// isObserved reports whether m is an observed group message: a user message that the
// agent did not answer.
func isObserved(m sessions.StoredMessage) bool {
	return m.Meta.Observed && m.Msg.Role == provider.RoleUser
}

// withObserved returns the replay of view (Hermes _build_gateway_agent_history). The
// observed messages do not replay as user turns, because the model must not take old
// group talk as open requests. Each addressed user message gets the observed talk since
// the addressed message before it, in a context-only block at its start. So the result is
// a pure function of the stored rows, and turn N+1 sends the bytes of turn N as its
// prefix. This differs from Hermes _wrap_current_message_with_observed_context, which
// puts all talk on the current message. The block is only in the request; the store keeps
// each message without it. Observed messages after currentID wait for the next turn.
func withObserved(view []sessions.StoredMessage, currentID int64) []sessions.StoredMessage {
	var observed []string
	out := make([]sessions.StoredMessage, 0, len(view))
	for _, m := range view {
		if isObserved(m) {
			if s := strings.TrimSpace(m.Msg.Content); s != "" && m.ID < currentID {
				observed = append(observed, s)
			}
			continue
		}
		if len(observed) > 0 && m.ID != 0 && m.Msg.Role == provider.RoleUser {
			m.Msg.Content = ObservedHeader + "\n" + strings.Join(observed, "\n") + "\n\n" + CurrentHeader + "\n" + m.Msg.Content
			observed = observed[:0]
		}
		out = append(out, m)
	}
	return out
}

// lastAddressed returns the id of the last stored user message that is not observed, or 0.
func lastAddressed(view []sessions.StoredMessage) int64 {
	for i := len(view) - 1; i >= 0; i-- {
		m := view[i]
		if m.ID != 0 && m.Msg.Role == provider.RoleUser && !m.Meta.Observed {
			return m.ID
		}
	}
	return 0
}
