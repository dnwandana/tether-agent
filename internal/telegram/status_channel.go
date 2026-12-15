package telegram

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/gateway"
)

// statusTarget is the parsed place of a status message.
type statusTarget struct {
	chatID int64
	thread int
}

// statusTarget checks the tool_progress mode and parses the chat and the thread of to.
// It returns agent.ErrStatusOff when the mode is "off". An empty mode counts as "all".
func (ch *Channel) statusTarget(to gateway.Target) (statusTarget, error) {
	if ch.Cfg.ToolProgress == "off" {
		return statusTarget{}, agent.ErrStatusOff
	}
	chatID, err := strconv.ParseInt(to.ChatID, 10, 64)
	if err != nil {
		return statusTarget{}, fmt.Errorf("telegram status: the chat id %q is not a number", to.ChatID)
	}
	thread, _ := ThreadParam(to.ThreadID, false)
	return statusTarget{chatID: chatID, thread: thread}, nil
}

// statusRef parses the message id that SendStatus returned.
func statusRef(ref string) (int, error) {
	id, err := strconv.Atoi(ref)
	if err != nil {
		return 0, fmt.Errorf("telegram status: the message id %q is not a number", ref)
	}
	return id, nil
}

// statusErr maps the error of a status call to the errors that the batch knows. A pace hold
// and a flood wait mean "try later". A deleted message and a 4xx error mean "stop the
// notice". Another error, for example a network error or a 5xx error, goes back as it is.
func statusErr(err error) error {
	switch {
	case err == nil, isNotModified(err):
		return nil
	case isHeld(err):
		return agent.ErrStatusHeld
	case isMessageGone(err):
		return agent.ErrStatusOff
	}
	if ae, ok := errors.AsType[*APIError](err); ok && ae.Code >= 400 && ae.Code < 500 {
		return agent.ErrStatusOff
	}
	return err
}

// isHeld reports whether err is a pace hold or a flood wait.
func isHeld(err error) bool {
	if _, ok := isPaceHold(err); ok {
		return true
	}
	_, ok := floodWait(err)
	return ok
}

// holdOf returns the wait of a pace hold or a flood wait.
func holdOf(err error) (time.Duration, bool) {
	if w, ok := isPaceHold(err); ok {
		return w, true
	}
	return floodWait(err)
}

// SendStatus sends the status message of a background batch with no sound. It returns the
// message id as the ref.
func (ch *Channel) SendStatus(ctx context.Context, to gateway.Target, text string) (string, error) {
	t, err := ch.statusTarget(to)
	if err != nil {
		return "", err
	}
	m, err := interimClient(ch.C).SendMessage(ctx, SendMessageParams{
		ChatID:              t.chatID,
		MessageThreadID:     t.thread,
		Text:                text,
		DisableNotification: true,
	})
	if err := statusErr(err); err != nil {
		return "", err
	}
	return strconv.Itoa(m.MessageID), nil
}

// EditStatus replaces the text of the status message that ref names.
func (ch *Channel) EditStatus(ctx context.Context, to gateway.Target, ref, text string) error {
	t, err := ch.statusTarget(to)
	if err != nil {
		return err
	}
	id, err := statusRef(ref)
	if err != nil {
		return err
	}
	_, err = interimClient(ch.C).EditMessageText(ctx, EditMessageTextParams{ChatID: t.chatID, MessageID: id, Text: text})
	return statusErr(err)
}

// EndStatus ends the status message. With cleanup_progress and BatchEndDone it deletes the
// message. Else, or when Telegram refuses the delete, it edits the message to the end text.
// A pace hold or a flood wait makes it wait and try again. It returns agent.ErrStatusHeld when
// the hold ends after the deadline of ctx.
func (ch *Channel) EndStatus(ctx context.Context, to gateway.Target, ref, text string, end agent.BatchEnd) error {
	t, err := ch.statusTarget(to)
	if err != nil {
		return err
	}
	id, err := statusRef(ref)
	if err != nil {
		return err
	}
	c := interimClient(ch.C)
	del := ch.Cfg.CleanupProgress && end == agent.BatchEndDone
	for {
		if del {
			err = c.DeleteMessage(ctx, t.chatID, id)
			if isMessageGone(err) {
				return nil
			}
			// A message that Telegram does not delete keeps the running text, so show the
			// end text in its place.
			if ae, ok := errors.AsType[*APIError](err); ok && ae.Code >= 400 && ae.Code < 500 && !isHeld(err) {
				del = false
				continue
			}
		} else {
			_, err = c.EditMessageText(ctx, EditMessageTextParams{ChatID: t.chatID, MessageID: id, Text: text})
		}
		hold, held := holdOf(err)
		if !held {
			return statusErr(err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		hold = max(hold, time.Second)
		// A hold that ends after the deadline cannot land, so do not wait for it.
		if dl, ok := ctx.Deadline(); ok && time.Until(dl) < hold {
			return agent.ErrStatusHeld
		}
		if err := ch.C.wait(ctx, hold); err != nil {
			return err
		}
	}
}
