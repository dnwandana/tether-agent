package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

// sendRenderer returns the inbound fields and a renderer for a key with no message in this
// process. The renderer sends the final text with the channel of the active session.
func (g *Gateway) sendRenderer(ctx context.Context, key string) (Inbound, func() Renderer, error) {
	sess, err := g.Deps.Store.Active(ctx, key)
	if err != nil {
		return Inbound{}, nil, err
	}
	if sess == nil {
		return Inbound{}, nil, fmt.Errorf("gateway: key %s has no session", key)
	}
	ch, ok := g.Channels[sess.Source]
	if !ok {
		return Inbound{}, nil, fmt.Errorf("gateway: no channel %q for key %s", sess.Source, key)
	}
	to := Target{Source: sess.Source, ChatID: sess.ChatID, ThreadID: sess.ThreadID}
	in := Inbound{Key: key, Source: sess.Source, ChatID: sess.ChatID, ThreadID: sess.ThreadID, UserID: sess.UserID, Target: to}
	_, in.Shared = g.Deps.ownerOf(sess)
	log := g.logger()
	return in, func() Renderer { return &sendRenderer{ctx: ctx, ch: ch, to: to, log: log, redact: g.Deps.Redact} }, nil
}

// sendRenderer sends the final text of a turn as one message, and each Ack and each notice at once.
type sendRenderer struct {
	NopRenderer
	ctx context.Context
	ch  Channel
	to  Target
	log *slog.Logger
	// redact masks the secrets of a raw error. Nil redacts nothing.
	redact func(string) string
}

func (s *sendRenderer) Delta(string)             {}
func (s *sendRenderer) ToolStart(string, string) {}
func (s *sendRenderer) ToolEnd(string, bool)     {}
func (s *sendRenderer) Boundary()                {}

func (s *sendRenderer) Ack(text string) { s.send(text) }

// AckSilent sends text with no sound.
func (s *sendRenderer) AckSilent(text string) { s.sendOut(Outbound{Text: text, NoSound: true}) }

// AckReplyHandle sends the text of rep with Ack. It has no handle to edit the message.
func (s *sendRenderer) AckReplyHandle(rep Reply) AckHandle { s.Ack(rep.Text); return nil }

func (s *sendRenderer) Notice(text string) { s.send(text) }

// GoalLine sends the line as its own message. The turn has no status bubble, so the line
// goes out before the answer. The line can hold model text, and the channel reads Markdown,
// so the line is escaped.
func (s *sendRenderer) GoalLine(line string) { s.Ack(EscapeMarkdown(line)) }

// Done sends the final text. It sends nothing for a silent end and no error part for a paused end.
func (s *sendRenderer) Done(final string, err error) {
	if SilentEnd(err) {
		return
	}
	if err != nil && !PausedEnd(err) && !errors.Is(err, context.Canceled) {
		final = strings.TrimSpace(final + "\n\nerror: " + doneErrorText(err, s.redact))
	}
	s.send(final)
}

func (s *sendRenderer) send(text string) { s.sendOut(Outbound{Text: text}) }

func (s *sendRenderer) sendOut(msg Outbound) {
	if strings.TrimSpace(msg.Text) == "" {
		return
	}
	if err := s.ch.Send(context.WithoutCancel(s.ctx), s.to, msg); err != nil {
		s.log.Error("gateway: cannot send the message", "source", s.to.Source, "chat", s.to.ChatID, "err", err.Error())
	}
}

// doneErrorText returns the error text of a failed turn for a Markdown channel. A reply text
// of Tether Agent keeps its Markdown. A raw error is redacted first and then escaped as user
// text, because an escape can change a secret value so that the redactor misses it.
func doneErrorText(err error, redact func(string) string) string {
	if text, ok := ReplyText(err); ok {
		return text
	}
	text := err.Error()
	if redact != nil {
		text = redact(text)
	}
	return EscapeMarkdown(text)
}
