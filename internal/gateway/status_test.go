package gateway

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

const (
	stRun    = "⏳ Background delegation still runs · 3 min · 1 of 4 tasks done"
	stRun4   = "⏳ Background delegation still runs · 4 min · 2 of 4 tasks done"
	stDone   = "✅ Background delegation done · 10 min · 4 of 4 tasks"
	stGwStop = "⏹ Background delegation stopped: the gateway stops · 6 min · 2 of 4 tasks done"
)

// statusCall is one call of statusChan.
type statusCall struct {
	method, ref, text string
	to                Target
	end               agent.BatchEnd
}

// statusChan is a Channel and a StatusChannel. It records each call. SendStatus returns "m1".
type statusChan struct {
	mu    sync.Mutex
	calls []statusCall
	sends int
}

var _ StatusChannel = (*statusChan)(nil)

func (c *statusChan) Name() string                        { return "telegram" }
func (c *statusChan) Run(context.Context, *Gateway) error { return nil }
func (c *statusChan) Send(context.Context, Target, Outbound) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sends++
	return nil
}
func (c *statusChan) SendStatus(_ context.Context, to Target, text string) (string, error) {
	c.add(statusCall{method: "send", to: to, text: text})
	return "m1", nil
}
func (c *statusChan) EditStatus(_ context.Context, to Target, ref, text string) error {
	c.add(statusCall{method: "edit", to: to, ref: ref, text: text})
	return nil
}
func (c *statusChan) EndStatus(_ context.Context, to Target, ref, text string, end agent.BatchEnd) error {
	c.add(statusCall{method: "end", to: to, ref: ref, text: text, end: end})
	return nil
}
func (c *statusChan) add(s statusCall) { c.mu.Lock(); c.calls = append(c.calls, s); c.mu.Unlock() }
func (c *statusChan) all() []statusCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]statusCall(nil), c.calls...)
}

// statusGateway returns a gateway with ch as its telegram channel, and the key of a
// session in chat 5 that has no message in this process.
func statusGateway(t *testing.T, ch Channel) (*Gateway, string) {
	t.Helper()
	g, _ := gatewayWithSlowProvider(t, 0)
	g.Channels = map[string]Channel{"telegram": ch}
	sess, err := g.Deps.Store.ActiveOrCreate(context.Background(), "telegram:dm:5",
		sessions.Session{Source: "telegram", ChatID: "5"})
	if err != nil {
		t.Fatal(err)
	}
	return g, sess.Key
}

func TestShowStatusSendsEditsAndEnds(t *testing.T) {
	ctx := context.Background()
	ch := &statusChan{}
	g, key := statusGateway(t, ch)
	ref, err := g.ShowStatus(ctx, agent.BatchStatus{Key: key, Text: stRun})
	if err != nil || ref != "m1" {
		t.Fatal(ref, err)
	}
	if ref, err = g.ShowStatus(ctx, agent.BatchStatus{Key: key, Ref: "m1", Text: stRun4}); err != nil || ref != "m1" {
		t.Fatal("edit:", ref, err)
	}
	if _, err = g.ShowStatus(ctx, agent.BatchStatus{Key: key, Ref: "m1", Text: stDone, End: agent.BatchEndDone}); err != nil {
		t.Fatal("end:", err)
	}
	got := ch.all()
	if len(got) != 3 || got[0].method != "send" || got[0].text != stRun ||
		got[1].method != "edit" || got[1].ref != "m1" || got[1].text != stRun4 ||
		got[2].method != "end" || got[2].ref != "m1" || got[2].text != stDone || got[2].end != agent.BatchEndDone {
		t.Fatalf("%+v", got)
	}
	for _, c := range got {
		if c.to != (Target{Source: "telegram", ChatID: "5"}) {
			t.Fatalf("target %+v, want the chat of the active session", c.to)
		}
	}
	if ch.sends != 0 {
		t.Fatal("a StatusChannel gets no plain Send")
	}
}

func TestShowStatusRedactsTheText(t *testing.T) {
	ch := &statusChan{}
	g, key := statusGateway(t, ch)
	g.Deps.Redact = func(s string) string { return strings.ReplaceAll(s, "sk-live-123456", "[REDACTED]") }
	if _, err := g.ShowStatus(context.Background(), agent.BatchStatus{Key: key, Text: "⏳ key sk-live-123456"}); err != nil {
		t.Fatal(err)
	}
	if got := ch.all()[0].text; got != "⏳ key [REDACTED]" {
		t.Fatalf("the redactor must run: %q", got)
	}
}

// A channel with no StatusChannel gets one message with no sound, and then no more.
func TestShowStatusFallbackSendsOnce(t *testing.T) {
	ctx := context.Background()
	ch := &recChannel{sent: make(chan Outbound, 3)}
	g, key := statusGateway(t, ch)
	ref, err := g.ShowStatus(ctx, agent.BatchStatus{Key: key, Text: stRun})
	if ref != "" || !errors.Is(err, agent.ErrStatusOff) {
		t.Fatal(ref, err)
	}
	if m := <-ch.sent; m.Text != stRun || !m.NoSound || ch.to != (Target{Source: "telegram", ChatID: "5"}) {
		t.Fatalf("%+v %+v", m, ch.to)
	}
	for _, s := range []agent.BatchStatus{
		{Key: key, Ref: "x", Text: stRun4},
		{Key: key, Ref: "x", Text: stDone, End: agent.BatchEndDone},
	} {
		if _, err := g.ShowStatus(ctx, s); !errors.Is(err, agent.ErrStatusOff) {
			t.Fatalf("%+v: %v", s, err)
		}
	}
	select {
	case m := <-ch.sent:
		t.Fatal("one send only:", m.Text)
	default:
	}
}

// After StopStarted, a new send and a running edit are refused. The edit gets ErrStatusHeld,
// so the batch keeps its ref. The end call of the stop passes.
func TestShowStatusAfterStopStarted(t *testing.T) {
	ctx := context.Background()
	ch := &statusChan{}
	g, key := statusGateway(t, ch)
	g.StopStarted()
	if _, err := g.ShowStatus(ctx, agent.BatchStatus{Key: key, Text: stRun}); !errors.Is(err, agent.ErrStatusOff) {
		t.Fatalf("send: %v", err)
	}
	if _, err := g.ShowStatus(ctx, agent.BatchStatus{Key: key, Ref: "m1", Text: stRun4}); !errors.Is(err, agent.ErrStatusHeld) {
		t.Fatalf("edit: %v", err)
	}
	if _, err := g.ShowStatus(ctx, agent.BatchStatus{Key: key, Ref: "m1", Text: stGwStop, End: agent.BatchEndGatewayStop}); err != nil {
		t.Fatal(err)
	}
	if got := ch.all(); len(got) != 1 || got[0].method != "end" || got[0].text != stGwStop || got[0].end != agent.BatchEndGatewayStop {
		t.Fatalf("%+v", got)
	}
}

// The target rule of enqueueTurn: the inbound of the current turn, then the newest message
// of the key, then the active session.
func TestShowStatusTargetRule(t *testing.T) {
	ctx := context.Background()
	g, fp := gatewayWithGatedProvider(t)
	ch := &statusChan{}
	g.Channels = map[string]Channel{"telegram": ch}
	sess, err := g.Deps.Store.ActiveOrCreate(ctx, "telegram:dm:5", sessions.Session{Source: "telegram", ChatID: "5"})
	if err != nil {
		t.Fatal(err)
	}
	in := inb("live", "hi")
	in.Target = Target{Source: "telegram", ChatID: "77", ThreadID: "9"}
	g.Submit(ctx, in, (&recFactory{}).new, nil)
	waitFor(t, func() bool { return len(g.BusyKeys()) == 1 })
	show := func(key string) Target {
		t.Helper()
		if _, err := g.ShowStatus(ctx, agent.BatchStatus{Key: key, Text: stRun}); err != nil {
			t.Fatal(key, err)
		}
		calls := ch.all()
		return calls[len(calls)-1].to
	}
	if got := show(sess.Key); got != (Target{Source: "telegram", ChatID: "5"}) {
		t.Fatal("no message in this process: the active session gives the chat:", got)
	}
	if got := show("live"); got != in.Target {
		t.Fatal("a running turn gives the chat and the topic:", got)
	}
	fp.release()
	waitFor(t, func() bool { return len(g.BusyKeys()) == 0 })
	if got := show("live"); got != in.Target {
		t.Fatal("after the turn, the newest message of the key gives the chat:", got)
	}
}
