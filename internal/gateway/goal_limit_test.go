package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// quotaProv answers "ok", or fails each call with err before the first byte.
type quotaProv struct {
	mu   sync.Mutex
	err  error
	reqs []provider.Request
}

func (p *quotaProv) Name() string  { return "primary" }
func (p *quotaProv) Model() string { return "fake-model" }

func (p *quotaProv) Stream(_ context.Context, req provider.Request) (<-chan provider.Event, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reqs = append(p.reqs, req)
	if p.err != nil {
		return nil, fmt.Errorf("provider primary: %w: %w", provider.ErrBeforeFirstByte, p.err)
	}
	ch := make(chan provider.Event, 2)
	ch <- provider.Event{Type: provider.EventText, Delta: "ok"}
	ch <- provider.Event{Type: provider.EventDone, FinishReason: "stop", Usage: &provider.Usage{}}
	close(ch)
	return ch, nil
}

func (p *quotaProv) set(err error) { p.mu.Lock(); p.err = err; p.mu.Unlock() }

func (p *quotaProv) requests() []provider.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.reqs)
}

// goLimit is the used-up quota of OpenCode Go. A zero reset is not known.
func goLimit(reset time.Time) error {
	e := &provider.HTTPStatusError{Code: 429, ResetAt: reset,
		Body: `{"type":"error","error":{"type":"GoUsageLimitError","message":"Go usage limit exceeded"}}`}
	if !reset.IsZero() {
		e.ResetSource = provider.ResetBody
	}
	return e
}

// goalLimitGateway returns a gateway over prov with an active goal on key "k" and the limit wait on.
func goalLimitGateway(t *testing.T, prov *quotaProv, judge provider.Provider) (*Gateway, *sessions.Session) {
	t.Helper()
	d := providerDeps(t, sessions.New(openTestDB(t)), prov)
	d.Goals = goals.NewManager(goals.Deps{
		Store: &goals.Store{DB: openTestDB(t)}, Sessions: d.Store,
		Cfg:          func() config.GoalsConfig { return config.Default().Goals },
		ProviderFor:  func(*sessions.Session) provider.Provider { return judge },
		LimitWaitMax: func() time.Duration { return 8 * 24 * time.Hour },
		Now:          time.Now, Log: slog.New(slog.DiscardHandler),
	})
	g := &Gateway{Deps: d}
	t.Cleanup(func() { g.GoalWaker().Stop() })
	sess, _ := activeGoal(t, g, "k")
	return g, sess
}

// repliesOf returns the replies of renderer i.
func (f *replyFactory) repliesOf(i int) []Reply {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.list[i].mu.Lock()
	defer f.list[i].mu.Unlock()
	return slices.Clone(f.list[i].replies)
}

var goalLimitButtons = [][]Button{{{Text: "❌ Cancel", Data: "/goal pause"}}, {{Text: "▶ Try now", Data: "/goal unwait"}}}

func TestFormatLimitNotices(t *testing.T) {
	now := time.Date(2026, 11, 1, 9, 30, 0, 0, time.UTC)
	i := limitwait.Info{Entry: "opencode-go", ResetAt: now.Add(5 * time.Hour), Next: now.Add(5*time.Hour + time.Minute), Now: now}
	rep := FormatNotice(goals.Notice{Kind: goals.NoticeParkedLimit, Limit: i})
	if want := "⏸ **Goal paused: the quota of `opencode-go` is used up**\nThe goal continues at 14:31 UTC."; rep.Text != want || !reflect.DeepEqual(rep.Buttons, goalLimitButtons) {
		t.Fatalf("%+v", rep)
	}
	rep = FormatNotice(goals.Notice{Kind: goals.NoticeLimitPause, Limit: i, StopButtons: true})
	if rep.Text != limitwait.EndText(i) || !reflect.DeepEqual(rep.Buttons, StopButtons()) {
		t.Fatalf("%+v", rep)
	}
	rep = FormatNotice(goals.Notice{Kind: goals.NoticeNoCredit, Limit: i, StopButtons: true})
	if rep.Text != limitwait.NoCreditText("opencode-go") || !reflect.DeepEqual(rep.Buttons, StopButtons()) {
		t.Fatalf("%+v", rep)
	}
}

func TestSendReplyNoticePaths(t *testing.T) {
	ctx := context.Background()
	ch := &recChannel{sent: make(chan Outbound, 4)}
	g := &Gateway{Deps: testDeps(t, &fakeProv{}), Channels: map[string]Channel{"telegram": ch}}
	sess := &sessions.Session{ID: "s1", Source: "telegram", ChatID: "1", UserID: "7"}
	card := Reply{Text: "card", Buttons: goalLimitButtons}
	hinted := "card\n" + limitwait.HintCommands

	rr := &replyRenderer{}
	g.sendReplyNotice(ctx, "k1", sess, rr, card)
	pr := &recRenderer{}
	g.sendReplyNotice(ctx, "k1", sess, pr, card)
	g.sendReplyNotice(ctx, "k1", sess, pr, Reply{Text: "stop", Buttons: StopButtons()})
	g.sendReplyNotice(ctx, "k1", sess, nil, card)
	if len(rr.replies) != 1 || !reflect.DeepEqual(rr.replies[0], card) || !slices.Equal(pr.acks, []string{hinted, "stop"}) {
		t.Fatalf("%+v %q", rr.replies, pr.acks)
	}
	if m := <-ch.sent; m.Text != hinted {
		t.Fatalf("%q", m.Text)
	}
	// A renderer with no buttons uses SendNotice, which keeps the buttons.
	var got []Reply
	g.Deps.SendNotice = func(_ context.Context, _ string, _ *sessions.Session, r Reply) error {
		got = append(got, r)
		return nil
	}
	pr = &recRenderer{}
	g.sendReplyNotice(ctx, "k1", sess, pr, card)
	g.sendReplyNotice(ctx, "k1", sess, nil, Reply{})
	if len(got) != 1 || !reflect.DeepEqual(got[0], card) || len(pr.acks) != 0 {
		t.Fatalf("%+v %q", got, pr.acks)
	}
}

func TestGoalWaitsAtTheLimit(t *testing.T) {
	ctx := context.Background()
	prov := &quotaProv{err: goLimit(time.Now().Add(72 * time.Hour))}
	g, sess := goalLimitGateway(t, prov, &judgeProv{})
	f := &replyFactory{}
	first := inb("k", "first")
	first.SenderID = "7"
	_ = g.Handle(ctx, first, f.new)
	st := wakeState(t, g.Deps.Goals, sess.ID)
	reps := f.repliesOf(0)
	if !st.LimitWaiting() || st.LimitUser != "7" || st.LimitEntry != "primary" || st.ConsecutiveTurnFailures != 0 || g.GoalWaker().armed() != 1 ||
		len(reps) != 1 || !strings.HasPrefix(reps[0].Text, "⏸ **Goal paused: the quota of `primary` is used up**\n") ||
		!reflect.DeepEqual(reps[0].Buttons, goalLimitButtons) {
		t.Fatalf("%+v %+v", st, reps)
	}
	// The owner gets the time. A system turn and a member text send nothing.
	_ = g.Handle(ctx, inb("k", "also check the logs"), f.new)
	reps = f.repliesOf(1)
	if len(reps) != 1 || !strings.HasPrefix(reps[0].Text, "⏸ Still paused. I read your message at ") || reps[0].Buttons != nil {
		t.Fatalf("%+v", reps)
	}
	if err := g.EnqueueAs(ctx, "k", "[batch b1 done]", true, tools.OutsideFacts{}); err != nil {
		t.Fatal(err)
	}
	if !g.Wait(5 * time.Second) {
		t.Fatal("wait")
	}
	member := inb("k", "hello")
	member.Owner, member.Shared = false, true
	_ = g.Handle(ctx, member, f.new)
	if a, b := f.repliesOf(2), f.repliesOf(3); len(a) != 0 || len(b) != 0 {
		t.Fatalf("%+v %+v", a, b)
	}
}

func TestGoalStepReturnsTheResult(t *testing.T) {
	ctx := context.Background()
	prov := &quotaProv{err: goLimit(time.Time{})}
	g, sess := goalLimitGateway(t, prov, &judgeProv{})
	g.mu.Lock()
	g.key("k").running = &RunState{}
	g.mu.Unlock()
	p := &pendingTurn{in: inb("k", "x")}
	end := turnEnd{err: fmt.Errorf("agent: %w", quotaFailure()), sess: sess, r: &recRenderer{}, ran: true}
	if res := g.goalStep(ctx, p, end); !res.Ran || !res.LimitPark {
		t.Fatalf("%+v", res)
	}
	end.ran = false
	if res := g.goalStep(ctx, p, end); res.Ran || res.LimitPark {
		t.Fatalf("a turn that did not run has no step: %+v", res)
	}
}

// A member message that gets the limit does not park the goal and shows no state of the account.
func TestGoalStepIgnoresALimitOfAMember(t *testing.T) {
	ctx := context.Background()
	g, sess := goalLimitGateway(t, &quotaProv{err: goLimit(time.Time{})}, &judgeProv{})
	g.mu.Lock()
	g.key("k").running = &RunState{}
	g.mu.Unlock()
	noCredit := &provider.ClassedError{Entry: "primary", Class: provider.ClassNoCredit, Err: &provider.HTTPStatusError{Code: 402}}
	for _, err := range []error{quotaFailure(), noCredit} {
		r := &recRenderer{}
		end := turnEnd{err: err, sess: sess, r: r, ran: true}
		if res := g.goalStep(ctx, &pendingTurn{in: member("k", "x")}, end); res.Ran || len(r.acks) != 0 {
			t.Fatalf("%+v %q", res, r.acks)
		}
		if st := loadGoal(t, g.Deps, sess.ID); st.Status != goals.StatusActive || st.LimitWaiting() {
			t.Fatalf("%+v", st)
		}
	}
}
