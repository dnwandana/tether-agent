package telegram

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// APIError is an "ok": false reply from the Bot API.
type APIError struct {
	Code        int
	Description string
	RetryAfter  int
	// MigrateToChatID is the new chat id of a group that became a
	// supergroup. It is 0 for other errors.
	MigrateToChatID int64
}

func (e *APIError) Error() string {
	if e.MigrateToChatID != 0 {
		return fmt.Sprintf("telegram API error %d: the group chat moved to chat id %d. Put the new id in the config, then run /sethome in the new chat.", e.Code, e.MigrateToChatID)
	}
	return fmt.Sprintf("telegram API error %d: %s", e.Code, e.Description)
}

// floodError is a rate-limit reply with a wait that is too long to do inline.
type floodError struct{ RetryAfter time.Duration }

func (e *floodError) Error() string {
	return fmt.Sprintf("telegram flood control: retry after %s", e.RetryAfter)
}

// noWaitClient returns a copy of c for status and stream calls. On a
// rate-limit reply it waits once inline when the wait is 5 s or less. Else
// the call fails at once with a *floodError, so the caller can back off
// without a block (Hermes edit_message).
func noWaitClient(c *Client) *Client {
	cc := *c
	cc.inlineWaited = new(bool)
	return &cc
}

// floodWait reports whether err is a rate-limit error, and the wait.
func floodWait(err error) (time.Duration, bool) {
	if fe, ok := errors.AsType[*floodError](err); ok {
		return fe.RetryAfter, true
	}
	var ae *APIError
	if errors.As(err, &ae) && ae.Code == 429 {
		return time.Duration(ae.RetryAfter) * time.Second, true
	}
	return 0, false
}

// isNotModified reports whether err says that the new text equals the old
// text. That is not a failure.
func isNotModified(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && strings.Contains(strings.ToLower(ae.Description), "not modified")
}

// isMessageGone reports whether err says that the message to edit or to delete is not in
// the chat, for example because the user deleted it.
func isMessageGone(err error) bool {
	var ae *APIError
	if !errors.As(err, &ae) {
		return false
	}
	d := strings.ToLower(ae.Description)
	return strings.Contains(d, "message to edit not found") || strings.Contains(d, "message to delete not found")
}

// isTransient reports whether err is a network error and not a reply from
// Telegram. The next call can work.
func isTransient(err error) bool {
	var ae *APIError
	var fe *floodError
	var ph *paceHold
	return !errors.As(err, &ae) && !errors.As(err, &fe) && !errors.As(err, &ph)
}
