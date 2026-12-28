package gateway

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// A wake after a barrier and a retry carry the outside facts of the last turn of the goal.
func TestWakeCarriesTheOutsideFactsOfTheLastTurn(t *testing.T) {
	facts := tools.OutsideFacts{Sources: []string{"web_fetch"}, Hosts: []string{"x.io"}}
	m, st, _ := newWakeRig(t)
	sid, s := parkGoal(t, m, st, func(s *goals.State) {
		s.LastOutside = &facts
		s.WaitFor(0.05, 0, "the build", time.Now())
	})
	rec := &fireRec{}
	w := &GoalWaker{Goals: m, Fire: rec.fire}
	t.Cleanup(w.Stop)
	w.Arm("k1", sid, s)
	waitFor(t, func() bool { return len(rec.list()) == 1 })
	if c := rec.list()[0]; c.LineKind != goals.LineLifted || c.Limit || !reflect.DeepEqual(c.Outside, facts) {
		t.Fatalf("%+v", c)
	}
	waitFor(t, func() bool { return wakeState(t, m, sid).WaitingUntil == 0 })
	w.ArmRetry("k1", sid, s.Epoch, 20*time.Millisecond)
	waitFor(t, func() bool { return len(rec.list()) == 2 })
	if c := rec.list()[1]; c.LineKind != goals.LineRetry || !reflect.DeepEqual(c.Outside, facts) {
		t.Fatalf("%+v", c)
	}
}

// A goal with no stored facts gives a continuation with no facts.
func TestLiftedContinuationWithNoFacts(t *testing.T) {
	st := goals.NewState("ship the fix", goals.Contract{}, 20, time.Now())
	if c := liftedContinuation("s1", st); !reflect.DeepEqual(c.Outside, tools.OutsideFacts{}) {
		t.Fatalf("%+v", c)
	}
	// After a limit wait, the turn starts with the facts of both fields.
	last, limit := tools.OutsideFacts{Sources: []string{"web_fetch"}}, tools.OutsideFacts{Sources: []string{"web_search"}}
	want := tools.OutsideFacts{Sources: []string{"web_fetch", "web_search"}}
	st.LastOutside, st.LimitOutside, st.LimitEntry = &last, &limit, "opencode-go"
	if c := liftedContinuation("s1", st); !c.Limit || !reflect.DeepEqual(c.Outside, want) {
		t.Fatalf("%+v", c)
	}
}

func TestGoalTurnInTheQueueKeepsTheOutsideFacts(t *testing.T) {
	ctx := context.Background()
	g, _, _ := goalGateway(t, 0)
	sess, st := activeGoal(t, g, "k1")
	g.mu.Lock()
	g.key("k1").busy = true
	g.mu.Unlock()
	c := goalCont(sess, st)
	c.Outside = tools.OutsideFacts{Sources: []string{"web_fetch"}}
	if err := g.enqueueGoal(ctx, "k1", c); err != nil {
		t.Fatal(err)
	}
	if q := queuedGoalTurns(g, "k1"); len(q) != 1 || q[0].limit != nil || !reflect.DeepEqual(q[0].goalOutside, c.Outside) {
		t.Fatalf("%+v", q)
	}
}

// A goal turn starts with its facts. A new chat turn starts with no source.
func TestGoalTurnStartsWithTheOutsideFacts(t *testing.T) {
	ctx := context.Background()
	g := &Gateway{Deps: providerDeps(t, sessions.New(openTestDB(t)), &quotaProv{})}
	newR := func() Renderer { return &goalLineRenderer{} }
	end := g.turn(ctx, &pendingTurn{in: inb("k", "go on"), newRenderer: newR, kind: turnSystem,
		goalOutside: tools.OutsideFacts{Sources: []string{"web_fetch"}}})
	if end.err != nil || !slices.Contains(end.res.Outside.Sources, "web_fetch") {
		t.Fatalf("the outside facts are lost: %+v, %v", end.res.Outside, end.err)
	}
	end = g.turn(ctx, &pendingTurn{in: inb("k", "a new message"), newRenderer: newR})
	if end.err != nil || len(end.res.Outside.Sources) != 0 {
		t.Fatalf("a new chat turn has the sources %v, %v", end.res.Outside.Sources, end.err)
	}
}

// The goal loop of the CLI gives the facts of each turn to the next turn.
func TestCLIGoalLoopCarriesTheOutsideFacts(t *testing.T) {
	judge := &fakeProv{script: []step{
		{text: `{"verdict": "continue", "reason": "not yet"}`},
		{text: `{"verdict": "done", "reason": "all pass"}`},
	}}
	d := cliGoalDeps(t, judge)
	facts := tools.OutsideFacts{Sources: []string{"web_fetch"}}
	var seen []tools.OutsideFacts
	var out bytes.Buffer
	c := &CLI{In: strings.NewReader("/goal fix the cron tests\nhello\n"), Out: &out, Key: "cli:test", Deps: d,
		Interrupts: make(chan os.Signal)}
	c.Turn = func(context.Context, *sessions.Session, string, io.Writer) (agent.TurnResult, error) {
		seen = append(seen, c.goalOutside)
		return agent.TurnResult{Final: "worked", Outside: facts}, nil
	}
	if err := c.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []tools.OutsideFacts{{}, facts, {}}
	if !reflect.DeepEqual(seen, want) {
		t.Fatalf("got %+v, want %+v\n%s", seen, want, out.String())
	}
}

// setLastOutside gives the goal of the session the outside facts f.
func setLastOutside(t *testing.T, g *Gateway, sessionID string, f tools.OutsideFacts) {
	t.Helper()
	if _, err := g.Deps.Goals.Update(context.Background(), sessionID, func(st *goals.State, _ bool) error {
		st.LastOutside = &f
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// The turns that a restart resumes start with the outside facts of the active goal.
func TestResumedTurnsStartWithTheOutsideFactsOfTheGoal(t *testing.T) {
	facts := tools.OutsideFacts{Sources: []string{"web_fetch"}}
	for _, c := range []struct {
		name         string
		inStep, done bool
		want         []tools.OutsideFacts
	}{
		{"cut turn", false, false, []tools.OutsideFacts{facts, facts}},
		{"cut step", true, false, []tools.OutsideFacts{facts}},
		{"finished goal", false, true, []tools.OutsideFacts{{}, {}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			g, _, sess, _ := goalResumeGateway(t)
			setGoal(t, g.Deps, sess.ID, "ship it")
			setLastOutside(t, g, sess.ID, facts)
			if c.done {
				if _, err := g.Deps.Goals.Update(ctx, sess.ID, func(st *goals.State, _ bool) error {
					st.SetStatus(goals.StatusDone, "")
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			putMarker(t, g.Deps.Store, "k", sess.ID, []sessions.QueuedText{{Text: "later"}}, time.Now(), 0)
			if err := g.Deps.Store.SetMarkerInStep(ctx, "k", c.inStep); err != nil {
				t.Fatal(err)
			}
			// A key that is busy keeps the resumed turns in its queue.
			g.mu.Lock()
			g.key("k").busy = true
			g.mu.Unlock()
			if _, err := g.ResumeInterrupted(ctx, time.Now(), time.Hour); err != nil {
				t.Fatal(err)
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			var got []tools.OutsideFacts
			for _, p := range g.key("k").queue {
				got = append(got, p.goalOutside)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

// A turn whose goal step does not run gives its outside facts to the goal.
func TestTurnWithNoGoalStepKeepsTheOutsideFacts(t *testing.T) {
	facts := tools.OutsideFacts{Sources: []string{"web_fetch"}}
	for _, c := range []struct {
		name string
		prep func(t *testing.T, g *Gateway, p *pendingTurn, end *turnEnd)
	}{
		{"stop", func(_ *testing.T, _ *Gateway, p *pendingTurn, _ *turnEnd) { p.setStop(stopDropped) }},
		{"stop of the gateway", func(_ *testing.T, g *Gateway, _ *pendingTurn, _ *turnEnd) { g.stopping.Store(true) }},
		{"pause", func(t *testing.T, g *Gateway, _ *pendingTurn, end *turnEnd) {
			if ok, err := pauseGoal(context.Background(), g.Deps, end.sess.ID, reasonUserPaused); !ok || err != nil {
				t.Fatal(ok, err)
			}
		}},
		{"limit of a member", func(_ *testing.T, _ *Gateway, p *pendingTurn, end *turnEnd) {
			p.in.Owner = false
			end.err = &provider.ClassedError{Entry: "go", Class: provider.ClassQuota, Err: errors.New("used up")}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			g, _, _, sess := stepGateway(t, &judgeProv{})
			p := &pendingTurn{in: inb("k", "go on"), newRenderer: (&recFactory{}).new}
			p.in.Owner = true
			end := turnEnd{ran: true, sess: sess, res: agent.TurnResult{Final: "worked", Outside: facts}}
			g.mu.Lock()
			g.key("k").running = &RunState{Steer: agent.NewSteerQueue()}
			g.mu.Unlock()
			c.prep(t, g, p, &end)
			before := loadGoal(t, g.Deps, sess.ID)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if res := g.goalStep(ctx, p, end); res.Ran {
				t.Fatalf("%+v", res)
			}
			after := loadGoal(t, g.Deps, sess.ID)
			if !reflect.DeepEqual(after.TurnOutside(), facts) {
				t.Fatalf("the facts are lost: %+v", after.LastOutside)
			}
			after.LastOutside = nil
			if !reflect.DeepEqual(after, before) {
				t.Fatalf("got %+v, want %+v", after, before)
			}
		})
	}
}

// Ctrl-C ends a CLI goal turn with no step, and the paused goal keeps the outside facts.
func TestCLIInterruptKeepsTheOutsideFacts(t *testing.T) {
	d := cliGoalDeps(t, &fakeProv{})
	facts := tools.OutsideFacts{Sources: []string{"web_fetch"}}
	ints := make(chan os.Signal, 1)
	c := &CLI{In: strings.NewReader("/goal fix the cron tests\n"), Out: io.Discard, Key: "cli:test", Deps: d, Interrupts: ints}
	c.Turn = func(ctx context.Context, _ *sessions.Session, _ string, _ io.Writer) (agent.TurnResult, error) {
		ints <- os.Interrupt
		<-ctx.Done()
		return agent.TurnResult{Outside: facts}, ctx.Err()
	}
	if err := c.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := goalOf(t, d, "cli:test"); st.Status != goals.StatusPaused || !reflect.DeepEqual(st.TurnOutside(), facts) {
		t.Fatalf("%+v", st)
	}
}

// A goal turn that waited in the queue also starts with the outside facts that a turn before
// it gave to the goal.
func TestQueuedGoalTurnStartsWithTheNewestOutsideFacts(t *testing.T) {
	facts := tools.OutsideFacts{Sources: []string{"web_fetch"}}
	for _, limit := range []bool{false, true} {
		g := &Gateway{Deps: providerDeps(t, sessions.New(openTestDB(t)), &quotaProv{})}
		g.Deps.Goals = newGoalManager(t, g.Deps.Store, fixedJudge{reply: doneVerdict})
		sess, st := activeGoal(t, g, "k")
		p := &pendingTurn{in: inb("k", "go on"), newRenderer: func() Renderer { return &goalLineRenderer{} },
			kind: turnGoal, goalSession: sess.ID, goalEpoch: st.Epoch}
		if limit {
			p.limit = &limitRun{}
		}
		setLastOutside(t, g, sess.ID, facts)
		end := g.turn(context.Background(), p)
		if end.err != nil || !slices.Contains(end.res.Outside.Sources, "web_fetch") {
			t.Fatalf("limit %v: the outside facts are lost: %+v, %v", limit, end.res.Outside, end.err)
		}
	}
}

func TestCLIWakeStartsWithTheNewestOutsideFacts(t *testing.T) {
	ctx := context.Background()
	d := cliGoalDeps(t, fixedJudge{reply: doneVerdict})
	facts := tools.OutsideFacts{Sources: []string{"web_fetch"}}
	c := &CLI{Out: io.Discard, Key: "cli:test", Deps: d}
	g := &Gateway{Deps: d}
	sess, st := activeGoal(t, g, "cli:test")
	setLastOutside(t, g, sess.ID, facts)
	var got []tools.OutsideFacts
	turn := func(context.Context, *sessions.Session, string, io.Writer) (agent.TurnResult, error) {
		got = append(got, c.goalOutside)
		return agent.TurnResult{Final: "worked"}, nil
	}
	c.runWake(ctx, turn, sess, goalCont(sess, st), nil, nil, &lineFeed{})
	if want := []tools.OutsideFacts{facts}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// A turn that EnqueueAs starts has the outside facts of the caller. The next turn of the key
// has none of them.
func TestEnqueueAsStartsWithTheOutsideFacts(t *testing.T) {
	ctx := context.Background()
	g, fp := gatewayWithGatedProvider(t)
	f := &recFactory{}
	g.Submit(ctx, inb("k", "first"), f.new, nil)
	waitFor(t, func() bool { return requests(fp) == 1 })
	facts := tools.OutsideFacts{Sources: []string{"web_fetch"}, Hosts: []string{"a.example"}}
	if err := g.EnqueueAs(ctx, "k", "[batch done]", true, facts); err != nil {
		t.Fatal(err)
	}
	if err := g.EnqueueAs(ctx, "k", "plain", true, tools.OutsideFacts{}); err != nil {
		t.Fatal(err)
	}
	// One release is for each of the three turns.
	for range 3 {
		fp.release()
	}
	if !g.Wait(10 * time.Second) {
		t.Fatal("the turns did not end")
	}
	sess, err := g.Deps.Store.Active(ctx, "k")
	if err != nil || sess == nil {
		t.Fatal(sess, err)
	}
	msgs, err := g.Deps.Store.Messages(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, m := range msgs {
		if m.Msg.Role == provider.RoleUser {
			got[m.Msg.Content] = m.Meta.Outside
		}
	}
	want := map[string][]string{"first": nil, "[batch done]": {"web_fetch"}, "plain": nil}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// The marker of a queued turn holds its outside facts. A turn with no facts has none.
func TestQueuedTextsKeepTheOutsideFacts(t *testing.T) {
	q := []*pendingTurn{
		{in: inb("k", "[batch done]"), kind: turnSystem, goalOutside: tools.OutsideFacts{Sources: []string{"web_fetch"}, Hosts: []string{"a.example"}}},
		{in: inb("k", "plain")},
	}
	want := []sessions.QueuedText{
		{Text: "[batch done]", Owner: new(true), Outside: `{"Sources":["web_fetch"],"Hosts":["a.example"],"ToolCounts":null}`},
		{Text: "plain", Owner: new(true)},
	}
	if got := queuedTexts(q); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// A queued turn that a restart resumes starts with its own facts and the facts of the active
// goal. A value that does not parse gives one generic source, never an empty set.
func TestResumedTextsStartWithTheirOutsideFacts(t *testing.T) {
	own := `{"Sources":["web_fetch"],"Hosts":["a.example"],"ToolCounts":null}`
	for _, c := range []struct {
		name, outside string
		goal          bool
		want          tools.OutsideFacts
	}{
		{"no facts", "", false, tools.OutsideFacts{}},
		{"own facts", own, false, tools.OutsideFacts{Sources: []string{"web_fetch"}, Hosts: []string{"a.example"}}},
		{"own facts and a goal", own, true, tools.OutsideFacts{Sources: []string{"mcp_x", "web_fetch"}, Hosts: []string{"a.example"}}},
		{"damaged", `{"Sources":[`, false, tools.OutsideFacts{Sources: []string{"limit_wait"}}},
		{"damaged and a goal", `{"Sources":[`, true, tools.OutsideFacts{Sources: []string{"limit_wait", "mcp_x"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			g, _, sess, _ := goalResumeGateway(t)
			if c.goal {
				setGoal(t, g.Deps, sess.ID, "ship it")
				setLastOutside(t, g, sess.ID, tools.OutsideFacts{Sources: []string{"mcp_x"}})
			}
			putMarker(t, g.Deps.Store, "k", sess.ID, []sessions.QueuedText{{Text: "[batch done]", Outside: c.outside}}, time.Now(), 0)
			// The key is busy, so the resumed turns stay in the queue.
			g.mu.Lock()
			g.key("k").busy = true
			g.mu.Unlock()
			if _, err := g.ResumeInterrupted(ctx, time.Now(), time.Hour); err != nil {
				t.Fatal(err)
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			q := g.key("k").queue
			if len(q) != 2 {
				t.Fatalf("got %d turns in the queue, want 2", len(q))
			}
			if !reflect.DeepEqual(q[1].goalOutside, c.want) {
				t.Fatalf("got the facts %+v in the second turn, want %+v", q[1].goalOutside, c.want)
			}
		})
	}
}

// restartQueue resumes the marker of the key "k" while the key is busy, and returns the turns
// that wait in its queue. The queue is empty before the resume, as after a restart.
func restartQueue(t *testing.T, g *Gateway) []*pendingTurn {
	t.Helper()
	g.mu.Lock()
	ks := g.key("k")
	ks.busy, ks.queue = true, nil
	g.mu.Unlock()
	if _, err := g.ResumeInterrupted(context.Background(), time.Now(), time.Hour); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.key("k").queue)
}

// The stored facts of a queued text include the facts of the goal after a restart, so one more
// restart must not count the tool calls again.
func TestResumedTextsKeepTheirToolCounts(t *testing.T) {
	g, _, sess, _ := goalResumeGateway(t)
	setGoal(t, g.Deps, sess.ID, "ship it")
	setLastOutside(t, g, sess.ID, tools.OutsideFacts{Sources: []string{"mcp_x"}, ToolCounts: map[string]int{"mcp_x": 2, "web_fetch": 1}})
	queued := []sessions.QueuedText{{Text: "[batch done]",
		Outside: `{"Sources":["web_fetch"],"Hosts":["a.example"],"ToolCounts":{"web_fetch":3}}`}}
	want := tools.OutsideFacts{Sources: []string{"mcp_x", "web_fetch"}, Hosts: []string{"a.example"},
		ToolCounts: map[string]int{"mcp_x": 2, "web_fetch": 3}}
	for restart := 1; restart <= 2; restart++ {
		putMarker(t, g.Deps.Store, "k", sess.ID, queued, time.Now(), 0)
		q := restartQueue(t, g)
		if len(q) != 2 {
			t.Fatalf("restart %d: got %d turns in the queue, want 2", restart, len(q))
		}
		if !reflect.DeepEqual(q[1].goalOutside, want) {
			t.Fatalf("restart %d: got %+v, want %+v", restart, q[1].goalOutside, want)
		}
		queued = queuedTexts(q[1:])
	}
}

// A turn that a restart cut resumes with the outside sources of its own stored rows. The rows
// of an earlier turn do not count.
func TestResumedTurnStartsWithTheOutsideFactsOfTheCutTurn(t *testing.T) {
	row := func(role provider.Role, tool string, outside ...string) sessions.StoredMessage {
		return sessions.StoredMessage{Msg: provider.Message{Role: role, Content: "x", ToolName: tool}, Meta: sessions.MessageMeta{Outside: outside}}
	}
	observed := row(provider.RoleUser, "")
	observed.Meta.Observed = true
	earlier := []sessions.StoredMessage{row(provider.RoleUser, ""), row(provider.RoleTool, "web_search", "web_search"), row(provider.RoleAssistant, "")}
	for _, c := range []struct {
		name string
		rows []sessions.StoredMessage
		goal bool
		want tools.OutsideFacts
	}{
		{"no rows", nil, false, tools.OutsideFacts{}},
		{"no outside content", []sessions.StoredMessage{row(provider.RoleUser, ""), row(provider.RoleTool, "read_file")}, false, tools.OutsideFacts{}},
		{"outside content", []sessions.StoredMessage{row(provider.RoleUser, ""), row(provider.RoleTool, "read_file"), row(provider.RoleTool, "web_fetch", "web_fetch")}, false,
			tools.OutsideFacts{Sources: []string{"web_fetch"}, ToolCounts: map[string]int{"read_file": 1, "web_fetch": 1}}},
		{"a resumed turn", []sessions.StoredMessage{row(provider.RoleUser, "", "mcp_x"), row(provider.RoleTool, "web_fetch", "web_fetch")}, false,
			tools.OutsideFacts{Sources: []string{"mcp_x", "web_fetch"}, ToolCounts: map[string]int{"web_fetch": 1}}},
		{"a resumed turn with no calls", []sessions.StoredMessage{row(provider.RoleUser, "", "mcp_x")}, false, tools.OutsideFacts{Sources: []string{"mcp_x"}}},
		{"an observed message", []sessions.StoredMessage{row(provider.RoleUser, ""), row(provider.RoleTool, "web_fetch", "web_fetch"), observed}, false,
			tools.OutsideFacts{Sources: []string{"web_fetch"}, ToolCounts: map[string]int{"web_fetch": 1}}},
		{"outside content and a goal", []sessions.StoredMessage{row(provider.RoleUser, ""), row(provider.RoleTool, "web_fetch", "web_fetch")}, true,
			tools.OutsideFacts{Sources: []string{"mcp_x", "web_fetch"}, ToolCounts: map[string]int{"mcp_x": 1, "web_fetch": 2}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			g, _, sess, _ := goalResumeGateway(t)
			rows := c.rows
			if len(rows) > 0 {
				rows = slices.Concat(earlier, rows)
			}
			for _, m := range rows {
				if _, err := g.Deps.Store.Append(ctx, sess.ID, m.Msg, m.Meta); err != nil {
					t.Fatal(err)
				}
			}
			if c.goal {
				setGoal(t, g.Deps, sess.ID, "ship it")
				setLastOutside(t, g, sess.ID, tools.OutsideFacts{Sources: []string{"mcp_x"}, ToolCounts: map[string]int{"mcp_x": 1, "web_fetch": 2}})
			}
			putMarker(t, g.Deps.Store, "k", sess.ID, nil, time.Now(), 0)
			q := restartQueue(t, g)
			if len(q) != 1 {
				t.Fatalf("got %d turns in the queue, want 1", len(q))
			}
			if !reflect.DeepEqual(q[0].goalOutside, c.want) {
				t.Fatalf("got %+v, want %+v", q[0].goalOutside, c.want)
			}
		})
	}
}

// When the rows of the cut turn cannot be read, the resumed turn has one generic source.
func TestCutTurnOutsideReadError(t *testing.T) {
	g, _, _, _, sess := resumeGateway(t, 0)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	want := tools.OutsideFacts{Sources: []string{"cut_turn"}}
	if got := cutTurnOutside(ctx, g.Deps.Store, sess, g.logger()); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}
