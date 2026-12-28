package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/provider"
)

const (
	group400  = "The model gave no answer (HTTP 400). The owner can find the details in the log."
	group429  = "The model gave no answer (HTTP 429). The owner can find the details in the log."
	groupConn = "The model gave no answer (no connection). The owner can find the details in the log."
	groupFail = "The turn failed. The owner can find the details in the log."
)

// statusErr is a wrapped provider error with a URL and a part of the body in its text.
func statusErr(code int) error {
	return fmt.Errorf("agent: the model call failed: %w", fmt.Errorf("POST http://10.0.0.4/v1: BODY-MARK: %w",
		&provider.HTTPStatusError{Code: code, Body: "BODY-MARK"}))
}

// A group gets a short cause. Each other chat gets the full error, redacted.
func TestRawErrorText(t *testing.T) {
	redact := func(s string) string { return strings.ReplaceAll(s, "BODY-MARK", "[REDACTED]") }
	for _, c := range []struct {
		err   error
		group string
	}{
		{statusErr(400), group400},
		{fmt.Errorf("dial http://10.0.0.4/v1: %w", provider.ErrBeforeFirstByte), groupConn},
		{errors.New("open /home/u/notes.md: no such file"), groupFail},
	} {
		if got := RawErrorText(c.err, redact, true); got != c.group {
			t.Errorf("group: got %q, want %q", got, c.group)
		}
		if got, want := RawErrorText(c.err, redact, false), redact(c.err.Error()); got != want {
			t.Errorf("private: got %q, want %q", got, want)
		}
		if got := RawErrorText(c.err, nil, false); got != c.err.Error() {
			t.Errorf("no redactor: got %q", got)
		}
	}
}

func TestIsGroupChat(t *testing.T) {
	for _, c := range []struct {
		source, chat string
		want         bool
	}{
		{"telegram", "-1001234567890", true}, {"telegram", "-5", true}, {"telegram", "5", false},
		{"telegram", "", false}, {"cli", "-5", false}, {"dashboard", "-5", false},
	} {
		if got := IsGroupChat(c.source, c.chat); got != c.want {
			t.Errorf("%s %q: got %v", c.source, c.chat, got)
		}
	}
}

// The final text of a failed turn has the short cause in a supergroup and in a basic group.
func TestSendRendererDoneInAGroup(t *testing.T) {
	for chat, want := range map[string]string{
		"-1001234567890": "Hi\n\nerror: " + group400,
		"-5":             "Hi\n\nerror: " + group400,
		"5":              "Hi\n\nerror: " + EscapeMarkdown(statusErr(400).Error()),
	} {
		ch := &recChannel{sent: make(chan Outbound, 1)}
		s := &sendRenderer{ctx: context.Background(), ch: ch, to: Target{Source: "telegram", ChatID: chat},
			log: slog.New(slog.DiscardHandler)}
		s.Done("Hi", statusErr(400))
		if m := <-ch.sent; m.Text != want {
			t.Errorf("chat %s: got %q, want %q", chat, m.Text, want)
		}
	}
	// A reply text of Tether Agent stays in a group.
	reply := &replyError{text: "⚠️ The quota of `primary` is used up.", err: errors.New("429")}
	if got := doneErrorText(reply, nil, true); got != reply.text {
		t.Fatalf("%q", got)
	}
}

// A busy limit whose wait cannot be stored shows the raw error, so a group gets the short cause.
func TestLimitErrorInAGroup(t *testing.T) {
	busy := &provider.ClassedError{Entry: "primary", Class: provider.ClassRetry, Err: statusErr(429)}
	for chat, want := range map[string]string{
		"-100": "error: " + group429,
		"1":    "error: " + EscapeMarkdown(statusErr(429).Error()),
	} {
		r := newLimitRig(t)
		if _, err := r.db.ExecContext(context.Background(), "DROP TABLE limit_waits"); err != nil {
			t.Fatal(err)
		}
		r.sess.ChatID = chat
		r.step(&pendingTurn{in: r.owner("k", "x")}, agent.TurnResult{}, busy, goals.StepResult{})
		if got := r.cards(); len(got) != 1 || got[0].Text != want {
			t.Errorf("chat %s: got %+v, want %q", chat, got, want)
		}
	}
}
