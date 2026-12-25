package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestEndKinds(t *testing.T) {
	raw := errors.New("provider primary: HTTP 429 secret body")
	for _, c := range []struct {
		name           string
		err            error
		paused, silent bool
	}{
		{"nil", nil, false, false},
		{"raw", raw, false, false},
		{"reply text", &replyError{text: "x", err: raw}, false, false},
		{"paused", pausedErr(raw), true, false},
		{"silent", silentErr(raw), false, true},
		{"wrapped paused", fmt.Errorf("turn: %w", pausedErr(raw)), true, false},
		{"wrapped silent", fmt.Errorf("turn: %w", silentErr(raw)), false, true},
	} {
		if PausedEnd(c.err) != c.paused || SilentEnd(c.err) != c.silent {
			t.Errorf("%s: paused %v, silent %v", c.name, PausedEnd(c.err), SilentEnd(c.err))
		}
	}
	for _, err := range []error{pausedErr(raw), silentErr(raw)} {
		if !errors.Is(err, raw) || strings.Contains(err.Error(), "secret body") {
			t.Errorf("the end wraps the error and does not show it: %q", err.Error())
		}
		if text, ok := ReplyText(err); ok || text != "" {
			t.Errorf("an end has no reply text: %q", text)
		}
	}
}

// A paused turn sends its partial text only. A silent turn sends nothing.
func TestSendRendererEndKinds(t *testing.T) {
	raw := errors.New("provider primary: HTTP 429")
	for _, c := range []struct {
		name, final string
		err         error
		want        string
	}{
		{"paused with text", "Half of the work is done.", pausedErr(raw), "Half of the work is done."},
		{"paused with no text", "", pausedErr(raw), ""},
		{"silent", "", silentErr(raw), ""},
		{"silent with text", "x", silentErr(raw), ""},
	} {
		ch := &recChannel{sent: make(chan Outbound, 1)}
		s := &sendRenderer{ctx: context.Background(), ch: ch, log: slog.New(slog.DiscardHandler)}
		s.Done(c.final, c.err)
		got := ""
		select {
		case m := <-ch.sent:
			got = m.Text
		default:
		}
		if got != c.want {
			t.Errorf("%s: sent %q, want %q", c.name, got, c.want)
		}
	}
}
