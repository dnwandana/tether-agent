package app

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/dnwandana/tether-agent/internal/ctxmgr"
	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// housekeepingInterval returns the time between two housekeeping runs. config.Load fills
// the default of gateway.housekeeping_interval_s.
func (a *App) housekeepingInterval() time.Duration {
	return time.Duration(a.Cfg.Gateway.HousekeepingIntervalS) * time.Second
}

// aliveAtKey is the kv key of the gateway heartbeat, in Unix ms.
const aliveAtKey = "gateway.alive_at"

// heartbeatEvery is the time between two writes of the gateway heartbeat. Tests change it.
var heartbeatEvery = 60 * time.Second

// AliveAt returns the last heartbeat of a gateway. It returns false when no gateway wrote
// a heartbeat, or when the value is not a number.
func AliveAt(ctx context.Context, d *db.DB) (time.Time, bool) {
	v, ok, err := d.KVGet(ctx, aliveAtKey)
	if err != nil || !ok {
		return time.Time{}, false
	}
	ms, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.UnixMilli(ms), true
}

// WriteAliveAt writes the current time as the gateway heartbeat. The next gateway uses the
// last heartbeat as the time of the cut, so a turn marker of a long stop does not resume.
func WriteAliveAt(ctx context.Context, d *db.DB) error {
	return d.KVSet(ctx, aliveAtKey, strconv.FormatInt(time.Now().UnixMilli(), 10))
}

// heartbeat writes the gateway heartbeat and logs a failed write.
func (a *App) heartbeat(ctx context.Context) {
	if err := WriteAliveAt(ctx, a.DB); err != nil {
		a.Log.Warn("gateway: cannot save the heartbeat", "err", err.Error())
	}
}

// Housekeeping removes the spill files that are older than context.spill_retention_days,
// the media files that are older than media.cache_retention_days, and the automatic
// sessions that are older than sessions.retention_days. It also removes the stopped limit
// waits that are older than limitwait.StoppedKeep. It runs at once, and then each
// `gateway.housekeeping_interval_s` in a goroutine until ctx ends. At once, it also prepares
// the stored limit waits, resumes the turns that a restart cut, and reports the lost
// background delegations. When agent.limit_wait_max_s is 0, it ends the waits. Then it
// writes the gateway heartbeat, and again each heartbeatEvery until ctx ends.
func (a *App) Housekeeping(ctx context.Context) {
	a.housekeep(ctx)
	// Read the heartbeat of the last gateway before this process writes its first one.
	cut, _ := AliveAt(ctx, a.DB)
	// This step comes before the resume, because a cut continuation gets no resume note.
	if err := a.Gateway().RecoverLimits(ctx); err != nil {
		a.Log.Warn("housekeeping: cannot recover the limit waits", "err", err.Error())
	}
	if a.Cfg.Agent.LimitWaitMaxS == 0 && a.Cron != nil {
		if err := a.Cron.DropWaits(ctx); err != nil {
			a.Log.Warn("housekeeping: cannot end all waits of the cron jobs", "err", err.Error())
		}
	}
	// The cut turns resume before the lost batches are reported. The turn of a lost-batch
	// notice writes the marker of its key, so it replaces the queued texts of the marker.
	freshness := time.Duration(a.Cfg.Agent.ResumeFreshnessS) * time.Second
	outcomes, err := a.Gateway().ResumeInterrupted(ctx, cut, freshness)
	if err != nil {
		a.Log.Warn("housekeeping: cannot resume the cut turns", "err", err.Error())
	}
	// The goal restart step reads the outcomes, so a goal turn that resumed gets no second
	// continuation.
	if err := a.Gateway().ResumeGoals(ctx, cut, freshness, outcomes); err != nil {
		a.Log.Warn("housekeeping: cannot restart the goals", "err", err.Error())
	}
	// A restart loses the running background children. Each parent key gets a notice turn.
	if a.Batches != nil {
		if err := a.Batches.RecoverLost(ctx); err != nil {
			a.Log.Warn("housekeeping: cannot report all lost background delegations", "err", err.Error())
		}
	}
	a.heartbeat(ctx)
	runEvery(ctx, heartbeatEvery, a.heartbeat)
	runEvery(ctx, a.housekeepingInterval(), a.housekeep)
}

// housekeep runs one pass of the cleanup of the files and of the rows.
func (a *App) housekeep(ctx context.Context) {
	a.cleanSpill()
	a.cleanMedia()
	a.pruneSessions(ctx)
	a.pruneLimitWaits(ctx)
	a.pruneLog(ctx)
}

// pruneLimitWaits deletes the stopped limit waits that are older than limitwait.StoppedKeep.
// The waiting and running rows stay. sessions.retention_days has no effect on it.
func (a *App) pruneLimitWaits(ctx context.Context) {
	if a.Store == nil {
		return
	}
	n, err := a.Store.PruneLimitWaits(ctx, a.now().Add(-limitwait.StoppedKeep))
	if err != nil {
		a.Log.Warn("housekeeping: cannot delete the old limit waits; the next run tries again", "err", err.Error())
	}
	if n > 0 {
		a.Log.Info("housekeeping: old limit waits deleted", "count", n)
	}
}

// pruneSessions deletes the cron, subagent, and review sessions whose last activity is
// older than sessions.retention_days, and frees their state in the process. 0 keeps all.
func (a *App) pruneSessions(ctx context.Context) {
	days := a.Cfg.Sessions.RetentionDays
	if days <= 0 || a.Store == nil {
		return
	}
	ids, err := a.Store.PruneAutomatic(ctx, a.now().Add(-time.Duration(days)*24*time.Hour))
	for _, id := range ids {
		a.ForgetSession(id)
	}
	if err != nil {
		a.Log.Warn("housekeeping: cannot delete all old automatic sessions; the next run tries again", "err", err.Error())
	}
	if len(ids) > 0 {
		a.Log.Info("housekeeping: old automatic sessions deleted", "count", len(ids), "retention_days", days)
	}
}

// pruneLog deletes the approval log rows, and clears the args of the script calls, that are
// older than approvals.log_retention_days. 0 keeps all rows and args.
func (a *App) pruneLog(ctx context.Context) {
	days := a.Cfg.Approvals.LogRetentionDays
	if days <= 0 || a.Gate == nil {
		return
	}
	cutoff := a.now().Add(-time.Duration(days) * 24 * time.Hour)
	n, err := a.Gate.PruneLog(ctx, cutoff)
	if err != nil {
		a.Log.Warn("housekeeping: cannot delete the old approval log rows; the next run tries again", "err", err.Error())
	}
	if n > 0 {
		a.Log.Info("housekeeping: old approval log rows deleted", "count", n, "retention_days", days)
	}
	if a.Store == nil {
		return
	}
	n, err = a.Store.ClearCodeCallArgs(ctx, cutoff)
	if err != nil {
		a.Log.Warn("housekeeping: cannot clear the old args of the script calls; the next run tries again", "err", err.Error())
	}
	if n > 0 {
		a.Log.Info("housekeeping: old args of the script calls cleared", "count", n, "retention_days", days)
	}
}

// cronLogScope returns the log scope of a cron run: the scope of the origin chat of its job.
// A job with no origin chat, and a session that is not a cron run, give "".
func (a *App) cronLogScope(ctx context.Context, sess *sessions.Session) string {
	id, ok := strings.CutPrefix(sess.Key, "cron:")
	if !ok || a.Cron == nil {
		return ""
	}
	j, err := a.Cron.Get(ctx, id)
	if err != nil {
		return ""
	}
	return jobLogScope(j)
}

// cleanSpill removes the old spill files and logs the result.
func (a *App) cleanSpill() {
	days := a.Cfg.Context.SpillRetentionDays
	dir := filepath.Join(a.DataDir, "cache", "spill")
	n, err := ctxmgr.CleanupSpill(dir, time.Duration(days)*24*time.Hour, time.Now())
	if err != nil {
		a.Log.Warn("housekeeping: cannot remove all old spill files", "dir", dir, "err", err.Error())
	}
	if n > 0 {
		a.Log.Info("housekeeping: old spill files removed", "count", n)
	}
}

// cleanMedia removes the files in cache/media and cache/screenshots that are older than
// media.cache_retention_days, and logs the result. 0 keeps all files.
func (a *App) cleanMedia() {
	days := a.Cfg.Media.CacheRetentionDays
	if days <= 0 {
		return
	}
	total := 0
	for _, dir := range []string{
		filepath.Join(a.DataDir, "cache", "media"),
		filepath.Join(a.DataDir, "cache", "screenshots"),
	} {
		n, err := ctxmgr.CleanupSpill(dir, time.Duration(days)*24*time.Hour, a.now())
		if err != nil {
			a.Log.Warn("housekeeping: cannot remove all old media files", "dir", dir, "err", err.Error())
		}
		total += n
	}
	if total > 0 {
		a.Log.Info("housekeeping: old media files removed", "count", total, "retention_days", days)
	}
}
