package gateway

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// recover_ runs the two start steps of a new gateway and waits for the turns.
func (r *limitRig) recover_(t *testing.T) map[string]ResumeOutcome {
	t.Helper()
	ctx := context.Background()
	if err := r.g.RecoverLimits(ctx); err != nil {
		t.Fatal(err)
	}
	out, err := r.g.ResumeInterrupted(ctx, time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !r.g.Wait(5 * time.Second) {
		t.Fatal("wait")
	}
	return out
}

func TestRecoverRunningRow(t *testing.T) {
	r := newLimitRig(t)
	r.put(t, sessions.LimitWait{State: sessions.LimitRunning, Continues: 1, NextAt: r.now.Add(-time.Hour)})
	putMarker(t, r.g.Deps.Store, "k", r.sess.ID, nil, time.Now(), 0)
	if out := r.recover_(t); out["k"] != ResumeResumed || requests(r.fp) != 0 {
		t.Fatal(out, requests(r.fp))
	}
	noMarkers(t, r.g.Deps.Store)
	if w := r.row(t, "k"); w.State != sessions.LimitWaiting || w.Continues != 1 || !w.NextAt.Equal(r.now) {
		t.Fatalf("%+v", w)
	}
	r.tick(t, r.now)
	if got := r.userTexts(t, r.sess.ID); !slices.Equal(got, []string{agent.LimitNote}) {
		t.Fatalf("one continuation and no resume note: %q", got)
	}
}

// The next continuation keeps the outside facts that the cut continuation read, and the facts of
// the wait row. A tool count that both have counts one time.
func TestRecoverRunningRowKeepsTheOutsideFactsOfTheCutTurn(t *testing.T) {
	for _, c := range []struct {
		name, row string
		tool      string
		outside   []string
		want      tools.OutsideFacts
	}{
		{"no outside content", "{}", "read_file", nil, tools.OutsideFacts{}},
		{"the cut turn read a page", "{}", "web_fetch", []string{"web_fetch"},
			tools.OutsideFacts{Sources: []string{"web_fetch"}, ToolCounts: map[string]int{"web_fetch": 1}}},
		{"the row and the cut turn", `{"Sources":["mcp_x"],"Hosts":["a.example"],"ToolCounts":{"web_fetch":1}}`, "web_fetch", []string{"web_fetch"},
			tools.OutsideFacts{Sources: []string{"mcp_x", "web_fetch"}, Hosts: []string{"a.example"}, ToolCounts: map[string]int{"web_fetch": 1}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newLimitRig(t)
			r.put(t, sessions.LimitWait{State: sessions.LimitRunning, Continues: 1, NextAt: r.now, Outside: c.row})
			for _, m := range []sessions.StoredMessage{
				{Msg: provider.Message{Role: provider.RoleUser, Content: agent.LimitNote}},
				{Msg: provider.Message{Role: provider.RoleTool, Content: "x", ToolName: c.tool}, Meta: sessions.MessageMeta{Outside: c.outside}},
			} {
				if _, err := r.g.Deps.Store.Append(context.Background(), r.sess.ID, m.Msg, m.Meta); err != nil {
					t.Fatal(err)
				}
			}
			putMarker(t, r.g.Deps.Store, "k", r.sess.ID, nil, time.Now(), 0)
			r.recover_(t)
			if got := readOutside(r.row(t, "k").Outside); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

// The queued texts of the marker run, and the continuation comes after them.
func TestRecoverRunningRowWithQueuedText(t *testing.T) {
	r := newLimitRig(t)
	r.put(t, sessions.LimitWait{State: sessions.LimitRunning, Continues: 1})
	member := false
	putMarker(t, r.g.Deps.Store, "k", r.sess.ID, []sessions.QueuedText{{Text: "later", Owner: &member}}, time.Now(), 0)
	if out := r.recover_(t); out["k"] != ResumeResumed {
		t.Fatal(out)
	}
	if got := r.userTexts(t, r.sess.ID); !slices.Equal(got, []string{"later"}) || r.row(t, "k") == nil {
		t.Fatalf("%q", got)
	}
}

func TestRecoverWaitingRowKeepsTheResume(t *testing.T) {
	for _, state := range []string{sessions.LimitWaiting, sessions.LimitStopped} {
		r := newLimitRig(t)
		old := r.put(t, sessions.LimitWait{State: state, NextAt: r.now.Add(5 * time.Hour)})
		if err := r.g.RecoverLimits(context.Background()); err != nil {
			t.Fatal(err)
		}
		if w := r.row(t, "k"); w.State != state || !w.NextAt.Equal(old.NextAt) {
			t.Fatalf("%+v", w)
		}
		putMarker(t, r.g.Deps.Store, "k", r.sess.ID, nil, time.Now(), 0)
		if out := r.recover_(t); out["k"] != ResumeResumed {
			t.Fatal(out)
		}
		if got := r.userTexts(t, r.sess.ID); !slices.Equal(got, []string{agent.ResumeNote}) {
			t.Fatalf("%s: %q", state, got)
		}
	}
}

// A continuation that kills the process each time gets no fourth start.
func TestRecoverCrashLoop(t *testing.T) {
	r := newLimitRig(t)
	r.put(t, sessions.LimitWait{State: sessions.LimitRunning, Continues: 3})
	r.recover_(t)
	r.tick(t, r.now)
	got := r.cards()
	if w := r.row(t, "k"); w.State != sessions.LimitStopped || requests(r.fp) != 0 || len(got) != 1 ||
		!strings.HasPrefix(got[0].Text, "⏸ **A paused task stopped 3 times**") {
		t.Fatalf("%+v %+v", w, got)
	}
}

// The stop of the gateway during a continuation changes no row, and the next gateway continues it.
func TestStopOfTheGatewayKeepsTheRow(t *testing.T) {
	r := newLimitRig(t)
	r.fp.withGate(t, r.g)
	r.put(t, sessions.LimitWait{NextAt: r.now})
	r.g.ContinueLimits(context.Background(), r.now)
	waitFor(t, func() bool { return r.fp.activeCount() == 1 })
	r.g.BeginStopping(stopCtx(t))
	rs, _ := r.g.Running("k")
	rs.Cancel()
	r.g.Wait(5 * time.Second)
	if w := r.row(t, "k"); w == nil || w.State != sessions.LimitRunning || w.Continues != 1 {
		t.Fatalf("%+v", w)
	}
}

func TestRecoverFeatureOff(t *testing.T) {
	ctx := context.Background()
	r := newLimitRig(t)
	r.g.Deps.Cfg.Agent.LimitWaitMaxS = 0
	r.g.Deps.Goals = newGoalManager(t, r.g.Deps.Store, fixedJudge{reply: doneVerdict})
	r.put(t, sessions.LimitWait{State: sessions.LimitRunning})
	r.put(t, sessions.LimitWait{Key: "gone", SessionID: "no-session"})
	s2 := r.session(t, "k2")
	setGoal(t, r.g.Deps, s2.ID, "ship it")
	if _, err := r.g.Deps.Goals.Update(ctx, s2.ID, func(st *goals.State, _ bool) error {
		st.WaitForLimit(provider.Limit{Entry: "primary"}, r.now.Add(time.Hour), r.now)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.recover_(t)
	if rows, err := r.g.Deps.Store.LimitWaits(ctx); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	if st := loadGoal(t, r.g.Deps, s2.ID); st.Status != goals.StatusPaused || st.LimitWaiting() {
		t.Fatalf("%+v", st)
	}
	got := r.cards()
	if len(got) != 2 || got[0].Text != limitwait.TextOff || got[1].Text != limitwait.TextOff || got[0].Buttons != nil {
		t.Fatalf("%+v", got)
	}
}

// A continuation that a restart cut asks first when its planned time is more than 24 hours ago.
func TestRecoverLateRunningRowAsksFirst(t *testing.T) {
	r := newLimitRig(t)
	r.put(t, sessions.LimitWait{State: sessions.LimitRunning, Continues: 1, NextAt: r.now.Add(-5 * 24 * time.Hour)})
	putMarker(t, r.g.Deps.Store, "k", r.sess.ID, nil, time.Now(), 0)
	r.recover_(t)
	r.tick(t, r.now)
	got := r.cards()
	if w := r.row(t, "k"); w.State != sessions.LimitStopped || requests(r.fp) != 0 || len(got) != 1 ||
		!strings.HasPrefix(got[0].Text, "⏸ **A paused task waits for you**") {
		t.Fatalf("%+v %+v", w, got)
	}
}
