package app

import (
	"context"
	"strconv"
	"time"
)

// The kv keys of the clean-stop record. A clean stop also writes the heartbeat, so the
// heartbeat alone cannot tell a crash from a clean stop.
const (
	// CleanStopKey holds the time of the last clean stop, in Unix ms. The next start removes it.
	CleanStopKey = "gateway.clean_stop"
	// UncleanAtKey holds the last heartbeat before an unclean stop, in Unix ms. Doctor reads it.
	UncleanAtKey = "gateway.unclean_at"
	// CleanStopAwareKey holds the version of the last gateway that writes CleanStopKey. An older
	// binary never writes CleanStopKey, so the check needs proof that the last run wrote it.
	CleanStopAwareKey = "gateway.clean_stop_aware"
)

// CheckUncleanStop reads and removes the clean-stop key of the last run. When the last run
// wrote a heartbeat and no clean-stop key, it logs a warning and keeps the heartbeat time in
// UncleanAtKey. It checks only when CleanStopAwareKey holds the version in LastVersionKey,
// which is the version of the last run. After a downgrade, the last run was an older binary
// that wrote no clean-stop key, and the two values differ. It then sets CleanStopAwareKey to
// the version of this binary. Call it before BootNotice, because BootNotice writes
// LastVersionKey. Call it before Housekeeping, because Housekeeping writes a new heartbeat. An
// error is logged.
func (a *App) CheckUncleanStop(ctx context.Context) {
	awareOf, hasAware, err := a.DB.KVGet(ctx, CleanStopAwareKey)
	if err != nil {
		a.Log.Warn("gateway: cannot read the clean-stop record", "err", err.Error())
	}
	last, hasLast, err := a.DB.KVGet(ctx, LastVersionKey)
	if err != nil {
		a.Log.Warn("gateway: cannot read the clean-stop record", "err", err.Error())
	}
	aware := hasAware && hasLast && awareOf == last
	_, clean, err := a.DB.KVGet(ctx, CleanStopKey)
	if err != nil {
		a.Log.Warn("gateway: cannot read the clean-stop record", "err", err.Error())
	}
	alive, hasAlive := AliveAt(ctx, a.DB)
	if err := a.DB.KVDelete(ctx, CleanStopKey); err != nil {
		a.Log.Warn("gateway: cannot clear the clean-stop record", "err", err.Error())
	}
	if err := a.DB.KVSet(ctx, CleanStopAwareKey, a.version); err != nil {
		a.Log.Warn("gateway: cannot write the clean-stop marker", "err", err.Error())
	}
	if !aware || !hasAlive || clean {
		return
	}
	a.Log.Warn("gateway: the last run did not stop cleanly (last heartbeat " + alive.Local().Format("2006-01-02 15:04") + ")")
	if err := a.DB.KVSet(ctx, UncleanAtKey, strconv.FormatInt(alive.UnixMilli(), 10)); err != nil {
		a.Log.Warn("gateway: cannot record the unclean stop", "err", err.Error())
	}
}

// WriteCleanStop records a clean stop. runGateway calls it at the end of a clean stop.
func (a *App) WriteCleanStop(ctx context.Context) {
	if err := a.DB.KVSet(ctx, CleanStopKey, strconv.FormatInt(time.Now().UnixMilli(), 10)); err != nil {
		a.Log.Warn("gateway: cannot record the clean stop", "err", err.Error())
	}
}
