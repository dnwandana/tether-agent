package gateway

import (
	"context"
	"fmt"

	"github.com/dnwandana/tether-agent/internal/agent"
)

// StatusChannel is an optional Channel that shows one status message and changes it later.
// A channel that cannot edit a message does not implement it. The text holds no model text
// and no tool output, and the channel does not mask it. A caller with such text uses Send.
type StatusChannel interface {
	// SendStatus sends text as a new status message with no sound, and returns its ref.
	SendStatus(ctx context.Context, to Target, text string) (ref string, err error)
	// EditStatus changes the text of the message ref.
	EditStatus(ctx context.Context, to Target, ref, text string) error
	// EndStatus shows the last text of the message ref. With end BatchEndDone, the channel
	// can delete the message when its config says so.
	EndStatus(ctx context.Context, to Target, ref, text string, end agent.BatchEnd) error
}

// keyRoute returns the channel and the target of key with the rule of enqueueTurn: the
// inbound of the current turn, then the newest message of the key (ks.last), then the
// active session (sendRenderer). It reads the store outside g.mu.
func (g *Gateway) keyRoute(ctx context.Context, key string) (Channel, Target, error) {
	var in Inbound
	g.mu.Lock()
	if ks := g.keys[key]; ks != nil {
		if ks.current != nil {
			in = ks.current.in
		} else {
			in = ks.last
		}
	}
	g.mu.Unlock()
	if in.Source == "" {
		var err error
		if in, _, err = g.sendRenderer(ctx, key); err != nil {
			return nil, Target{}, err
		}
	}
	to := in.Target
	if to == (Target{}) {
		to = Target{Source: in.Source, ChatID: in.ChatID, ThreadID: in.ThreadID}
	}
	ch, ok := g.Channels[in.Source]
	if !ok {
		return nil, Target{}, fmt.Errorf("gateway: no channel %q for key %s", in.Source, key)
	}
	return ch, to, nil
}

// ShowStatus shows a status message for s.Key. s.Ref "" sends a new message. While the
// gateway stops, it refuses each running call. A running edit gets ErrStatusHeld, so the
// batch keeps its ref for the end call of the stop.
func (g *Gateway) ShowStatus(ctx context.Context, s agent.BatchStatus) (string, error) {
	if s.End == agent.BatchEndNone && (g.statusOff.Load() || g.stopping.Load()) {
		if s.Ref != "" {
			return s.Ref, agent.ErrStatusHeld
		}
		return "", agent.ErrStatusOff
	}
	if s.End != agent.BatchEndNone && s.Ref == "" {
		return "", nil
	}
	text := s.Text
	if g.Deps.Redact != nil {
		text = g.Deps.Redact(text)
	}
	ch, to, err := g.keyRoute(ctx, s.Key)
	if err != nil {
		return "", err
	}
	sc, ok := ch.(StatusChannel)
	if !ok {
		if s.Ref == "" {
			if err := ch.Send(ctx, to, Outbound{Text: text, NoSound: true}); err != nil {
				g.logger().Warn("gateway: cannot send the status message", "key", s.Key, "err", err)
			}
		}
		return "", agent.ErrStatusOff
	}
	switch {
	case s.Ref == "":
		return sc.SendStatus(ctx, to, text)
	case s.End == agent.BatchEndNone:
		return s.Ref, sc.EditStatus(ctx, to, s.Ref, text)
	default:
		return s.Ref, sc.EndStatus(ctx, to, s.Ref, text, s.End)
	}
}
