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

// snapshotBusy holds the data folders that have a weekly copy in progress. It is the in-flight
// flag of startWeeklySnapshot.
var snapshotBusy sync.Map

// snapshotFailedAt holds the time of the last failed weekly copy of each data folder. A good
// copy removes the entry. A restart clears it.
var snapshotFailedAt sync.Map

// startWeeklySnapshot starts the weekly copy of state.db in its own goroutine, so the tick
// does not wait. It starts the copy when the newest weekly-*.db is weeklyEvery old or older,
// or when no weekly copy exists. It starts no copy while busy reports a running turn, or
// while a copy runs, because VACUUM INTO holds the one connection of the process. After a
// good copy it rotates the copies. A failure logs a warning, and no new copy starts for
// weeklyRetryAfter. It returns a channel that closes when the copy ends, or nil when it
// starts no copy.
func (a *App) startWeeklySnapshot(ctx context.Context, now time.Time, busy func() bool) <-chan struct{} {
	if at, ok := snapshotFailedAt.Load(a.DataDir); ok && now.Sub(at.(time.Time)) < weeklyRetryAfter {
		return nil
	}
	dir := db.SnapshotsDir(a.DataDir)
	files, err := db.ListSnapshots(dir)
	if err != nil {
		a.Log.Warn("snapshot: cannot read the snapshot folder", "dir", dir, "err", err.Error())
		return nil
	}
	for _, f := range files {
		if strings.HasPrefix(f.Name, "weekly-") {
			if now.Sub(f.ModTime) < weeklyEvery {
				return nil
			}
			break
		}
	}
	if busy() {
		return nil
	}
	if _, loaded := snapshotBusy.LoadOrStore(a.DataDir, struct{}{}); loaded {
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer snapshotBusy.Delete(a.DataDir)
		path, err := db.TakeSnapshot(ctx, a.DB, dir, "weekly-"+now.Format("20060102")+".db")
		if err != nil {
			// A stop of the gateway cancels ctx. That is not a failure of the copy.
			if ctx.Err() == nil {
				snapshotFailedAt.Store(a.DataDir, now)
			}
			a.Log.Warn("snapshot: the weekly copy of state.db failed", "dir", dir, "err", err.Error())
			return
		}
		snapshotFailedAt.Delete(a.DataDir)
		a.Log.Info("snapshot: the weekly copy of state.db is done", "path", path)
		if err := db.RotateSnapshots(dir, now); err != nil {
			a.Log.Warn("snapshot: the rotation of the state.db snapshots failed", "dir", dir, "err", err.Error())
		}
	}()
	return done
}
