package telegram

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/gateway"
)

var _ gateway.StatusChannel = (*Channel)(nil)

const (
	stRun  = "⏳ Background delegation still runs · 3 min · 1 of 4 tasks done"
	stDone = "✅ Background delegation done · 10 min · 4 of 4 tasks"
	stStop = "⏹ Background delegation stopped · 6 min · 2 of 4 tasks done"
)

// stTopic is topic 9 of the group chat -100.
var stTopic = gateway.Target{Source: "telegram", ChatID: "-100", ThreadID: "9"}

// statusChannel returns a channel over a fake Bot API with the tool_progress and
// cleanup_progress values.
func statusChannel(t *testing.T, mode string, cleanup bool) (*Channel, *fakeBot) {
	t.Helper()
	api := newFakeBot(t)
	return &Channel{C: api.client(), Cfg: config.TelegramConfig{ToolProgress: mode, CleanupProgress: cleanup}}, api
}

// heldStatusChannel returns a channel with a paced client on a fake clock. The group chat
// -100 has 15 calls in its window, so an interim call holds for 45 s.
func heldStatusChannel(t *testing.T) (*Channel, *fakeBot, *fakeClock) {
	t.Helper()
	api := newFakeBot(t)
	clk := newFakeClock()
	ch := &Channel{C: api.pacedClient(clk), Cfg: config.TelegramConfig{ToolProgress: "all"}}
	for i := range 15 {
		if d := ch.C.Pace.TryTake(-100, paceQueue); d != 0 {
			t.Fatalf("call %d held for %s", i+1, d)
		}
		clk.Advance(time.Second)
	}
	return ch, api, clk
}

func TestStatusChannelOff(t *testing.T) {
	ch, api := statusChannel(t, "off", true)
	if _, err := ch.SendStatus(ctx, stTopic, stRun); !errors.Is(err, agent.ErrStatusOff) {
		t.Fatal("send:", err)
	}
	if err := ch.EditStatus(ctx, stTopic, "101", stRun); !errors.Is(err, agent.ErrStatusOff) {
		t.Fatal("edit:", err)
	}
	if err := ch.EndStatus(ctx, stTopic, "101", stDone, agent.BatchEndDone); !errors.Is(err, agent.ErrStatusOff) {
		t.Fatal("end:", err)
	}
	if calls := api.all(); len(calls) != 0 {
		t.Fatal("off makes no call:", api.methods())
	}
}

// "" counts as "all". The send has no sound and no parse mode, and it goes to the topic.
func TestStatusChannelSendHasNoSound(t *testing.T) {
	for _, mode := range []string{"", "all", "new", "verbose"} {
		ch, api := statusChannel(t, mode, false)
		ref, err := ch.SendStatus(ctx, stTopic, stRun)
		if err != nil || ref != "101" {
			t.Fatalf("%q: %q %v", mode, ref, err)
		}
		b := api.lastCall("sendMessage").Body
		if b["text"] != stRun || b["disable_notification"] != true || b["chat_id"] != float64(-100) || b["message_thread_id"] != float64(9) {
			t.Fatalf("%q: %v", mode, b)
		}
		if _, ok := b["parse_mode"]; ok {
			t.Fatalf("%q: the status text is plain text: %v", mode, b)
		}
	}
}

func TestStatusChannelEditErrors(t *testing.T) {
	ch, api := statusChannel(t, "all", false)
	if err := ch.EditStatus(ctx, stTopic, "101", stRun); err != nil {
		t.Fatal(err)
	}
	if b := api.lastCall("editMessageText").Body; b["message_id"] != float64(101) || b["text"] != stRun {
		t.Fatal(b)
	}
	for _, c := range []struct {
		apiErr *APIError
		want   error // nil: success
	}{
		{&APIError{Code: 400, Description: "Bad Request: message is not modified: specified new message content and reply markup are exactly the same"}, nil},
		{&APIError{Code: 400, Description: "Bad Request: message to edit not found"}, agent.ErrStatusOff},
		{&APIError{Code: 403, Description: "Forbidden: bot was kicked from the supergroup chat"}, agent.ErrStatusOff},
	} {
		api.setReply(func(string, map[string]any) *APIError { return c.apiErr })
		err := ch.EditStatus(ctx, stTopic, "101", stRun)
		if (c.want == nil && err != nil) || (c.want != nil && !errors.Is(err, c.want)) {
			t.Fatalf("%s: %v", c.apiErr.Description, err)
		}
	}
	api.setReply(func(string, map[string]any) *APIError { return &APIError{Code: 502, Description: "Bad Gateway"} })
	if err := ch.EditStatus(ctx, stTopic, "101", stRun); err == nil || errors.Is(err, agent.ErrStatusOff) || errors.Is(err, agent.ErrStatusHeld) {
		t.Fatal("a 5xx error is not permanent:", err)
	}
	if api.count("sendMessage") != 0 {
		t.Fatal("a failed edit sends no new message")
	}
}

func TestStatusChannelRunningCallsHold(t *testing.T) {
	ch, api, _ := heldStatusChannel(t)
	if _, err := ch.SendStatus(ctx, stTopic, stRun); !errors.Is(err, agent.ErrStatusHeld) {
		t.Fatal("send:", err)
	}
	if err := ch.EditStatus(ctx, stTopic, "101", stRun); !errors.Is(err, agent.ErrStatusHeld) {
		t.Fatal("edit:", err)
	}
	if calls := api.all(); len(calls) != 0 {
		t.Fatal("a held call sends nothing:", api.methods())
	}
}

// An end edit that meets a pace hold waits for the end of the hold and lands inside 70 s.
func TestStatusChannelEndWaitsForTheHold(t *testing.T) {
	ch, api, clk := heldStatusChannel(t)
	ectx, cancel := context.WithTimeout(ctx, 70*time.Second)
	defer cancel()
	start := clk.Now()
	if err := ch.EndStatus(ectx, stTopic, "101", stStop, agent.BatchEndStopped); err != nil {
		t.Fatal(err)
	}
	if got := api.textsOf("editMessageText"); !slices.Equal(got, []string{stStop}) {
		t.Fatalf("edits %q", got)
	}
	if w := clk.Now().Sub(start); w < 45*time.Second || w > 70*time.Second {
		t.Fatalf("waited %s, want the hold of 45 s and at most 70 s", w)
	}
}

// cleanup_progress deletes the message only for BatchEndDone. Each other end keeps the end text.
func TestStatusChannelEndCleanup(t *testing.T) {
	for _, c := range []struct {
		cleanup bool
		end     agent.BatchEnd
		del     bool
	}{
		{true, agent.BatchEndDone, true},
		{true, agent.BatchEndFailed, false},
		{true, agent.BatchEndStopped, false},
		{true, agent.BatchEndGatewayStop, false},
		{false, agent.BatchEndDone, false},
	} {
		ch, api := statusChannel(t, "all", c.cleanup)
		if err := ch.EndStatus(ctx, stTopic, "101", stDone, c.end); err != nil {
			t.Fatalf("%+v: %v", c, err)
		}
		dels, edits := api.count("deleteMessage"), api.textsOf("editMessageText")
		if c.del && (dels != 1 || api.lastCall("deleteMessage").Body["message_id"] != float64(101) || len(edits) != 0) {
			t.Fatalf("%+v: %v", c, api.methods())
		}
		if !c.del && (dels != 0 || !slices.Equal(edits, []string{stDone})) {
			t.Fatalf("%+v: %v %q", c, api.methods(), edits)
		}
	}
}

// A delete of a message that is gone is a success. A delete that Telegram refuses edits the
// message to the end text.
func TestStatusChannelEndDeleteErrors(t *testing.T) {
	ch, api := statusChannel(t, "all", true)
	api.setReply(func(method string, _ map[string]any) *APIError {
		if method == "deleteMessage" {
			return &APIError{Code: 400, Description: "Bad Request: message to delete not found"}
		}
		return nil
	})
	if err := ch.EndStatus(ctx, stTopic, "101", stDone, agent.BatchEndDone); err != nil {
		t.Fatal("gone:", err)
	}
	if n := len(api.textsOf("editMessageText")); n != 0 {
		t.Fatalf("a gone message gets no edit: %d", n)
	}
	api.setReply(func(method string, _ map[string]any) *APIError {
		if method == "deleteMessage" {
			return &APIError{Code: 400, Description: "Bad Request: message can't be deleted"}
		}
		return nil
	})
	if err := ch.EndStatus(ctx, stTopic, "101", stDone, agent.BatchEndDone); err != nil {
		t.Fatal("refused:", err)
	}
	if got := api.textsOf("editMessageText"); !slices.Equal(got, []string{stDone}) {
		t.Fatalf("edits %q, want the end text", got)
	}
}

// An end call whose deadline comes before the end of the hold returns ErrStatusHeld at once.
func TestStatusChannelEndHoldAfterDeadline(t *testing.T) {
	ch, api, clk := heldStatusChannel(t)
	sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	start := clk.Now()
	if err := ch.EndStatus(sctx, stTopic, "101", stStop, agent.BatchEndGatewayStop); !errors.Is(err, agent.ErrStatusHeld) {
		t.Fatal(err)
	}
	if w := clk.Now().Sub(start); w != 0 {
		t.Fatalf("waited %s", w)
	}
	if calls := api.all(); len(calls) != 0 {
		t.Fatal("a held call sends nothing:", api.methods())
	}
}

func TestIsMessageGone(t *testing.T) {
	gone := &APIError{Code: 400, Description: "Bad Request: message to edit not found"}
	if !isMessageGone(fmt.Errorf("telegram editMessageText: %w", gone)) {
		t.Fatal("a wrapped APIError must match")
	}
	if !isMessageGone(&APIError{Code: 400, Description: "Bad Request: message to delete not found"}) {
		t.Fatal("the reply of deleteMessage must match")
	}
	for _, err := range []error{
		&APIError{Code: 400, Description: "Bad Request: message is not modified"},
		errors.New("message to edit not found"), // not a reply of the Bot API
		nil,
	} {
		if isMessageGone(err) {
			t.Fatal(err)
		}
	}
}
