package app

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/cron"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// limitApp returns a gateway-role App, a session, and one row of its key.
func limitApp(t *testing.T, extra string, w sessions.LimitWait) (*App, *sessions.Session) {
	t.Helper()
	a := gatewayApp(t, "", extra)
	a.Gateway().Channels["telegram"] = fakeChannel{}
	const key = "telegram:dm:5"
	sess, err := a.Store.ActiveOrCreate(ctx, key, sessions.Session{Source: "telegram", ChatID: "5", UserID: "5", Kind: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	w.Key, w.SessionID, w.UserID, w.Entry, w.Outside = key, sess.ID, "5", "primary", "{}"
	if _, err := a.Store.PutLimitWait(ctx, w); err != nil {
		t.Fatal(err)
	}
	return a, sess
}

func TestTickContinuesADueWait(t *testing.T) {
	now := time.Now()
	a, sess := limitApp(t, "", sessions.LimitWait{State: sessions.LimitWaiting, Since: now.Add(-time.Hour), NextAt: now.Add(-time.Second)})
	i := slices.IndexFunc(a.tickTasks, func(k tickTask) bool { return k.name == "limitwaits" })
	if i < 0 {
		t.Fatal("no task limitwaits")
	}
	a.tickTasks[i].run(ctx)
	if !a.Gateway().Wait(5 * time.Second) {
		t.Fatal("wait")
	}
	if got := userTexts(t, a, sess.ID); !slices.Equal(got, []string{agent.LimitNote}) {
		t.Fatalf("%q", got)
	}
}

// A restart during a continuation gives no resume note. The row waits for the first tick.
func TestHousekeepingRecoversLimitsBeforeTheResume(t *testing.T) {
	now := time.Now()
	a, sess := limitApp(t, "", sessions.LimitWait{State: sessions.LimitRunning, Continues: 1, Since: now, NextAt: now})
	if err := a.Store.UpsertMarker(ctx, sess.Key, sess.ID, nil, now); err != nil {
		t.Fatal(err)
	}
	hctx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	a.Housekeeping(hctx)
	if !a.Gateway().Wait(5 * time.Second) {
		t.Fatal("wait")
	}
	w, err := a.Store.LimitWaitByKey(ctx, sess.Key)
	if err != nil || w == nil || w.State != sessions.LimitWaiting {
		t.Fatalf("%+v %v", w, err)
	}
	if got := userTexts(t, a, sess.ID); len(got) != 0 {
		t.Fatalf("no resume note: %q", got)
	}
}

func TestHousekeepingLimitWaitOff(t *testing.T) {
	now := time.Now()
	a, sess := limitApp(t, "agent:\n  limit_wait_max_s: 0\n", sessions.LimitWait{State: sessions.LimitWaiting, Since: now, NextAt: now.Add(time.Hour)})
	j, err := a.Cron.Create(ctx, cron.Job{Name: "daily", Prompt: "x", Schedule: "0 9 * * *", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.DB.ExecContext(ctx, "UPDATE cron_jobs SET last_status = 'waiting', limit_since = 1 WHERE id = ?", j.ID); err != nil {
		t.Fatal(err)
	}
	hctx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	a.Housekeeping(hctx)
	if w, err := a.Store.LimitWaitByKey(ctx, sess.Key); err != nil || w != nil {
		t.Fatalf("%+v %v", w, err)
	}
	if j, err = a.Cron.Get(ctx, j.ID); err != nil || j.LastStatus == cron.StatusWaiting || !j.LimitSince.IsZero() {
		t.Fatalf("%+v %v", j, err)
	}
}

func TestHousekeepPrunesStoppedWaits(t *testing.T) {
	now := time.Now()
	for state, gone := range map[string]bool{sessions.LimitStopped: true, sessions.LimitWaiting: false} {
		a, sess := limitApp(t, "", sessions.LimitWait{State: state, Since: now.Add(-40 * 24 * time.Hour), NextAt: now.Add(-31 * 24 * time.Hour)})
		a.housekeep(ctx)
		if w, err := a.Store.LimitWaitByKey(ctx, sess.Key); err != nil || (w == nil) != gone {
			t.Fatalf("%s: %+v %v", state, w, err)
		}
	}
}

func TestGoalDepsLimitWaitMax(t *testing.T) {
	a := newApp(t)
	if got := a.goalDeps().LimitWaitMax(); got != 8*24*time.Hour {
		t.Fatal(got)
	}
	a.Cfg.Agent.LimitWaitMaxS = 0
	if got := a.goalDeps().LimitWaitMax(); got != 0 {
		t.Fatal(got)
	}
}
