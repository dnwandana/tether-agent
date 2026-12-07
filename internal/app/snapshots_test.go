package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/db"
)

func noTurn() bool { return false }

// failedAt returns the time of the last failed weekly copy of a.
func (a *App) failedAt() time.Time {
	a.snap.mu.Lock()
	defer a.snap.mu.Unlock()
	return a.snap.failedAt
}

// weeklyNames returns the names of the weekly copies of a.
func weeklyNames(t *testing.T, a *App) []string {
	t.Helper()
	files, err := db.ListSnapshots(db.SnapshotsDir(a.DataDir))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range files {
		if strings.HasPrefix(f.Name, "weekly-") {
			out = append(out, f.Name)
		}
	}
	slices.Sort(out)
	return out
}

// waitDone waits for the copy that done belongs to.
func waitDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	if done == nil {
		t.Fatal("the copy must start")
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the copy did not end")
	}
}

// The first tick takes a copy. A copy that is less than 7 days old starts no new one. After
// 7 days a new copy comes, and the rotation keeps 2.
func TestWeeklySnapshotAfterSevenDays(t *testing.T) {
	a := gatewayApp(t, "", "")
	now := time.Now()
	waitDone(t, a.startWeeklySnapshot(ctx, now, noTurn))
	day1 := "weekly-" + now.Format("20060102") + ".db"
	if got := weeklyNames(t, a); !slices.Equal(got, []string{day1}) {
		t.Fatal(got)
	}
	if done := a.startWeeklySnapshot(ctx, now.Add(6*24*time.Hour), noTurn); done != nil {
		t.Fatal("a copy of 6 days must not start a new one")
	}
	day8 := now.Add(8 * 24 * time.Hour)
	waitDone(t, a.startWeeklySnapshot(ctx, day8, noTurn))
	day16 := now.Add(16 * 24 * time.Hour)
	waitDone(t, a.startWeeklySnapshot(ctx, day16, noTurn))
	want := []string{"weekly-" + day8.Format("20060102") + ".db", "weekly-" + day16.Format("20060102") + ".db"}
	if got := weeklyNames(t, a); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// No copy starts while a turn runs.
func TestWeeklySnapshotWaitsForTurns(t *testing.T) {
	a := gatewayApp(t, "", "")
	if done := a.startWeeklySnapshot(ctx, time.Now(), func() bool { return true }); done != nil {
		t.Fatal("a copy must not start while a turn runs")
	}
	if got := weeklyNames(t, a); len(got) != 0 {
		t.Fatal(got)
	}
}

// A second copy does not start while one runs.
func TestWeeklySnapshotOneAtATime(t *testing.T) {
	a := gatewayApp(t, "", "")
	a.snap.mu.Lock()
	a.snap.busy = true
	a.snap.mu.Unlock()
	if done := a.startWeeklySnapshot(ctx, time.Now(), noTurn); done != nil {
		t.Fatal("a second copy must not start")
	}
}

// The sweep of the tick starts the copy also when no held send waits.
func TestSweepHeldStartsWeeklySnapshot(t *testing.T) {
	a := gatewayApp(t, "", "")
	a.Sched.Sweep(context.Background())
	deadline := time.Now().Add(10 * time.Second)
	for len(weeklyNames(t, a)) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the sweep must start the weekly copy")
		}
		time.Sleep(20 * time.Millisecond)
	}
	for {
		a.snap.mu.Lock()
		running := a.snap.busy
		a.snap.mu.Unlock()
		if !running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the copy did not end")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A failed copy starts no new try for 24 hours. A good copy after the wait clears the record.
func TestWeeklySnapshotWaitsAfterAFailure(t *testing.T) {
	a := gatewayApp(t, "", "")
	now := time.Now()
	// A folder at the name of the copy makes the copy fail.
	blocked := filepath.Join(db.SnapshotsDir(a.DataDir), "weekly-"+now.Format("20060102")+".db")
	if err := os.MkdirAll(filepath.Join(blocked, "inner"), 0o700); err != nil {
		t.Fatal(err)
	}
	waitDone(t, a.startWeeklySnapshot(ctx, now, noTurn))
	if a.failedAt().IsZero() {
		t.Fatal("the failure must be recorded")
	}
	for _, later := range []time.Duration{30 * time.Second, 23 * time.Hour} {
		if done := a.startWeeklySnapshot(ctx, now.Add(later), noTurn); done != nil {
			<-done
			t.Fatalf("a new try must wait 24 hours, it started after %v", later)
		}
	}
	day2 := now.Add(25 * time.Hour)
	waitDone(t, a.startWeeklySnapshot(ctx, day2, noTurn))
	if got := weeklyNames(t, a); !slices.Equal(got, []string{"weekly-" + day2.Format("20060102") + ".db"}) {
		t.Fatal(got)
	}
	if !a.failedAt().IsZero() {
		t.Fatal("a good copy must clear the failure")
	}
}

// The gate refuses while a copy runs, after a failure for 24 hours, and while a turn runs. A
// refused start changes no state.
func TestWeeklyGate(t *testing.T) {
	a := gatewayApp(t, "", "")
	now := time.Now()
	if !a.weeklyGate(now, func() bool { return false }) {
		t.Fatal("no weekly copy exists, so the gate opens")
	}
	if a.weeklyGate(now, func() bool { return false }) {
		t.Fatal("the gate is closed while a copy runs")
	}
	a.weeklyDone(now, errors.New("disk full"), false)
	if a.weeklyGate(now.Add(23*time.Hour), func() bool { return false }) {
		t.Fatal("no new copy for 24 hours after a failure")
	}
	if a.weeklyGate(now.Add(25*time.Hour), func() bool { return true }) {
		t.Fatal("no copy while a turn runs")
	}
	if !a.weeklyGate(now.Add(25*time.Hour), func() bool { return false }) {
		t.Fatal("the busy skip changed no state, so the next tick opens the gate")
	}
}
