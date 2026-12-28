package gateway

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// recRenderer records the output of one turn.
type recRenderer struct {
	NopRenderer
	mu    sync.Mutex
	text  strings.Builder
	final string
	err   error
	done  bool
	acks  []string
	tools []string
}

func (r *recRenderer) Delta(s string) { r.mu.Lock(); r.text.WriteString(s); r.mu.Unlock() }
func (r *recRenderer) ToolStart(name, _ string) {
	r.mu.Lock()
	r.tools = append(r.tools, name)
	r.mu.Unlock()
}
func (r *recRenderer) AckReplyHandle(rep Reply) AckHandle { r.Ack(rep.Text); return nil }
func (r *recRenderer) ToolEnd(string, bool)               {}
func (r *recRenderer) Boundary()                          {}
func (r *recRenderer) Notice(string)                      {}
func (r *recRenderer) Ack(s string)                       { r.mu.Lock(); r.acks = append(r.acks, s); r.mu.Unlock() }
func (r *recRenderer) Done(final string, err error) {
	r.mu.Lock()
	r.final, r.err, r.done = final, err, true
	r.mu.Unlock()
}

// recFactory hands out recRenderers and keeps them in order.
type recFactory struct {
	mu   sync.Mutex
	list []*recRenderer
}

func (f *recFactory) new() Renderer {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := &recRenderer{}
	f.list = append(f.list, r)
	return r
}

func (f *recFactory) finals() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.list {
		r.mu.Lock()
		if r.done {
			out = append(out, r.final)
		}
		r.mu.Unlock()
	}
	return out
}

func inb(key, text string) Inbound {
	return Inbound{Key: key, Source: "telegram", ChatID: "1", Text: text, IsText: true, Owner: true}
}

// gatewayWithSlowProvider returns a gateway whose provider waits d before each answer.
func gatewayWithSlowProvider(t *testing.T, d time.Duration) (*Gateway, *fakeProv) {
	t.Helper()
	fp := &fakeProv{delay: d}
	return &Gateway{Deps: testDeps(t, fp)}, fp
}

// waitFor waits until cond is true, or fails the test after 5 s.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	end := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(end) {
			t.Fatal("timeout")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestOneTurnPerKeyAtATime(t *testing.T) {
	ctx := context.Background()
	g, fp := gatewayWithSlowProvider(t, 100*time.Millisecond)
	f := &recFactory{}
	var wg sync.WaitGroup
	// A message that is not plain text waits in the queue. A plain text goes into the run as a steer.
	in := inb("k1", "hi")
	in.IsText = false
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _ = g.Handle(ctx, in, f.new) }()
	}
	wg.Wait()
	if fp.max() != 1 {
		t.Fatal("the turns of one key must not overlap:", fp.max())
	}
	if got := f.finals(); len(got) != 3 || got[0] != "ok" {
		t.Fatal(got)
	}
	sess, _ := g.Deps.Store.Active(ctx, "k1")
	if msgs, _ := g.Deps.Store.Messages(ctx, sess.ID); len(msgs) != 6 {
		t.Fatal(len(msgs))
	}
	if sess.Source != "telegram" || sess.ChatID != "1" {
		t.Fatalf("%+v", sess)
	}
}

func TestDifferentKeysRunInParallel(t *testing.T) {
	ctx := context.Background()
	g, fp := gatewayWithGatedProvider(t)
	f := &recFactory{}
	var wg sync.WaitGroup
	for _, k := range []string{"k1", "k2"} {
		wg.Add(1)
		go func() { defer wg.Done(); _ = g.Handle(ctx, inb(k, "hi"), f.new) }()
	}
	waitFor(t, func() bool { return fp.activeCount() == 2 })
	fp.release()
	fp.release()
	wg.Wait()
	if fp.max() != 2 {
		t.Fatal("two keys must run at the same time:", fp.max())
	}
}

func TestCommandsBypassAndRouteToCommandTable(t *testing.T) {
	ctx := context.Background()
	g, fp := gatewayWithGatedProvider(t)
	f := &recFactory{}
	go func() { _ = g.Handle(ctx, inb("k1", "hi"), f.new) }()
	waitFor(t, func() bool { _, ok := g.Running("k1"); return ok })
	r := &recRenderer{}
	start := time.Now()
	if err := g.Handle(ctx, inb("k1", "/sessions@tether_bot"), func() Renderer { return r }); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 200*time.Millisecond || len(r.acks) != 1 || !strings.Contains(r.acks[0], "Your sessions") {
		t.Fatal(time.Since(start), r.acks)
	}
	if r.done {
		t.Fatal("a command runs no turn")
	}
	if _, ok := g.Running("k1"); !ok {
		t.Fatal("the turn must go on")
	}
	// An unknown command is text for the agent. One release is for each of the two turns.
	fp.release()
	fp.release()
	r2 := &recRenderer{}
	_ = g.Handle(ctx, inb("k2", "/frobnicate now"), func() Renderer { return r2 })
	if !r2.done || r2.final != "ok" {
		t.Fatalf("%+v", r2)
	}
}

func TestStopHookCancelsTheRun(t *testing.T) {
	ctx := context.Background()
	g, _ := gatewayWithGatedProvider(t)
	Register(Command{Name: "teststop", WhileBusy: true, Run: func(_ context.Context, c *CommandCtx, _ string) error { c.Hooks.Stop(); return nil }})
	r := &recRenderer{}
	done := make(chan struct{})
	go func() { _ = g.Handle(ctx, inb("k1", "hi"), func() Renderer { return r }); close(done) }()
	waitFor(t, func() bool { _, ok := g.Running("k1"); return ok })
	_ = g.Handle(ctx, inb("k1", "/teststop"), func() Renderer { return &recRenderer{} })
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("the stop hook must cancel the turn")
	}
	if !errors.Is(r.err, context.Canceled) {
		t.Fatal(r.err)
	}
}

func TestEnqueueRunsAfterCurrentTurn(t *testing.T) {
	ctx := context.Background()
	g, fp := gatewayWithGatedProvider(t)
	f := &recFactory{}
	done := make(chan struct{})
	go func() { _ = g.Handle(ctx, inb("k1", "first"), f.new); close(done) }()
	waitFor(t, func() bool { _, ok := g.Running("k1"); return ok })
	if err := g.EnqueueAs(ctx, "k1", "[background task done]", true, tools.OutsideFacts{}); err != nil {
		t.Fatal(err)
	}
	// One release is for each of the two turns.
	fp.release()
	fp.release()
	<-done
	waitFor(t, func() bool { return len(f.finals()) == 2 })
	if got := fp.lastUserTexts(); len(got) != 2 || got[0] != "first" || got[1] != "[background task done]" {
		t.Fatal(got)
	}
	if fp.max() != 1 {
		t.Fatal("overlap")
	}
	if !g.Wait(time.Second) {
		t.Fatal("wait")
	}
}

func TestEnqueueUnknownKeyUsesSessionChannel(t *testing.T) {
	ctx := context.Background()
	g, _ := gatewayWithSlowProvider(t, 0)
	if err := g.EnqueueAs(ctx, "nokey", "x", true, tools.OutsideFacts{}); err == nil {
		t.Fatal("a key with no session must fail")
	}
	sess, _ := g.Deps.Store.ActiveOrCreate(ctx, "telegram:dm:5", sessions.Session{Source: "telegram", ChatID: "5"})
	ch := &recChannel{sent: make(chan Outbound, 1)}
	g.Channels = map[string]Channel{"telegram": ch}
	if err := g.EnqueueAs(ctx, sess.Key, "hello", true, tools.OutsideFacts{}); err != nil {
		t.Fatal(err)
	}
	select {
	case m := <-ch.sent:
		if m.Text != "ok" || ch.to.ChatID != "5" {
			t.Fatal(m, ch.to)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no answer sent")
	}
}

func TestPendingSteerBecomesNextTurn(t *testing.T) {
	ctx := context.Background()
	g, fp := gatewayWithGatedProvider(t)
	f := &recFactory{}
	done := make(chan struct{})
	go func() { _ = g.Handle(ctx, inb("k1", "first"), f.new); close(done) }()
	waitFor(t, func() bool { _, ok := g.Running("k1"); return ok })
	rs, _ := g.Running("k1")
	if !rs.Steer.Push("x") {
		t.Fatal("push")
	}
	// One release is for each of the two turns.
	fp.release()
	fp.release()
	<-done
	waitFor(t, func() bool { return len(f.finals()) == 2 })
	if got := fp.lastUserTexts(); len(got) != 2 || got[1] != "x" {
		t.Fatal(got)
	}
}

func TestPanicInTurnKeepsQueue(t *testing.T) {
	ctx := context.Background()
	g, _ := gatewayWithSlowProvider(t, 50*time.Millisecond)
	var once sync.Once
	g.Deps.NewEnv = func(*sessions.Session, string) *tools.Env {
		once.Do(func() { panic("boom") })
		return nil
	}
	r1, r2 := &recRenderer{}, &recRenderer{}
	_ = g.Handle(ctx, inb("k1", "a"), func() Renderer { return r1 })
	_ = g.Handle(ctx, inb("k1", "b"), func() Renderer { return r2 })
	if r1.err == nil || !r2.done || r2.final != "ok" {
		t.Fatalf("%+v %+v", r1, r2)
	}
}

// recChannel records the messages that the gateway sends.
type recChannel struct {
	to   Target
	sent chan Outbound
}

func (c *recChannel) Name() string                        { return "telegram" }
func (c *recChannel) Run(context.Context, *Gateway) error { return nil }
func (c *recChannel) Send(_ context.Context, to Target, m Outbound) error {
	c.to = to
	c.sent <- m
	return nil
}

func TestSubmitReturnsBeforeTheTurnEnds(t *testing.T) {
	ctx := context.Background()
	g, fp := gatewayWithGatedProvider(t)
	f := &recFactory{}
	res := make(chan error, 1)
	start := time.Now()
	g.Submit(ctx, inb("k1", "hi"), f.new, func(err error) { res <- err })
	if time.Since(start) > 150*time.Millisecond {
		t.Fatal("Submit must not wait for the turn:", time.Since(start))
	}
	// The key belongs to the message when Submit returns.
	g.mu.Lock()
	busy := g.key("k1").busy
	g.mu.Unlock()
	if !busy {
		t.Fatal("the key must be busy when Submit returns")
	}
	fp.release()
	select {
	case err := <-res:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("done was not called")
	}
	if got := f.finals(); len(got) != 1 || got[0] != "ok" {
		t.Fatal(got)
	}
}

func TestSubmitKeepsTheOrderOfOneKey(t *testing.T) {
	ctx := context.Background()
	g, fp := gatewayWithGatedProvider(t)
	f := &recFactory{}
	var wg sync.WaitGroup
	for _, text := range []string{"one", "two", "three", "four"} {
		in := inb("k1", text)
		in.IsText = false // not a steer: each message is a turn
		wg.Add(1)
		g.Submit(ctx, in, f.new, func(error) { wg.Done() })
		fp.release()
	}
	wg.Wait()
	if got := strings.Join(fp.lastUserTexts(), " "); got != "one two three four" {
		t.Fatal(got)
	}
	if !g.Wait(time.Second) {
		t.Fatal("the turns did not end")
	}
}

func TestSubmitSteerCommandOnIdleKeyDoesNotWait(t *testing.T) {
	ctx := context.Background()
	g, fp := gatewayWithGatedProvider(t)
	res := make(chan error, 1)
	start := time.Now()
	g.Submit(ctx, inb("k1", "/steer x"), func() Renderer { return &recRenderer{} }, func(err error) { res <- err })
	if time.Since(start) > 150*time.Millisecond {
		t.Fatal("Submit must not wait for the turn of /steer:", time.Since(start))
	}
	fp.release()
	<-res
	if got := fp.lastUserTexts(); len(got) != 1 || got[0] != "x" {
		t.Fatal(got)
	}
}

func TestStateCommandsRefusedWhileBusy(t *testing.T) {
	// Hermes gateway/run.py: a command that is not safe mid-run gets a busy reply.
	g, f, _, _ := busyGateway(t)
	sess := g.mustRun(t, "k").SessionID
	for _, cmd := range []string{"/delete " + sess, "/compact", "/model primary", "/prompt set x",
		"/fork", "/resume " + sess, "/rename x", "/archive", "/reload-mcp"} {
		r := &recRenderer{}
		if err := g.Handle(context.Background(), inb("k", cmd), func() Renderer { return r }); err != nil {
			t.Fatal(cmd, err)
		}
		name, _, _ := IsCommand(cmd)
		want := "⏳ **Busy**\n`/" + name + "` cannot run during a task. Wait for the answer, or stop the task."
		if len(r.acks) != 1 || r.acks[0] != want {
			t.Fatalf("%s: %q", cmd, r.acks)
		}
	}
	if _, ok := g.Running("k"); !ok {
		t.Fatal("the run must go on")
	}
	s, err := g.Deps.Store.Active(context.Background(), "k")
	if err != nil || s == nil || s.ID != sess || s.Title != "" || s.Archived || s.ModelOverride != "" || s.PromptOverride != "" {
		t.Fatalf("the session changed: %+v %v", s, err)
	}
	// The read-only commands and the run controls still work.
	r := &recRenderer{}
	_ = g.Handle(context.Background(), inb("k", "/sessions"), func() Renderer { return r })
	if len(r.acks) != 1 || !strings.Contains(r.acks[0], "Your sessions") {
		t.Fatal(r.acks)
	}
	_ = f
}

func TestQueuedTurnCountsAsActiveFromItsHandoff(t *testing.T) {
	// Wait must not see zero turns between the end of a turn and the start of the next one.
	ctx := context.Background()
	g := &Gateway{Deps: testDeps(t, &fakeProv{})}
	f := &recFactory{}
	in := inb("k", "x")
	in.IsText = false
	g.mu.Lock()
	ks := g.key("k")
	ks.busy, ks.current = true, &pendingTurn{in: inb("k", "first")}
	g.mu.Unlock()
	rest := g.acceptMessage(ctx, in, f.new)
	g.mu.Lock()
	p := ks.queue[0]
	g.next(ctx, "k", ks) // the end of the first turn: next unlocks g.mu
	<-p.ready
	if n := g.active.Load(); n != 1 {
		t.Fatal("active after the handoff:", n)
	}
	if err := rest(); err != nil {
		t.Fatal(err)
	}
	if n := g.active.Load(); n != 0 || len(f.finals()) != 1 {
		t.Fatal(n, f.finals())
	}
}

func TestStopAfterHandoffFreesTheKey(t *testing.T) {
	// /stop between the handoff and the start of a queued turn must not leave the key busy.
	ctx := context.Background()
	g := &Gateway{Deps: testDeps(t, &fakeProv{})}
	f := &recFactory{}
	in := inb("k", "x")
	in.IsText = false
	g.mu.Lock()
	ks := g.key("k")
	ks.busy, ks.current = true, &pendingTurn{in: inb("k", "first")}
	g.mu.Unlock()
	rest := g.acceptMessage(ctx, in, f.new)
	g.mu.Lock()
	g.next(ctx, "k", ks)
	g.stopKey("k")
	_ = rest()
	g.mu.Lock()
	busy := ks.busy
	g.mu.Unlock()
	if busy {
		t.Fatal("the key is still busy")
	}
}

// replyRenderer is a recRenderer that also records the AckReply calls.
type replyRenderer struct {
	recRenderer
	replies []Reply
}

func (r *replyRenderer) AckReplyHandle(rep Reply) AckHandle { r.AckReply(rep); return nil }

func (r *replyRenderer) AckReply(rep Reply) {
	r.mu.Lock()
	r.replies = append(r.replies, rep)
	r.mu.Unlock()
}

// registerReplyCommand registers the test command t-reply. It sends one Reply with one
// button and records the result of c.interactive() in *interactive.
func registerReplyCommand(t *testing.T, interactive *bool) {
	t.Helper()
	registerTestCommand(t, Command{Name: "t-reply", WhileBusy: true, Run: func(_ context.Context, c *CommandCtx, _ string) error {
		*interactive = c.interactive()
		c.send(Reply{Text: "x", Buttons: [][]Button{{{Text: "A", Data: "/a"}}}})
		return nil
	}})
}

func TestRunCommandSendsReplyToReplyRenderer(t *testing.T) {
	g, _ := gatewayWithSlowProvider(t, 0)
	var interactive bool
	registerReplyCommand(t, &interactive)
	r := &replyRenderer{}
	if err := g.Handle(context.Background(), inb("k1", "/t-reply"), func() Renderer { return r }); err != nil {
		t.Fatal(err)
	}
	want := [][]Button{{{Text: "A", Data: "/a"}}}
	if len(r.replies) != 1 || r.replies[0].Text != "x" || !reflect.DeepEqual(r.replies[0].Buttons, want) {
		t.Fatalf("%+v", r.replies)
	}
	if !interactive || len(r.acks) != 0 {
		t.Fatal(interactive, r.acks)
	}
}

// TurnAnswered runs after a turn that ends with a reply. A failed turn does not call it, and
// a nil hook does nothing.
func TestTurnAnsweredRunsAfterAReply(t *testing.T) {
	ctx := context.Background()
	fp := &fakeProv{script: []step{{err: errors.New("provider down")}}}
	d := testDeps(t, fp)
	var n atomic.Int32
	d.TurnAnswered = func() { n.Add(1) }
	g := &Gateway{Deps: d}
	f := &recFactory{}

	end := g.turn(ctx, &pendingTurn{in: inb("k1", "hi"), newRenderer: f.new})
	if end.err == nil {
		t.Fatal("the first turn must fail")
	}
	if n.Load() != 0 {
		t.Fatal("a failed turn must not call TurnAnswered")
	}

	end = g.turn(ctx, &pendingTurn{in: inb("k1", "hi again"), newRenderer: f.new})
	if end.err != nil || end.res.Final != "ok" {
		t.Fatalf("%+v", end)
	}
	if n.Load() != 1 {
		t.Fatalf("an answered turn must call TurnAnswered once, got %d", n.Load())
	}

	d.TurnAnswered = nil
	if end := g.turn(ctx, &pendingTurn{in: inb("k1", "third"), newRenderer: f.new}); end.err != nil {
		t.Fatal(end.err)
	}
}

func TestRunCommandFallsBackToAckText(t *testing.T) {
	g, _ := gatewayWithSlowProvider(t, 0)
	interactive := true
	registerReplyCommand(t, &interactive)
	r := &recRenderer{}
	if err := g.Handle(context.Background(), inb("k1", "/t-reply"), func() Renderer { return r }); err != nil {
		t.Fatal(err)
	}
	if interactive || !reflect.DeepEqual(r.acks, []string{"x"}) {
		t.Fatal(interactive, r.acks)
	}
}

func TestTurnUserReachesNewTurnEnv(t *testing.T) {
	ctx := context.Background()
	g := &Gateway{Deps: testDeps(t, &fakeProv{})}
	var mu sync.Mutex
	var users []string
	g.Deps.NewTurnEnv = func(sess *sessions.Session, _ string, userID string) *tools.Env {
		mu.Lock()
		users = append(users, userID)
		mu.Unlock()
		return &tools.Env{SessionID: sess.ID, SessionKey: sess.Key}
	}
	key := "telegram:group:-100:17"
	a := inb(key, "hi")
	a.UserID = "7"
	b := inb(key, "next")
	b.UserID = "8"
	for _, in := range []Inbound{a, b} {
		if err := g.Handle(ctx, in, func() Renderer { return &recRenderer{} }); err != nil {
			t.Fatal(err)
		}
	}
	// An enqueued turn has no user.
	if err := g.EnqueueAs(ctx, key, "batch result", true, tools.OutsideFacts{}); err != nil {
		t.Fatal(err)
	}
	if !g.Wait(5 * time.Second) {
		t.Fatal("the turns did not end")
	}
	mu.Lock()
	got := slices.Clone(users)
	mu.Unlock()
	if !slices.Equal(got, []string{"7", "8", ""}) {
		t.Fatalf("%q", got)
	}
	// The session keeps the user who created it.
	if s, err := g.Deps.Store.Active(ctx, key); err != nil || s.UserID != "7" {
		t.Fatal(s, err)
	}
	// With no NewTurnEnv, the turn uses NewEnv.
	g.Deps.NewTurnEnv = nil
	called := false
	g.Deps.NewEnv = func(sess *sessions.Session, _ string) *tools.Env {
		called = true
		return &tools.Env{SessionID: sess.ID, SessionKey: sess.Key}
	}
	_ = g.Handle(ctx, b, func() Renderer { return &recRenderer{} })
	if !called {
		t.Fatal("NewEnv was not called")
	}
}

// recordTurnUsers sets NewTurnEnv of g. It returns a function that gives the user of each
// turn that started, in order.
func recordTurnUsers(g *Gateway) func() []string {
	var mu sync.Mutex
	var users []string
	g.Deps.NewTurnEnv = func(sess *sessions.Session, _ string, userID string) *tools.Env {
		mu.Lock()
		users = append(users, userID)
		mu.Unlock()
		return &tools.Env{SessionID: sess.ID, SessionKey: sess.Key}
	}
	return func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(users) }
}

// sharedInb is a text of the user uid in a shared session. The channel clears UserID and
// keeps the sender in SenderID.
func sharedInb(key, uid, text string) Inbound {
	in := inb(key, text)
	in.SenderID, in.Shared = uid, true
	return in
}

func TestSenderIDReachesNewTurnEnv(t *testing.T) {
	ctx := context.Background()
	g := &Gateway{Deps: testDeps(t, &fakeProv{})}
	users := recordTurnUsers(g)
	key := "telegram:group:-100"
	if err := g.Handle(ctx, sharedInb(key, "9", "hi"), func() Renderer { return &recRenderer{} }); err != nil {
		t.Fatal(err)
	}
	// An enqueued turn copies the route of the newest message, but it has no sender.
	if err := g.EnqueueAs(ctx, key, "batch result", true, tools.OutsideFacts{}); err != nil {
		t.Fatal(err)
	}
	if !g.Wait(5 * time.Second) {
		t.Fatal("the turns did not end")
	}
	if got := users(); !slices.Equal(got, []string{"9", ""}) {
		t.Fatalf("%q", got)
	}
	// The shared session has no user.
	if s, err := g.Deps.Store.Active(ctx, key); err != nil || s.UserID != "" {
		t.Fatal(s, err)
	}
}

// leftoverSteerUsers runs a turn of the user "7" on a shared key, sends texts while the turn
// runs, and returns the user of each turn. The texts that the turn did not read become the
// next turn.
func leftoverSteerUsers(t *testing.T, texts ...Inbound) []string {
	t.Helper()
	ctx := context.Background()
	g, fp := gatewayWithGatedProvider(t)
	// The window is long enough to merge the texts into one steer.
	g.debounce = NewDebouncer(50*time.Millisecond, time.Second)
	users := recordTurnUsers(g)
	f := &recFactory{}
	done := make(chan struct{})
	go func() { _ = g.Handle(ctx, sharedInb("k", "7", "first"), f.new); close(done) }()
	waitFor(t, func() bool { return len(fp.lastUserTexts()) == 1 })
	rs, _ := g.Running("k")
	for _, in := range texts {
		_ = g.Handle(ctx, in, f.new)
	}
	waitFor(t, func() bool { return rs.Steer.Pending() != "" })
	// One release is for each of the two turns.
	fp.release()
	fp.release()
	<-done
	if !g.Wait(5 * time.Second) {
		t.Fatal("the turns did not end")
	}
	if got := fp.lastUserTexts(); len(got) != 2 {
		t.Fatal(got)
	}
	return users()
}

func TestLeftoverSteerKeepsItsSender(t *testing.T) {
	got := leftoverSteerUsers(t, sharedInb("k", "8", "a"), sharedInb("k", "8", "b"))
	if !slices.Equal(got, []string{"7", "8"}) {
		t.Fatalf("%q", got)
	}
}

func TestLeftoverSteerOfTwoSendersHasNoSender(t *testing.T) {
	got := leftoverSteerUsers(t, sharedInb("k", "8", "a"), sharedInb("k", "7", "b"))
	if !slices.Equal(got, []string{"7", ""}) {
		t.Fatalf("%q", got)
	}
}

// silentRec is a Renderer and a SilentAcker, but not a ReplyRenderer.
type silentRec struct {
	recRenderer
	silent []string
}

func (r *silentRec) AckSilent(text string) {
	r.mu.Lock()
	r.silent = append(r.silent, text)
	r.mu.Unlock()
}

// A line of a queued system turn goes out with no sound. Ack keeps the sound. sendRenderer
// is not a ReplyRenderer, so the other cards keep their command lines there.
func TestSendRendererAckSilent(t *testing.T) {
	ch := &recChannel{sent: make(chan Outbound, 2)}
	to := Target{Source: "telegram", ChatID: "42"}
	s := &sendRenderer{ctx: context.Background(), ch: ch, to: to, log: slog.New(slog.DiscardHandler)}
	var _ SilentAcker = s
	if _, ok := any(s).(ReplyRenderer); ok {
		t.Fatal("sendRenderer must not be a ReplyRenderer")
	}
	s.AckSilent("💾 Memory updated (add)")
	if m := <-ch.sent; m.Text != "💾 Memory updated (add)" || !m.NoSound || ch.to != to {
		t.Fatalf("%+v %+v", m, ch.to)
	}
	s.Ack("x")
	if m := <-ch.sent; m.Text != "x" || m.NoSound {
		t.Fatalf("%+v", m)
	}
	s.AckSilent(" \n ")
	select {
	case m := <-ch.sent:
		t.Fatalf("an empty line must send nothing: %q", m.Text)
	default:
	}
}

// A raw error in the reply is redacted, then escaped. A reply text of Tether Agent keeps its
// Markdown. A nil redact only escapes.
func TestSendRendererDoneErrorText(t *testing.T) {
	ch := &recChannel{sent: make(chan Outbound, 3)}
	to := Target{Source: "telegram", ChatID: "42"}
	s := &sendRenderer{ctx: context.Background(), ch: ch, to: to, log: slog.New(slog.DiscardHandler),
		redact: func(s string) string { return strings.ReplaceAll(s, "sk-live-123456", "[REDACTED]") }}
	s.Done("Hi", errors.New("provider primary: 401 key sk-live-123456 *bad* `x`"))
	if m := <-ch.sent; m.Text != "Hi\n\nerror: provider primary: 401 key \\[REDACTED\\] \\*bad\\* \\`x\\`" {
		t.Fatalf("%q", m.Text)
	}
	quota := &replyError{text: "⚠️ The quota of `primary` is used up.", err: errors.New("429")}
	s.Done("", quota)
	if m := <-ch.sent; m.Text != "error: ⚠️ The quota of `primary` is used up." {
		t.Fatalf("%q", m.Text)
	}
	s.redact = nil
	s.Done("", errors.New("bad a_b"))
	if m := <-ch.sent; m.Text != "error: bad a\\_b" {
		t.Fatalf("%q", m.Text)
	}
}
