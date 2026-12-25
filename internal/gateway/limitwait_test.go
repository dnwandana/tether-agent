package gateway

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// limitRend records the cards, the start lines, and the end of one turn.
type limitRend struct {
	replyRenderer
	lines []string
}

func (r *limitRend) GoalLine(line string) {
	r.mu.Lock()
	r.lines = append(r.lines, line)
	r.mu.Unlock()
}

// limitRig is a gateway with a scripted provider, a fixed clock, and a record of each card.
type limitRig struct {
	g    *Gateway
	fp   *fakeProv
	db   *db.DB
	sess *sessions.Session // the session of key "k"
	now  time.Time

	mu      sync.Mutex
	rends   []*limitRend
	notices []Reply
}

func newLimitRig(t *testing.T, script ...step) *limitRig {
	t.Helper()
	database := openTestDB(t)
	r := &limitRig{fp: &fakeProv{script: script}, db: database, now: time.Now().Truncate(time.Millisecond)}
	d := testDeps(t, r.fp)
	d.Store = sessions.New(database)
	d.Agent.Store = d.Store
	// The reuse of the note row reads the database.
	d.Agent.DB = database
	d.SendNotice = func(_ context.Context, _ string, _ *sessions.Session, rep Reply) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.notices = append(r.notices, rep)
		return nil
	}
	r.g = &Gateway{Deps: d, Channels: map[string]Channel{"telegram": &recChannel{sent: make(chan Outbound, 64)}}}
	setNow(t, r.now)
	r.sess = r.session(t, "k")
	return r
}

func (r *limitRig) session(t *testing.T, key string) *sessions.Session {
	t.Helper()
	s, err := r.g.Deps.Store.ActiveOrCreate(context.Background(), key,
		sessions.Session{Source: "telegram", ChatID: "1", UserID: "7", Kind: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (r *limitRig) rend() Renderer {
	r.mu.Lock()
	defer r.mu.Unlock()
	x := &limitRend{}
	r.rends = append(r.rends, x)
	return x
}

// owner is a text of the owner 7. It is not a steer.
func (r *limitRig) owner(key, text string) Inbound {
	in := inb(key, text)
	in.UserID, in.SenderID, in.IsText = "7", "7", false
	return in
}

func (r *limitRig) handle(in Inbound) *limitRend {
	_ = r.g.Handle(context.Background(), in, r.rend)
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rends[len(r.rends)-1]
}

// cards returns the cards since the last call, and forgets them.
func (r *limitRig) cards() []Reply {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Reply
	for _, x := range r.rends {
		x.mu.Lock()
		out = append(out, x.replies...)
		x.replies = nil
		x.mu.Unlock()
	}
	out = append(out, r.notices...)
	r.notices = nil
	return out
}

func (r *limitRig) row(t *testing.T, key string) *sessions.LimitWait {
	t.Helper()
	w, err := r.g.Deps.Store.LimitWaitByKey(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// put stores a row of key "k". A zero field gets a default value.
func (r *limitRig) put(t *testing.T, w sessions.LimitWait) sessions.LimitWait {
	t.Helper()
	w.Key, w.UserID, w.Entry = cmp.Or(w.Key, "k"), "7", "primary"
	w.SessionID, w.State, w.Outside = cmp.Or(w.SessionID, r.sess.ID), cmp.Or(w.State, sessions.LimitWaiting), cmp.Or(w.Outside, "{}")
	if w.Since.IsZero() {
		w.Since = r.now
	}
	if w.NextAt.IsZero() {
		w.NextAt = r.now.Add(time.Hour)
	}
	out, err := r.g.Deps.Store.PutLimitWait(context.Background(), w)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// step runs limitStep for the turn p of key "k" that ended with res and err.
func (r *limitRig) step(p *pendingTurn, res agent.TurnResult, err error, sr goals.StepResult) {
	p.in.Key, p.in.Source = "k", "telegram"
	r.g.mu.Lock()
	ks := r.g.key("k")
	ks.claim(p)
	ks.running = &RunState{Cancel: func() {}, Steer: agent.NewSteerQueue()}
	r.g.mu.Unlock()
	r.g.limitStep(context.Background(), p, turnEnd{res: res, err: err, r: r.rend(), sess: r.sess, ran: true}, sr)
	r.g.mu.Lock()
	ks.busy, ks.current, ks.running = false, nil, nil
	r.g.mu.Unlock()
}

// limitErr is the raw error of a used-up quota. A zero at means no known reset.
func limitErr(at time.Time) error {
	src := provider.ResetNone
	if !at.IsZero() {
		src = provider.ResetBody
	}
	return fmt.Errorf("provider primary: %w: %w", provider.ErrBeforeFirstByte, &provider.HTTPStatusError{Code: 429,
		Body: `{"type":"error","error":{"type":"GoUsageLimitError"}}`, ResetAt: at, ResetSource: src})
}

// limitClassed is the error that the chain makes from limitErr.
func limitClassed(at time.Time) error {
	return &provider.ClassedError{Entry: "primary", Class: provider.ClassQuota, ResetAt: at, Err: limitErr(at)}
}

func limitButtons(w *sessions.LimitWait) [][]Button {
	ref := fmt.Sprintf("%d.%s", w.ID, w.Stamp)
	return [][]Button{{{Text: "❌ Cancel", Data: "/wait cancel " + ref}}, {{Text: "▶ Try now", Data: "/wait now " + ref}}}
}

func TestLimitStartsAWait(t *testing.T) {
	r := newLimitRig(t)
	reset := r.now.Add(2 * time.Hour)
	r.fp.script = []step{readFileStep(t), {text: "Part one.", err: limitErr(reset)}}
	x := r.handle(r.owner("k", "build it"))
	if !PausedEnd(x.err) || x.final != "Part one." {
		t.Fatalf("%q %v", x.final, x.err)
	}
	w := r.row(t, "k")
	if w == nil || w.State != sessions.LimitWaiting || w.SessionID != r.sess.ID || w.UserID != "7" || w.Entry != "primary" ||
		!w.ResetAt.Equal(reset) || !w.NextAt.Equal(reset.Add(time.Minute)) || !w.Since.Equal(r.now) || w.Tries != 0 || w.Continues != 0 ||
		!strings.Contains(w.Outside, `"read_file":1`) {
		t.Fatalf("%+v", w)
	}
	got := r.cards()
	want := "⏸ **Paused: the quota of `primary` is used up**\nI continue this task at " + limitwait.ResetText(w.NextAt, r.now) + "."
	if len(got) != 1 || got[0].Text != want || !reflect.DeepEqual(got[0].Buttons, limitButtons(w)) {
		t.Fatalf("%+v", got)
	}
}

func TestLimitNoWait(t *testing.T) {
	for name, c := range map[string]struct {
		off, member bool
		want        string
	}{
		"off":    {off: true, want: "The quota of `primary` is used up. It resets at "},
		"member": {member: true, want: "The model is not available now. Ask the owner."},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLimitRig(t)
			r.fp.script = []step{{err: limitErr(r.now.Add(2 * time.Hour))}}
			if c.off {
				r.g.Deps.Cfg.Agent.LimitWaitMaxS = 0
			}
			in := r.owner("k", "hi")
			in.Owner = !c.member
			x := r.handle(in)
			if text, ok := ReplyText(x.err); !ok || !strings.Contains(text, c.want) || PausedEnd(x.err) {
				t.Fatal(x.err)
			}
			if w := r.row(t, "k"); w != nil || len(r.cards()) != 0 {
				t.Fatalf("%+v", w)
			}
		})
	}
}

func TestLimitTooFar(t *testing.T) {
	r := newLimitRig(t)
	r.step(&pendingTurn{in: r.owner("k", "x")}, agent.TurnResult{}, limitClassed(r.now.Add(20*24*time.Hour)), goals.StepResult{})
	got := r.cards()
	if r.row(t, "k") != nil || len(got) != 1 || got[0].Buttons != nil || !strings.Contains(got[0].Text, "That is too far away, so I do not continue by myself.") {
		t.Fatalf("%+v", got)
	}
}

// A stop before or after the insert leaves no row and sends no card.
func TestLimitGuards(t *testing.T) {
	r := newLimitRig(t)
	limit := limitClassed(r.now.Add(time.Hour))
	dropped := &pendingTurn{in: r.owner("k", "x")}
	dropped.setStop(stopDropped)
	r.step(dropped, agent.TurnResult{}, limit, goals.StepResult{})
	afterLimitInsert = func() { r.g.stopKey("k") }
	t.Cleanup(func() { afterLimitInsert = nil })
	r.step(&pendingTurn{in: r.owner("k", "x")}, agent.TurnResult{}, limit, goals.StepResult{})
	afterLimitInsert = nil
	r.g.limitStep(context.Background(), &pendingTurn{in: r.owner("k", "x")}, turnEnd{err: limit, r: r.rend(), sess: r.sess}, goals.StepResult{})
	r.g.stopping.Store(true)
	r.step(&pendingTurn{in: r.owner("k", "x")}, agent.TurnResult{}, limit, goals.StepResult{})
	if w := r.row(t, "k"); w != nil || len(r.cards()) != 0 {
		t.Fatalf("%+v", w)
	}
}

// The goal has the wait, so an old row of the chat goes away with no card.
func TestLimitGoalPark(t *testing.T) {
	r := newLimitRig(t)
	r.put(t, sessions.LimitWait{})
	r.step(&pendingTurn{in: r.owner("k", "x")}, agent.TurnResult{}, limitClassed(r.now.Add(time.Hour)), goals.StepResult{Ran: true, LimitPark: true})
	if r.row(t, "k") != nil || len(r.cards()) != 0 {
		t.Fatal("the goal has the wait")
	}
}

// A failed write promises no continuation.
func TestLimitWriteFails(t *testing.T) {
	r := newLimitRig(t)
	if _, err := r.db.ExecContext(context.Background(), "DROP TABLE limit_waits"); err != nil {
		t.Fatal(err)
	}
	r.step(&pendingTurn{in: r.owner("k", "x")}, agent.TurnResult{}, limitClassed(r.now.Add(time.Hour)), goals.StepResult{})
	if got := r.cards(); len(got) != 1 || got[0].Buttons != nil || !strings.HasPrefix(got[0].Text, "⚠️ The quota of `primary` is used up. It resets at ") {
		t.Fatalf("%+v", got)
	}
}

// The entry is in a quota skip, but a message of the owner makes a real call.
func TestLimitOwnerMessageForces(t *testing.T) {
	r := newLimitRig(t)
	r.fp.script = []step{{err: limitErr(r.now.Add(2 * time.Hour))}}
	r.handle(r.owner("k", "one"))
	if x := r.handle(r.owner("k", "two")); x.err != nil || x.final != "ok" || requests(r.fp) != 2 {
		t.Fatal(x.final, x.err, requests(r.fp))
	}
}

// A path with no buttons names the commands.
func TestLimitCardHint(t *testing.T) {
	r := newLimitRig(t)
	r.sess.Source = "dashboard"
	r.step(&pendingTurn{kind: turnSystem, in: Inbound{Owner: true}}, agent.TurnResult{}, limitClassed(r.now.Add(time.Hour)), goals.StepResult{})
	if got := r.cards(); len(got) != 1 || strings.Contains(got[0].Text, limitwait.HintCommands) {
		t.Fatalf("a ReplyRenderer shows the buttons: %+v", got)
	}
	w := r.row(t, "k")
	r.g.sendLimit(context.Background(), "k", r.sess, nil, "7", limitCard("x", *w))
	if got := r.cards(); len(got) != 1 || got[0].Text != "x\n"+limitwait.HintCommands {
		t.Fatalf("%+v", got)
	}
}

func TestLimitJoinOwnerMessage(t *testing.T) {
	r := newLimitRig(t)
	old := r.put(t, sessions.LimitWait{Continues: 2, Since: r.now.Add(-time.Hour), Outside: `{"Sources":["web_fetch"],"Hosts":["a.example"]}`})
	res := agent.TurnResult{Outside: tools.OutsideFacts{Sources: []string{"web_search"}, Hosts: []string{"b.example"}}}
	r.step(&pendingTurn{in: r.owner("k", "also this")}, res, limitClassed(time.Time{}), goals.StepResult{})
	w := r.row(t, "k")
	if w == nil || w.ID != old.ID || w.Stamp != old.Stamp || w.Continues != 0 || !w.Since.Equal(old.Since) || !w.NextAt.Equal(old.NextAt) {
		t.Fatalf("%+v", w)
	}
	for _, s := range []string{"web_fetch", "web_search", "a.example", "b.example"} {
		if !strings.Contains(w.Outside, s) {
			t.Errorf("no %s in %s", s, w.Outside)
		}
	}
	got := r.cards()
	if len(got) != 1 || got[0].Buttons != nil || got[0].Text != "⏸ Still paused. I read your message at "+limitwait.ResetText(w.NextAt, r.now)+"." {
		t.Fatalf("%+v", got)
	}
}

func TestLimitJoinNewReset(t *testing.T) {
	r := newLimitRig(t)
	r.put(t, sessions.LimitWait{})
	reset := r.now.Add(3 * time.Hour)
	r.step(&pendingTurn{in: r.owner("k", "x")}, agent.TurnResult{}, limitClassed(reset), goals.StepResult{})
	if w := r.row(t, "k"); !w.ResetAt.Equal(reset) || !w.NextAt.Equal(reset.Add(time.Minute)) {
		t.Fatalf("%+v", w)
	}
}

func TestLimitJoinSystemTurn(t *testing.T) {
	for _, state := range []string{sessions.LimitWaiting, sessions.LimitStopped} {
		r := newLimitRig(t)
		old := r.put(t, sessions.LimitWait{State: state, Continues: 2})
		r.step(&pendingTurn{kind: turnSystem, in: Inbound{Owner: true}}, agent.TurnResult{}, limitClassed(time.Time{}), goals.StepResult{})
		if w := r.row(t, "k"); w == nil || w.ID != old.ID || w.State != state || w.Continues != 2 || !w.NextAt.Equal(old.NextAt) || len(r.cards()) != 0 {
			t.Fatalf("%s: %+v", state, w)
		}
	}
}

// A running row whose continuation did not run goes back to waiting with a later start.
func TestLimitJoinRunningRow(t *testing.T) {
	r := newLimitRig(t)
	r.put(t, sessions.LimitWait{State: sessions.LimitRunning, Continues: 2, NextAt: r.now.Add(-time.Minute)})
	r.step(&pendingTurn{kind: turnSystem, in: Inbound{Owner: true}}, agent.TurnResult{}, limitClassed(time.Time{}), goals.StepResult{})
	if w := r.row(t, "k"); w.State != sessions.LimitWaiting || w.Continues != 1 || w.Tries != 1 || !w.NextAt.After(r.now) {
		t.Fatalf("%+v", w)
	}
}

func TestLimitStoppedRowAndOwnerMessage(t *testing.T) {
	r := newLimitRig(t)
	old := r.put(t, sessions.LimitWait{State: sessions.LimitStopped, Continues: 3})
	r.step(&pendingTurn{in: r.owner("k", "x")}, agent.TurnResult{}, limitClassed(r.now.Add(time.Hour)), goals.StepResult{})
	w := r.row(t, "k")
	if w.ID == old.ID || w.State != sessions.LimitWaiting || w.Continues != 0 {
		t.Fatalf("%+v", w)
	}
	if got := r.cards(); len(got) != 1 || !reflect.DeepEqual(got[0].Buttons, limitButtons(w)) {
		t.Fatalf("%+v", got)
	}
}

// The row of a photo message keeps its marker, so the continuation can read the file.
func TestLimitPhotoDuringTheWait(t *testing.T) {
	r := newLimitRig(t)
	// With no vision model, the row has a fixed text in place of the marker.
	primary := r.g.Deps.Cfg.Providers["primary"]
	primary.Vision = true
	r.g.Deps.Cfg.Providers["primary"] = primary
	limit := step{err: limitErr(r.now.Add(2 * time.Hour))}
	r.fp.script = []step{limit, limit}
	r.handle(r.owner("k", "build it"))
	r.cards()
	in := r.owner("k", "use this logo")
	in.Images = []provider.Image{{Path: "/tmp/a.png", MIME: "image/png", Data: []byte{1}}}
	r.handle(in)
	if got := r.cards(); len(got) != 1 || !strings.HasPrefix(got[0].Text, "⏸ Still paused. I read your message at ") {
		t.Fatalf("%+v", got)
	}
	msgs, err := r.g.Deps.Store.Messages(context.Background(), r.sess.ID)
	if err != nil || len(msgs) != 2 || !strings.HasSuffix(msgs[1].Msg.Content, "use this logo\n[image: /tmp/a.png]") {
		t.Fatalf("%+v %v", msgs, err)
	}
}

func TestLimitEndOfWait(t *testing.T) {
	const run, wait, stop = sessions.LimitRunning, sessions.LimitWaiting, sessions.LimitStopped
	for name, c := range map[string]struct {
		state string
		turn  func(r *limitRig, id int64) *pendingTurn
		gone  bool
		now   bool // NextAt becomes now
	}{
		"continuation": {run, func(_ *limitRig, id int64) *pendingTurn {
			return &pendingTurn{kind: turnSystem, in: Inbound{Owner: true}, limit: &limitRun{waitID: id}}
		}, true, false},
		"owner":         {wait, func(r *limitRig, _ int64) *pendingTurn { return &pendingTurn{in: r.owner("k", "x")} }, true, false},
		"owner stopped": {stop, func(r *limitRig, _ int64) *pendingTurn { return &pendingTurn{in: r.owner("k", "x")} }, true, false},
		"system":        {wait, func(*limitRig, int64) *pendingTurn { return &pendingTurn{kind: turnSystem, in: Inbound{Owner: true}} }, false, true},
		"member":        {wait, func(*limitRig, int64) *pendingTurn { return &pendingTurn{in: member("k", "x")} }, false, true},
		"system stopped": {stop, func(*limitRig, int64) *pendingTurn {
			return &pendingTurn{kind: turnSystem, in: Inbound{Owner: true}}
		}, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLimitRig(t)
			old := r.put(t, sessions.LimitWait{State: c.state})
			r.step(c.turn(r, old.ID), agent.TurnResult{Final: "ok"}, nil, goals.StepResult{})
			w := r.row(t, "k")
			if (w == nil) != c.gone || len(r.cards()) != 0 {
				t.Fatalf("%+v", w)
			}
			if w != nil && (w.State != c.state || w.NextAt.Equal(r.now) != c.now) {
				t.Fatalf("%+v", w)
			}
		})
	}
}

// Another error of another turn keeps the wait.
func TestLimitOtherErrorKeepsTheWait(t *testing.T) {
	r := newLimitRig(t)
	r.put(t, sessions.LimitWait{})
	r.step(&pendingTurn{in: r.owner("k", "x")}, agent.TurnResult{}, errors.New("provider down"), goals.StepResult{})
	if r.row(t, "k") == nil || len(r.cards()) != 0 {
		t.Fatal("the wait must stay")
	}
}

// The row of an old session counts as no row, and the new wait replaces it.
func TestLimitRowOfAnotherSession(t *testing.T) {
	r := newLimitRig(t)
	r.put(t, sessions.LimitWait{SessionID: "old"})
	r.step(&pendingTurn{in: r.owner("k", "x")}, agent.TurnResult{}, limitClassed(r.now.Add(time.Hour)), goals.StepResult{})
	if w := r.row(t, "k"); w.SessionID != r.sess.ID || len(r.cards()) != 1 {
		t.Fatalf("%+v", w)
	}
}

// rerun runs limitStep for the continuation of w that ended with err.
func (r *limitRig) rerun(w sessions.LimitWait, streamed, byOwner bool, err error) {
	p := &pendingTurn{kind: turnSystem, in: Inbound{Owner: true}, limit: &limitRun{waitID: w.ID, stamp: w.Stamp, byOwner: byOwner}}
	res := agent.TurnResult{Streamed: streamed, Outside: tools.OutsideFacts{Sources: []string{"web_fetch"}, ToolCounts: map[string]int{"web_fetch": 2}}}
	r.step(p, res, err, goals.StepResult{})
}

func (r *limitRig) running(t *testing.T, w sessions.LimitWait) sessions.LimitWait {
	t.Helper()
	w.State = sessions.LimitRunning
	if w.NextAt.IsZero() {
		w.NextAt = r.now.Add(-time.Minute)
	}
	return r.put(t, w)
}

func TestLimitTryIsSilent(t *testing.T) {
	r := newLimitRig(t)
	old := r.running(t, sessions.LimitWait{Continues: 2, Outside: `{"Sources":["web_fetch"],"ToolCounts":{"web_fetch":1}}`})
	r.rerun(old, false, false, limitClassed(time.Time{}))
	w := r.row(t, "k")
	if w.State != sessions.LimitWaiting || w.Stamp != old.Stamp || w.Continues != 1 || w.Tries != 1 || w.Outside != old.Outside ||
		!w.NextAt.After(r.now) || len(r.cards()) != 0 {
		t.Fatalf("%+v", w)
	}
}

func TestLimitTryNow(t *testing.T) {
	r := newLimitRig(t)
	reset := r.now.Add(5 * time.Hour)
	old := r.running(t, sessions.LimitWait{Continues: 1, ResetAt: reset, NextAt: reset.Add(time.Minute)})
	r.rerun(old, false, true, limitClassed(reset))
	w := r.row(t, "k")
	got := r.cards()
	want := "⏸ **Paused: the quota of `primary` is still used up**\nI continue this task at " + limitwait.ResetText(reset.Add(time.Minute), r.now) + "."
	if w.Stamp == old.Stamp || w.Continues != 0 || len(got) != 1 || got[0].Text != want || !reflect.DeepEqual(got[0].Buttons, limitButtons(w)) {
		t.Fatalf("%+v %+v", w, got)
	}
}

func TestLimitTryLaterReset(t *testing.T) {
	r := newLimitRig(t)
	old := r.running(t, sessions.LimitWait{Continues: 1, ResetAt: r.now.Add(-time.Minute)})
	reset := r.now.Add(3 * time.Hour)
	r.rerun(old, false, false, limitClassed(reset))
	got := r.cards()
	if w := r.row(t, "k"); !w.ResetAt.Equal(reset) || len(got) != 1 || !strings.HasPrefix(got[0].Text, "⏸ **Paused: the quota of `primary` is used up**") {
		t.Fatalf("%+v %+v", w, got)
	}
}

func TestLimitAgainAfterWork(t *testing.T) {
	r := newLimitRig(t)
	reset := r.now.Add(5 * time.Hour)
	old := r.running(t, sessions.LimitWait{Continues: 2, Tries: 4, Since: r.now.Add(-6 * time.Hour)})
	r.rerun(old, true, false, limitClassed(reset))
	w := r.row(t, "k")
	if w.State != sessions.LimitWaiting || w.Stamp == old.Stamp || w.Continues != 2 || w.Tries != 0 || !w.Since.Equal(r.now) ||
		!strings.Contains(w.Outside, `"web_fetch":2`) {
		t.Fatalf("%+v", w)
	}
	if got := r.cards(); len(got) != 1 || !reflect.DeepEqual(got[0].Buttons, limitButtons(w)) {
		t.Fatalf("%+v", got)
	}
}

func TestLimitStopsAfterThree(t *testing.T) {
	r := newLimitRig(t)
	reset := r.now.Add(5 * time.Hour)
	r.rerun(r.running(t, sessions.LimitWait{Continues: 3}), true, false, limitClassed(reset))
	w := r.row(t, "k")
	got := r.cards()
	want := [][]Button{{{Text: "▶ Continue at " + limitwait.ResetText(reset.Add(time.Minute), r.now), Data: fmt.Sprintf("/wait ok %d.%s", w.ID, w.Stamp)}}}
	if w.State != sessions.LimitStopped || len(got) != 1 || !strings.Contains(got[0].Text, "I continued this task 3 times, so I stop here.") ||
		!reflect.DeepEqual(got[0].Buttons, want) {
		t.Fatalf("%+v %+v", w, got)
	}
}

// No network at the reset, 5 days after the start of the wait, is a silent try. The wait stays.
func TestLimitNoNetworkAtTheReset(t *testing.T) {
	r := newLimitRig(t)
	reset := r.now.Add(-time.Minute)
	old := r.running(t, sessions.LimitWait{Continues: 1, Since: r.now.Add(-5 * 24 * time.Hour), ResetAt: reset})
	for _, class := range []provider.Class{provider.ClassRetry, provider.ClassBusy, provider.ClassTimeout} {
		err := &provider.ClassedError{Entry: "primary", Class: class, Err: errors.New("no connection")}
		p := &pendingTurn{limit: &limitRun{waitID: old.ID}}
		if !SilentEnd(r.g.limitDone(p, "s", agent.TurnResult{}, err)) || SilentEnd(r.g.limitDone(p, "s", agent.TurnResult{Streamed: true}, err)) {
			t.Error("class", class)
		}
	}
	r.rerun(old, false, false, &provider.ClassedError{Entry: "primary", Class: provider.ClassRetry, Err: errors.New("no connection")})
	w := r.row(t, "k")
	if w == nil || w.State != sessions.LimitWaiting || w.Tries != 1 || !w.Since.Equal(reset) || !w.ResetAt.IsZero() || len(r.cards()) != 0 {
		t.Fatalf("%+v", w)
	}
}

// The tries end after 24 hours with one message.
func TestLimitTriesEnd(t *testing.T) {
	r := newLimitRig(t)
	r.rerun(r.running(t, sessions.LimitWait{Continues: 1, Tries: 24, Since: r.now.Add(-24 * time.Hour)}), false, false, limitClassed(time.Time{}))
	if got := r.cards(); r.row(t, "k") != nil || len(got) != 1 || !strings.Contains(got[0].Text, "I tried for 24 hours, so I stop here.") {
		t.Fatalf("%+v", got)
	}
}

func TestLimitContinuationOtherError(t *testing.T) {
	r := newLimitRig(t)
	r.rerun(r.running(t, sessions.LimitWait{Continues: 1}), true, false, errors.New("internal error in the turn"))
	if r.row(t, "k") != nil || len(r.cards()) != 0 {
		t.Fatal("another error ends the wait with no card")
	}
}

// A continuation with an old stamp changes nothing.
func TestLimitContinuationOldStamp(t *testing.T) {
	r := newLimitRig(t)
	old := r.running(t, sessions.LimitWait{Continues: 1})
	stale := old
	stale.Stamp = otherStamp(old.Stamp)
	r.rerun(stale, false, false, limitClassed(time.Time{}))
	if w := r.row(t, "k"); w.State != sessions.LimitRunning || w.Tries != 0 {
		t.Fatalf("%+v", w)
	}
}

// /now stops a continuation. The row waits again, so a member turn after it does not lose the
// task. The stopped continuation does not count.
func TestLimitTakeOverKeepsTheWait(t *testing.T) {
	for _, ran := range []bool{true, false} {
		r := newLimitRig(t)
		w := r.put(t, sessions.LimitWait{State: sessions.LimitRunning, Continues: 2, NextAt: r.now})
		p := &pendingTurn{kind: turnLimit, in: Inbound{Key: "k", Owner: true}, limit: &limitRun{waitID: w.ID, stamp: w.Stamp}}
		p.setStop(stopTookOver)
		if ran {
			r.step(p, agent.TurnResult{}, context.Canceled, goals.StepResult{})
		} else {
			// The stop came before the agent started.
			r.g.limitStep(context.Background(), p, turnEnd{r: r.rend()}, goals.StepResult{})
		}
		if got := r.row(t, "k"); got == nil || got.State != sessions.LimitWaiting || got.Continues != 1 {
			t.Fatalf("ran %v: %+v", ran, got)
		}
		if len(r.cards()) != 0 {
			t.Fatal("a take-over shows no card")
		}
	}
}

// A goal that used its last turn is paused for its budget, so no chat wait starts.
func TestLimitGoalBudget(t *testing.T) {
	r := newLimitRig(t)
	r.step(&pendingTurn{in: r.owner("k", "x")}, agent.TurnResult{}, limitClassed(r.now.Add(time.Hour)),
		goals.StepResult{Ran: true, Notices: []goals.Notice{{Kind: goals.NoticeBudget}}})
	if r.row(t, "k") != nil || len(r.cards()) != 0 {
		t.Fatal("the budget notice tells that the task stops")
	}
}

// A goal turn starts no chat wait, for example when the owner paused the goal during the turn.
func TestLimitGoalTurnStartsNoChatWait(t *testing.T) {
	limit := limitClassed(time.Time{})
	r := newLimitRig(t)
	r.step(&pendingTurn{kind: turnGoal, in: Inbound{Owner: true}}, agent.TurnResult{Streamed: true}, limit, goals.StepResult{})
	got := r.cards()
	if r.row(t, "k") != nil || len(got) != 1 || got[0].Text != fmt.Sprintf(agent.NoteQuotaAloneUnknown, "primary") || got[0].Buttons != nil {
		t.Fatalf("%+v", got)
	}
	// A try of the goal shows nothing.
	r.step(&pendingTurn{kind: turnGoal, in: Inbound{Owner: true}, limit: &limitRun{}}, agent.TurnResult{}, limit, goals.StepResult{})
	if r.row(t, "k") != nil || len(r.cards()) != 0 {
		t.Fatal("a silent try starts no wait")
	}
}

// A take-over after the answer ends the wait, because the task is finished. A take-over before
// it keeps the outside facts of the turn.
func TestLimitTakeOverAfterTheAnswer(t *testing.T) {
	for _, answered := range []bool{true, false} {
		r := newLimitRig(t)
		w := r.put(t, sessions.LimitWait{State: sessions.LimitRunning, Continues: 1, NextAt: r.now})
		p := &pendingTurn{kind: turnLimit, in: Inbound{Owner: true}, limit: &limitRun{waitID: w.ID, stamp: w.Stamp}}
		p.setStop(stopTookOver)
		res := agent.TurnResult{Outside: tools.OutsideFacts{Sources: []string{"web_fetch"}}}
		err := context.Canceled
		if answered {
			err = nil
		}
		r.step(p, res, err, goals.StepResult{})
		got := r.row(t, "k")
		if answered && got != nil {
			t.Fatalf("the answer ends the wait: %+v", got)
		}
		if !answered && (got == nil || !slices.Equal(readOutside(got.Outside).Sources, []string{"web_fetch"})) {
			t.Fatalf("the row keeps the outside facts: %+v", got)
		}
	}
}
