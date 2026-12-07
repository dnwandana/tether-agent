package telegram

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

// moveTestChannel builds a Channel with the minimum deps for the chat move tests.
func moveTestChannel(t *testing.T) *Channel {
	t.Helper()
	c := newFakeBot(t).client()
	d := openTestDB(t)
	return newTestChannel(t, ChannelDeps{C: c, DB: d, Pair: &Pairing{DB: d}, UI: &Interactions{C: c}})
}

// A chat migration moves the modes through the hook, with the prefixes of the 2 chat ids.
func TestMoveChatModesUsesHook(t *testing.T) {
	ch := moveTestChannel(t)
	var gotOld, gotNew string
	ch.MoveModes = func(_ context.Context, oldPrefix, newPrefix string) (int64, error) {
		gotOld, gotNew = oldPrefix, newPrefix
		return 2, nil
	}
	ch.moveChatModes(context.Background(), "-100", "-1001234")
	if gotOld != "telegram:-100:" || gotNew != "telegram:-1001234:" {
		t.Fatal(gotOld, gotNew)
	}
}

// With no hook, the move does nothing.
func TestMoveChatModesNoHook(t *testing.T) {
	ch := moveTestChannel(t)
	ch.MoveModes = nil
	ch.moveChatModes(context.Background(), "-100", "-200")
}

// A hook error writes a warning with the old and the new chat id.
func TestMoveChatModesHookError(t *testing.T) {
	ch := moveTestChannel(t)
	var buf bytes.Buffer
	ch.Log = slog.New(slog.NewTextHandler(&buf, nil))
	ch.MoveModes = func(context.Context, string, string) (int64, error) {
		return 0, errors.New("disk full")
	}
	ch.moveChatModes(context.Background(), "-100", "-200")
	out := buf.String()
	for _, want := range []string{"telegram: cannot move the chat modes to the new chat id", "old_chat=-100", "new_chat=-200"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in %s", want, out)
		}
	}
}
