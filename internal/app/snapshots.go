package app

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/dnwandana/tether-agent/internal/db"
)

// weeklyEvery is the age of the newest weekly copy that starts a new copy.
const weeklyEvery = 7 * 24 * time.Hour

// weeklyRetryAfter is the wait after a failed weekly copy. A full disk or a damaged state.db
// fails again at once, and each try runs a full VACUUM INTO on the one connection.
const weeklyRetryAfter = 24 * time.Hour

// snapshotState is the state of the weekly copy of state.db. mu guards both fields.
type snapshotState struct {
	mu sync.Mutex
	// busy is the in-flight flag of the weekly copy.
	busy bool
	// failedAt is the time of the last failed weekly copy. A good copy clears it. A restart
	// clears it too.
	failedAt time.Time
}

// weeklyGate reports whether a weekly copy starts now. It refuses for weeklyRetryAfter after a
// failure, while the newest weekly-*.db is younger than weeklyEvery, while busy reports a
// running turn, and while a copy runs. It sets the in-flight flag only when it returns true.
func (a *App) weeklyGate(now time.Time, busy func() bool) bool {
	a.snap.mu.Lock()
	failedAt := a.snap.failedAt
	a.snap.mu.Unlock()
	if !failedAt.IsZero() && now.Sub(failedAt) < weeklyRetryAfter {
		return false
	}
	dir := db.SnapshotsDir(a.DataDir)
	files, err := db.ListSnapshots(dir)
	if err != nil {
		a.Log.Warn("snapshot: cannot read the snapshot folder", "dir", dir, "err", err.Error())
		return false
	}
	for _, f := range files {
		if strings.HasPrefix(f.Name, "weekly-") {
			if now.Sub(f.ModTime) < weeklyEvery {
				return false
			}
			break
		}
	}
	if busy() {
		return false
	}
	a.snap.mu.Lock()
	defer a.snap.mu.Unlock()
	if a.snap.busy {
		return false
	}
	a.snap.busy = true
	return true
}

// weeklyDone clears the in-flight flag. After an error it records the failure time, unless
// stopped is true, because a stop of the gateway is not a failure. A good copy clears the record.
func (a *App) weeklyDone(now time.Time, err error, stopped bool) {
	a.snap.mu.Lock()
	defer a.snap.mu.Unlock()
	a.snap.busy = false
	switch {
	case err == nil:
		a.snap.failedAt = time.Time{}
	case !stopped:
		a.snap.failedAt = now
	}
}

// startWeeklySnapshot starts the weekly copy of state.db in its own goroutine, so the tick
// does not wait. It starts the copy when the newest weekly-*.db is weeklyEvery old or older,
// or when no weekly copy exists. It starts no copy while busy reports a running turn, or
// while a copy runs, because VACUUM INTO holds the one connection of the process. After a
// good copy it rotates the copies. A failure logs a warning, and no new copy starts for
// weeklyRetryAfter. It returns a channel that closes when the copy ends, or nil when it
// starts no copy.
func (a *App) startWeeklySnapshot(ctx context.Context, now time.Time, busy func() bool) <-chan struct{} {
	if !a.weeklyGate(now, busy) {
		return nil
	}
	dir := db.SnapshotsDir(a.DataDir)
	done := make(chan struct{})
	go func() {
		defer close(done)
		path, err := db.TakeSnapshot(ctx, a.DB, dir, "weekly-"+now.Format("20060102")+".db")
		// A stop of the gateway cancels ctx. That is not a failure of the copy.
		a.weeklyDone(now, err, ctx.Err() != nil)
		if err != nil {
			a.Log.Warn("snapshot: the weekly copy of state.db failed", "dir", dir, "err", err.Error())
			return
		}
		a.Log.Info("snapshot: the weekly copy of state.db is done", "path", path)
		if err := db.RotateSnapshots(dir, now); err != nil {
			a.Log.Warn("snapshot: the rotation of the state.db snapshots failed", "dir", dir, "err", err.Error())
		}
	}()
	return done
}
