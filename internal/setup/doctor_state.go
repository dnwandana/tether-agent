package setup

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/dnwandana/tether-agent/internal/app"
	"github.com/dnwandana/tether-agent/internal/cron"
	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/obs"
	"github.com/dnwandana/tether-agent/internal/security"
)

// checkStateDB reports the state.db that Run opened. The open also applies the missing
// migrations. A nil sdb with a nil openErr means the file does not exist, which is valid:
// the first run makes it. When a stored model answer exists, it also gives the
// "last answer" check.
func (d *Doctor) checkStateDB(ctx context.Context, sdb *db.DB, openErr error) []Check {
	c := Check{Name: "state.db", Status: StatusOK}
	path := filepath.Join(d.DataDir, "state.db")
	if sdb == nil && openErr == nil {
		c.Detail = "does not exist yet; the first chat or gateway run makes it"
		return []Check{c}
	}
	if openErr != nil {
		c.Status, c.Detail = StatusFail, openErr.Error()
		c.Next = "stop the gateway, keep a copy of " + path + ", and run tether doctor again"
		return []Check{c}
	}
	var version int
	if err := sdb.QueryRowContext(ctx, "SELECT coalesce(max(version), 0) FROM schema_version").Scan(&version); err != nil {
		c.Status, c.Detail = StatusFail, "cannot read schema_version: "+err.Error()
		c.Next = "keep a copy of " + path + " and report the problem"
		return []Check{c}
	}
	c.Detail = fmt.Sprintf("opens; the migrations are current (schema version %d)", version)
	out := []Check{c}
	// A failed read does not fail doctor. The check is only information.
	if l, ok, err := obs.ReadLastAnswer(ctx, sdb); err == nil && ok {
		out = append(out, lastAnswerCheck(l, time.Since(l.At)))
	}
	g := &security.Gate{DB: sdb}
	rows, listErr := g.ListAlways(ctx)
	if off, cause := g.GrantsOff(); off {
		out = append(out, Check{Name: "approvals", Status: StatusWarn,
			Detail: "Saved answers are off, because the answer store is damaged: " + cause + ".",
			Next:   "repair the approval_grants table in state.db, then restart the gateway"})
	} else if listErr == nil {
		out = append(out, Check{Name: "approvals", Status: StatusOK,
			Detail: fmt.Sprintf("%d Always answers (send /approvals to see them)", len(rows))})
	}
	if n, err := g.RemovedAlwaysCount(ctx); err == nil && n > 0 {
		detail := fmt.Sprintf("%d old Always answers were removed by the update. The gate asks again once for each command.", n)
		if n == 1 {
			detail = "1 old Always answer was removed by the update. The gate asks again once for each command."
		}
		out = append(out, Check{Name: "approvals notice", Status: StatusWarn, Detail: detail})
	}
	return out
}

// cronErrorMax is the length in characters of the error text in a cron warning.
const cronErrorMax = 80

// cronErrorText returns the last error of a job as one line cut at cronErrorMax characters.
// An empty last_error uses last_output, which holds the pause text of the scheduler. The
// redaction runs before the cut, so a secret across the cut cannot leave its head. red can be nil.
func cronErrorText(red *security.Redactor, lastError, lastOutput string) string {
	text := lastError
	if strings.TrimSpace(text) == "" {
		text = lastOutput
	}
	text = red.Redact(strings.Join(strings.Fields(text), " "))
	if r := []rune(text); len(r) > cronErrorMax {
		text = string(r[:cronErrorMax]) + "…"
	}
	return text
}

// snapshotMaxAge is the age of the newest state.db copy after which doctor warns, when a
// gateway ran in the data folder.
const snapshotMaxAge = 14 * 24 * time.Hour

// snapshotNext is the next action of a snapshots warning.
const snapshotNext = `look for "snapshot" in the gateway log, and check the free disk space`

// uncleanShowFor is the time for which doctor shows an unclean stop.
const uncleanShowFor = 7 * 24 * time.Hour

// checkUncleanStop reports the last unclean stop of the gateway while it is less than
// uncleanShowFor old. ok is false when there is nothing to show. sdb can be nil.
func (d *Doctor) checkUncleanStop(ctx context.Context, sdb *db.DB, now time.Time) (c Check, ok bool) {
	if sdb == nil {
		return Check{}, false
	}
	v, found, err := sdb.KVGet(ctx, app.UncleanAtKey)
	if err != nil || !found {
		return Check{}, false
	}
	ms, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return Check{}, false
	}
	at := time.UnixMilli(ms)
	if now.Sub(at) >= uncleanShowFor {
		return Check{}, false
	}
	return Check{Name: "last stop", Status: StatusWarn,
		Detail: "the last run did not stop cleanly (" + at.Local().Format("2006-01-02 15:04") + ")",
		Next:   "read the gateway log before that time, for example with journalctl --user -u tether"}, true
}

// checkSnapshots reports the state.db copies in <data>/snapshots: the count, the age of the
// newest copy, and the total size. It reads only the files that end in .db. It warns when
// the newest copy is more than snapshotMaxAge old, or no copy exists, and sdb has a gateway
// heartbeat. sdb can be nil.
func (d *Doctor) checkSnapshots(ctx context.Context, sdb *db.DB, now time.Time) Check {
	dir := db.SnapshotsDir(d.DataDir)
	files, err := db.ListSnapshots(dir)
	if err != nil {
		return Check{Name: "snapshots", Status: StatusWarn,
			Detail: "cannot read " + dir + ": " + err.Error(), Next: "check the mode of " + dir}
	}
	beat := false
	if sdb != nil {
		if _, ok, err := sdb.KVGet(ctx, "gateway.alive_at"); err == nil && ok {
			beat = true
		}
	}
	if len(files) == 0 {
		if beat {
			return Check{Name: "snapshots", Status: StatusWarn, Detail: "no copy of state.db exists", Next: snapshotNext}
		}
		return Check{Name: "snapshots", Status: StatusOK,
			Detail: "no copies yet; the gateway copies state.db each week and before each migration"}
	}
	var total int64
	for _, f := range files {
		total += f.Size
	}
	noun := "copies"
	if len(files) == 1 {
		noun = "copy"
	}
	c := Check{Name: "snapshots", Status: StatusOK,
		Detail: fmt.Sprintf("%d %s in %s, the newest %s, %.1f MB in total",
			len(files), noun, dir, obs.Ago(now.Sub(files[0].ModTime)), float64(total)/(1<<20))}
	if beat && now.Sub(files[0].ModTime) > snapshotMaxAge {
		c.Status = StatusWarn
		c.Next = snapshotNext
	}
	return c
}

// checkCron reports the cron jobs that need the owner: each job with a pause_reason, and
// each enabled job with a fail streak. A job that the owner paused gets no line. With no such
// job, it gives one ok line with the count of the jobs. After the cron lines, it gives the
// "cron owner check" line for each enabled job from a group that has no owner check. A nil sdb
// gives no line. red can be nil.
func (d *Doctor) checkCron(ctx context.Context, sdb *db.DB, red *security.Redactor) []Check {
	if sdb == nil {
		return nil
	}
	type job struct {
		id, name, pause, lastErr, lastOut string
		origin                            sql.NullString
		userID                            string
		enabled, streak, kept             int
	}
	var jobs []job
	rows, err := sdb.QueryContext(ctx, `SELECT id, name, enabled, fail_streak, pause_reason, last_error, last_output,
		origin, origin_user_id, origin_kept
		FROM cron_jobs ORDER BY CASE WHEN name = '' THEN id ELSE name END, id`)
	if err != nil {
		return []Check{{Name: "cron", Status: StatusWarn, Detail: "cannot read the cron jobs: " + err.Error()}}
	}
	for rows.Next() {
		var j job
		if err := rows.Scan(&j.id, &j.name, &j.enabled, &j.streak, &j.pause, &j.lastErr, &j.lastOut,
			&j.origin, &j.userID, &j.kept); err != nil {
			rows.Close()
			return []Check{{Name: "cron", Status: StatusWarn, Detail: "cannot read the cron jobs: " + err.Error()}}
		}
		jobs = append(jobs, j)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return []Check{{Name: "cron", Status: StatusWarn, Detail: "cannot read the cron jobs: " + err.Error()}}
	}
	var out []Check
	var noOwner []string
	for _, j := range jobs {
		label := j.name
		if label == "" {
			label = j.id
		}
		if j.enabled == 1 && noOwnerCheckRow(j.origin, j.userID, j.kept) {
			noOwner = append(noOwner, security.CleanSummary(red.Redact(label)))
		}
		text := cronErrorText(red, j.lastErr, j.lastOut)
		c := Check{Name: "cron " + red.Redact(label), Status: StatusWarn}
		switch {
		case j.pause == cron.PauseFailures:
			c.Detail = fmt.Sprintf("paused after %d failed runs in a row: %s", j.streak, text)
			c.Next = "fix the cause, then resume the job with /jobs"
		case j.pause == cron.PauseSchedule:
			c.Detail = "paused, because its stored schedule is not valid: " + text
			c.Next = "change the schedule of the job with /jobs"
		case j.pause == cron.PauseScript:
			c.Detail = cron.PauseText(j.pause)
			c.Next = "read the script, then resume the job with /jobs, or delete it"
		case j.pause == cron.PauseOwner:
			c.Detail = cron.PauseText(j.pause)
			c.Next = "delete the job with /jobs, or resume it to keep it"
		case j.pause != "":
			c.Detail = "paused (" + j.pause + "): " + text
			c.Next = "see the job with /jobs"
		case j.enabled == 1 && j.streak > 0:
			c.Detail = fmt.Sprintf("the last %d runs failed: %s", j.streak, text)
			if j.streak == 1 {
				c.Detail = "the last run failed: " + text
			}
			c.Next = "see the runs of the job with /jobs"
		default:
			continue
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		out = []Check{cronCountLine(len(jobs))}
	}
	if c, ok := cronOwnerCheck(noOwner); ok {
		out = append(out, c)
	}
	return out
}

// cronCountLine returns the ok line with the count of the cron jobs.
func cronCountLine(n int) Check {
	detail := fmt.Sprintf("%d jobs; none is paused or failing", n)
	switch n {
	case 0:
		detail = "no cron jobs"
	case 1:
		detail = "1 job; it is not paused or failing"
	}
	return Check{Name: "cron", Status: StatusOK, Detail: detail}
}

// noOwnerCheckRow reports whether a cron_jobs row has no owner check. A NULL origin or an
// origin that is not valid JSON gives false, so the row is skipped for this check only.
func noOwnerCheckRow(origin sql.NullString, userID string, kept int) bool {
	if !origin.Valid {
		return false
	}
	var o cron.Origin
	if json.Unmarshal([]byte(origin.String), &o) != nil {
		return false
	}
	o.UserID, o.Kept = userID, kept != 0
	return cron.NoOwnerCheck(o)
}

// cronOwnerCheck returns the doctor line for the enabled jobs from a group that have no owner
// check. ok is false when names is empty.
func cronOwnerCheck(names []string) (c Check, ok bool) {
	if len(names) == 0 {
		return Check{}, false
	}
	detail := fmt.Sprintf("%d jobs from a group have no owner check: %s.", len(names), strings.Join(names, ", "))
	if len(names) == 1 {
		detail = "1 job from a group has no owner check: " + names[0] + "."
	}
	return Check{Name: "cron owner check", Status: StatusWarn, Detail: detail,
		Next: "Delete the job with /jobs, then make it again from a private chat."}, true
}
