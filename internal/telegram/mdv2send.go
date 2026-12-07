package telegram

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
)

// editStep is one try of editMDV2: the text, its parse mode, and the op name
// that the fallback log line shows when the try fails.
type editStep struct{ text, parseMode, op string }

// isBadRequest reports whether Telegram rejected the request with HTTP 400,
// for example for MarkdownV2 entities that do not parse, or for a text that
// the escapes made too long.
func isBadRequest(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Code == 400
}

// logPlainFallback records that Telegram rejected MarkdownV2 text and that the
// text went out as plain text. part is 1-based. The line has no part field when
// parts is less than 2. Do not give the message text to this function.
func logPlainFallback(log *slog.Logger, op string, chatID int64, threadID string, part, parts int, err error) {
	attrs := []any{"op", op, "chat", chatID}
	if threadID != "" {
		attrs = append(attrs, "thread", threadID)
	}
	if parts >= 2 {
		attrs = append(attrs, "part", fmt.Sprintf("%d/%d", part, parts))
	}
	attrs = append(attrs, "err", err.Error())
	log.Warn("telegram: Telegram rejected the MarkdownV2 text, sent it as plain text", attrs...)
}

// sendMDV2 sends p as it is. When Telegram answers HTTP 400, it logs a Warn
// line and sends plain in place of the text, with no parse mode. The result
// bool is true when the second send ran. Each try calls client again. The
// caller can add the fields "thread" and "part" with log.With. The log never
// holds the message text.
func sendMDV2(ctx context.Context, client func() *Client, p SendMessageParams, plain, op string, log *slog.Logger) (Message, bool, error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	m, err := client().SendMessage(ctx, p)
	if err == nil || !isBadRequest(err) {
		return m, false, err
	}
	logPlainFallback(log, op, p.ChatID, "", 0, 0, err)
	p.Text, p.ParseMode = plain, ""
	m, err = client().SendMessage(ctx, p)
	return m, true, err
}

// editMDV2 edits a message with each step in order. A "not modified" reply is
// success. An error that is not a bad request, or the error of the last step,
// comes back. Before the next step, it logs a Warn line with the op of the
// step that failed. Each try calls client again. The log never holds the
// message text.
func editMDV2(ctx context.Context, client func() *Client, p EditMessageTextParams, steps []editStep, log *slog.Logger) error {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	var err error
	for i, st := range steps {
		p.Text, p.ParseMode = st.text, st.parseMode
		_, err = client().EditMessageText(ctx, p)
		if err == nil || isNotModified(err) {
			return nil
		}
		if !isBadRequest(err) || i == len(steps)-1 {
			return err
		}
		logPlainFallback(log, st.op, p.ChatID, "", 0, 0, err)
	}
	return err
}
