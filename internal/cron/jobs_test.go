package cron

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/dbtest"
)

var ctx = context.Background()

// clock is a test clock that the tests can move.
type clock struct{ t time.Time }

func (c *clock) Now() time.Time { return c.t }

func fixedNow(y, mo, d, h, mi int) *clock {
	return &clock{t: time.Date(y, time.Month(mo), d, h, mi, 0, 0, time.UTC)}
}

func store(t *testing.T, c *clock) *Store {
	t.Helper()
	d := dbtest.Open(t)
	valid := map[string]bool{"web": true, "terminal": true, "file": true}
	return &Store{DB: d, Loc: time.UTC, Now: c.Now, ValidToolset: func(s string) bool { return valid[s] }, IsPrivate: NeverPrivate}
}

// histStore returns a store that keeps runHistory runs of each job and pauses at 10 failures.
func histStore(t *testing.T, c *clock, runHistory int) *Store {
	t.Helper()
	s := store(t, c)
	s.RunHistory, s.FailStreakLimit = runHistory, 10
	return s
}

// runRec is the record of a run that ended at once and was sent.
func runRec(status RunStatus, output string, at time.Time) RunRecord {
	return RunRecord{Status: status, LastStatus: status, Delivery: DeliverySent, Output: output,
		RanAt: at, FinishedAt: at.Add(time.Second)}
}

// stopRec is the record of a run that a shutdown stopped.
func stopRec(output string, at time.Time) RunRecord {
	return RunRecord{Status: StatusStopped, LastStatus: StatusStopped, Delivery: DeliveryNone, Output: output,
		RanAt: at, FinishedAt: at}
}

// storedRun is one cron_runs row.
type storedRun struct {
	id, started, finished                            int64
	status, delivery, output, deliveryErr, sessionID string
}

// storedRuns reads the cron_runs rows of the job, oldest first. It closes the rows before it
// returns, because the database has one connection.
func storedRuns(t *testing.T, s *Store, jobID string) []storedRun {
	t.Helper()
	rows, err := s.DB.QueryContext(ctx, `SELECT id, started_at, finished_at, status, delivery, output,
		delivery_error, session_id FROM cron_runs WHERE job_id=? ORDER BY id`, jobID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []storedRun
	for rows.Next() {
		var r storedRun
		if err := rows.Scan(&r.id, &r.started, &r.finished, &r.status, &r.delivery, &r.output,
			&r.deliveryErr, &r.sessionID); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCreateComputesNextRun(t *testing.T) {
	s := store(t, fixedNow(2026, 10, 27, 10, 0))
	j, err := s.Create(ctx, Job{Name: "digest", Schedule: "0 1 * * *", Prompt: "GitHub trending digest", Enabled: true})
	if err != nil || j.NextRun.Day() != 28 || j.RepeatLeft != -1 {
		t.Fatal(j, err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{8}$`).MatchString(j.ID) {
		t.Fatal("id", j.ID)
	}
	got, err := s.Get(ctx, j.ID)
	if err != nil || got.Name != "digest" || !got.NextRun.Equal(j.NextRun) || !got.Enabled || !got.LastRun.IsZero() {
		t.Fatal(got, err)
	}
}

func TestCreateRoundTripsAllFields(t *testing.T) {
	s := store(t, fixedNow(2026, 10, 27, 10, 0))
	dir := t.TempDir()
	in := Job{Name: "n", Schedule: "every 2h", Prompt: "p", Script: "check.sh", Deliver: "telegram:-100:17585",
		Skills: []string{"a", "b"}, Model: &ModelPin{Provider: "cheap", Model: "m1"}, Toolsets: []string{"web"},
		Workdir: dir, RepeatLeft: 3, Enabled: true,
		Origin:           Origin{Source: "telegram", ChatID: "-100", ThreadID: "17585", SessionKey: "telegram:group:-100:17585"},
		CreatedBySession: "sess1"}
	j, err := s.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Script != "check.sh" || got.Deliver != in.Deliver || len(got.Skills) != 2 || got.Skills[1] != "b" ||
		got.Model == nil || *got.Model != *in.Model || len(got.Toolsets) != 1 || got.Workdir != dir ||
		got.RepeatLeft != 3 || got.Origin != in.Origin || got.CreatedBySession != "sess1" || got.Schedule != "every 2h" {
		t.Fatalf("%+v", got)
	}
}

func TestCreateDefaultName(t *testing.T) {
	s := store(t, fixedNow(2026, 10, 27, 10, 0))
	j, err := s.Create(ctx, Job{Schedule: "30m", Prompt: "Check the disk space on the server and report it", Enabled: true})
	if err != nil || j.Name == "" {
		t.Fatal(j, err)
	}
}

func TestValidation(t *testing.T) {
	s := store(t, fixedNow(2026, 10, 27, 10, 0))
	for _, bad := range []Job{
		{Schedule: "30m"},
		{Prompt: "x"},
		{Schedule: "30m", NoAgent: true},
		{Schedule: "30m", Prompt: "x", Workdir: "rel/path"},
		{Schedule: "30m", Prompt: "x", Workdir: "/no/such/dir/at/all"},
		{Schedule: "30m", Prompt: "x", Toolsets: []string{"nope"}},
		{Schedule: "30m", Prompt: "x", Deliver: "slack:#x"},
		{Schedule: "30m", Prompt: "x", Deliver: "telegram:"},
		{Schedule: "30m", Prompt: "x", Deliver: "telegram:-100:abc"},
		{Schedule: "sometimes", Prompt: "x"},
		{Schedule: "2026-10-01T09:00", Prompt: "x"},
		{Schedule: "30m", Prompt: "x", Skills: []string{""}},
	} {
		if _, err := s.Create(ctx, bad); err == nil {
			t.Fatalf("%+v", bad)
		}
	}
	for _, good := range []Job{
		{Schedule: "30m", NoAgent: true, Script: "a.sh"},
		{Schedule: "30m", Prompt: "x", Deliver: "origin"},
		{Schedule: "30m", Prompt: "x", Deliver: "local"},
		{Schedule: "30m", Prompt: "x", Deliver: "telegram:-100"},
		{Schedule: "30m", Prompt: "x", Deliver: "telegram:-100:17585"},
		{Schedule: "30m", Prompt: "x", Workdir: t.TempDir(), Toolsets: []string{"web", "file"}},
	} {
		if _, err := s.Create(ctx, good); err != nil {
			t.Fatalf("%+v: %v", good, err)
		}
	}
}

func TestOneShotDisablesAfterRun(t *testing.T) {
	c := fixedNow(2026, 10, 27, 10, 0)
	s := store(t, c)
	j, err := s.Create(ctx, Job{Schedule: "2026-10-28T09:00", Prompt: "x", Enabled: true})
	if err != nil || j.RepeatLeft != 1 || !j.NextRun.Equal(time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC)) {
		t.Fatal(j, err)
	}
	c.t = j.NextRun
	if err := s.MarkRun(ctx, j.ID, runRec("ok", "done", c.t)); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, j.ID)
	if got.Enabled || !got.NextRun.IsZero() || got.LastStatus != "ok" || got.LastOutput != "done" || !got.LastRun.Equal(c.t) {
		t.Fatalf("%+v", got)
	}
	// The stored one-shot time is now in the past. A resume must refuse it.
	if err := s.SetEnabled(ctx, j.ID, true); err == nil {
		t.Fatal("resume of a past one-shot job")
	}
}

func TestRepeatCount(t *testing.T) {
	c := fixedNow(2026, 10, 27, 10, 0)
	s := store(t, c)
	j, _ := s.Create(ctx, Job{Schedule: "every 1h", Prompt: "x", RepeatLeft: 2, Enabled: true})
	for i := 0; i < 2; i++ {
		c.t = c.t.Add(time.Hour)
		if err := s.MarkRun(ctx, j.ID, runRec("ok", "", c.t)); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := s.Get(ctx, j.ID)
	if got.Enabled || got.RepeatLeft != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestMarkRunNextRunNeverInPast(t *testing.T) {
	c := fixedNow(2026, 10, 27, 10, 0)
	s := store(t, c)
	j, _ := s.Create(ctx, Job{Schedule: "every 30m", Prompt: "x", Enabled: true})
	ranAt := c.t.Add(30 * time.Minute)
	c.t = ranAt.Add(2 * time.Hour) // the run took two hours
	if err := s.MarkRun(ctx, j.ID, runRec("ok", "", ranAt)); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, j.ID)
	if !got.NextRun.After(c.t) || got.RepeatLeft != -1 || !got.Enabled {
		t.Fatalf("%+v", got)
	}
}

func TestMarkStoppedKeepsRepeat(t *testing.T) {
	c := fixedNow(2026, 10, 27, 10, 0)
	s := store(t, c)
	j, _ := s.Create(ctx, Job{Schedule: "every 1h", Prompt: "x", RepeatLeft: 3, Enabled: true})
	c.t = j.NextRun
	if err := s.MarkStopped(ctx, j.ID, stopRec("stopped", c.t)); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, j.ID)
	if !got.Enabled || got.RepeatLeft != 3 || !got.NextRun.After(c.t) || got.LastStatus != StatusStopped ||
		got.LastOutput != "stopped" {
		t.Fatalf("%+v", got)
	}
}

// A one-shot job that two shutdowns in a row stop is used up, and its output tells why.
func TestMarkStoppedTwiceUsesUpOneShot(t *testing.T) {
	c := fixedNow(2026, 10, 27, 10, 0)
	s := store(t, c)
	j, _ := s.Create(ctx, Job{Schedule: "2026-10-28T09:00", Prompt: "x", Enabled: true})
	c.t = j.NextRun
	if err := s.MarkStopped(ctx, j.ID, stopRec("stopped 1", c.t)); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, j.ID)
	if !got.Enabled || got.RepeatLeft != 1 || !got.NextRun.Equal(c.t) || got.LastStatus != StatusStopped {
		t.Fatalf("the first stop keeps the job due: %+v", got)
	}
	c.t = c.t.Add(time.Minute)
	if err := s.MarkStopped(ctx, j.ID, stopRec("stopped 2", c.t)); err != nil {
		t.Fatal(err)
	}
	got, _ = s.Get(ctx, j.ID)
	if got.Enabled || got.RepeatLeft != 0 || !got.NextRun.IsZero() || got.LastStatus != StatusStopped ||
		got.LastOutput != "stopped 2\nThe job does not run again: two shutdowns in a row stopped it." {
		t.Fatalf("the second stop uses up the job: %+v", got)
	}
}

// A recurring job with repeats left moves to its next run at each stop. The stops do not
// count, also two in a row.
func TestMarkStoppedTwiceKeepsRecurringRepeat(t *testing.T) {
	c := fixedNow(2026, 10, 27, 10, 0)
	s := store(t, c)
	j, _ := s.Create(ctx, Job{Schedule: "every 1h", Prompt: "x", RepeatLeft: 3, Enabled: true})
	for range 2 {
		cur, _ := s.Get(ctx, j.ID)
		c.t = cur.NextRun
		if err := s.MarkStopped(ctx, j.ID, stopRec("stopped", c.t)); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := s.Get(ctx, j.ID)
	if !got.Enabled || got.RepeatLeft != 3 || !got.NextRun.After(c.t) || got.LastStatus != StatusStopped ||
		got.LastOutput != "stopped" {
		t.Fatalf("%+v", got)
	}
}

// An edit or a resume clears the stopped status, so the next stop keeps the job due again.
func TestEditClearsStoppedStatus(t *testing.T) {
	for name, edit := range map[string]func(s *Store, id string) error{
		"update": func(s *Store, id string) error {
			p := "y"
			_, err := s.Update(ctx, id, JobPatch{Prompt: &p})
			return err
		},
		"resume": func(s *Store, id string) error {
			if err := s.SetEnabled(ctx, id, false); err != nil {
				return err
			}
			return s.SetEnabled(ctx, id, true)
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := fixedNow(2026, 10, 27, 10, 0)
			s := store(t, c)
			j, _ := s.Create(ctx, Job{Schedule: "2026-10-28T09:00", Prompt: "x", Enabled: true})
			c.t = j.NextRun
			if err := s.MarkStopped(ctx, j.ID, stopRec("stopped", c.t)); err != nil {
				t.Fatal(err)
			}
			if err := edit(s, j.ID); err != nil {
				t.Fatal(err)
			}
			if got, _ := s.Get(ctx, j.ID); got.LastStatus != "" {
				t.Fatalf("the edit clears the stopped status: %+v", got)
			}
			c.t = c.t.Add(time.Minute)
			if err := s.MarkStopped(ctx, j.ID, stopRec("stopped", c.t)); err != nil {
				t.Fatal(err)
			}
			got, _ := s.Get(ctx, j.ID)
			if !got.Enabled || got.RepeatLeft != 1 || !got.NextRun.Equal(c.t) || got.LastStatus != StatusStopped {
				t.Fatalf("a stop after an edit keeps the job due: %+v", got)
			}
		})
	}
}

func TestUpdateEmptySliceClears(t *testing.T) {
	s := store(t, fixedNow(2026, 10, 27, 10, 0))
	j, _ := s.Create(ctx, Job{Schedule: "30m", Prompt: "x", Skills: []string{"a"}, Toolsets: []string{"web"}, Enabled: true})
	got, err := s.Update(ctx, j.ID, JobPatch{Skills: &[]string{}})
	if err != nil || len(got.Skills) != 0 || len(got.Toolsets) != 1 {
		t.Fatal(got, err)
	}
	got, err = s.Update(ctx, j.ID, JobPatch{Toolsets: &[]string{}})
	if err != nil || len(got.Toolsets) != 0 {
		t.Fatal(got, err)
	}
	got, _ = s.Get(ctx, j.ID)
	if len(got.Skills) != 0 || len(got.Toolsets) != 0 || got.Prompt != "x" {
		t.Fatalf("%+v", got)
	}
}

func TestUpdateScheduleRecomputesAndValidates(t *testing.T) {
	c := fixedNow(2026, 10, 27, 10, 0)
	s := store(t, c)
	j, _ := s.Create(ctx, Job{Schedule: "30m", Prompt: "x", Enabled: true})
	sched := "0 1 * * *"
	got, err := s.Update(ctx, j.ID, JobPatch{Schedule: &sched})
	if err != nil || !got.NextRun.Equal(time.Date(2026, 10, 28, 1, 0, 0, 0, time.UTC)) {
		t.Fatal(got, err)
	}
	bad := "rel/path"
	if _, err := s.Update(ctx, j.ID, JobPatch{Workdir: &bad}); err == nil {
		t.Fatal("update must validate")
	}
	past := "2026-10-01T09:00"
	if _, err := s.Update(ctx, j.ID, JobPatch{Schedule: &past}); err == nil {
		t.Fatal("update must refuse a past one-shot time")
	}
	model := ModelPin{Provider: "cheap"}
	if got, _ := s.Update(ctx, j.ID, JobPatch{Model: &model}); got.Model == nil || got.Model.Provider != "cheap" {
		t.Fatal(got.Model)
	}
	if got, _ := s.Update(ctx, j.ID, JobPatch{Model: &ModelPin{}}); got.Model != nil {
		t.Fatal("an empty model pin clears the field", got.Model)
	}
}

func TestUpdateNextRunMarksDue(t *testing.T) {
	c := fixedNow(2026, 10, 27, 10, 0)
	s := store(t, c)
	j, _ := s.Create(ctx, Job{Schedule: "0 1 * * *", Prompt: "x", Enabled: true})
	now := c.Now()
	got, err := s.Update(ctx, j.ID, JobPatch{NextRun: &now})
	if err != nil || !got.NextRun.Equal(now) {
		t.Fatal(got, err)
	}
	due, _ := s.Due(ctx, now)
	if len(due) != 1 || due[0].ID != j.ID {
		t.Fatal(due)
	}
}

func TestDueOrder(t *testing.T) {
	c := fixedNow(2026, 10, 27, 10, 0)
	s := store(t, c)
	a, _ := s.Create(ctx, Job{Name: "a", Schedule: "every 2h", Prompt: "x", Enabled: true})
	b, _ := s.Create(ctx, Job{Name: "b", Schedule: "every 1h", Prompt: "x", Enabled: true})
	_, _ = s.Create(ctx, Job{Name: "c", Schedule: "every 3h", Prompt: "x", Enabled: true})
	off, _ := s.Create(ctx, Job{Name: "off", Schedule: "every 1h", Prompt: "x", Enabled: false})
	due, err := s.Due(ctx, c.t.Add(2*time.Hour))
	if err != nil || len(due) != 2 || due[0].ID != b.ID || due[1].ID != a.ID {
		t.Fatal(due, err)
	}
	for _, j := range due {
		if j.ID == off.ID {
			t.Fatal("a disabled job is never due")
		}
	}
}

func TestSetEnabledAndRemove(t *testing.T) {
	c := fixedNow(2026, 10, 27, 10, 0)
	s := store(t, c)
	j, _ := s.Create(ctx, Job{Schedule: "every 1h", Prompt: "x", Enabled: true})
	if err := s.SetEnabled(ctx, j.ID, false); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(5 * time.Hour)
	if due, _ := s.Due(ctx, c.t); len(due) != 0 {
		t.Fatal("paused")
	}
	if err := s.SetEnabled(ctx, j.ID, true); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, j.ID)
	if !got.Enabled || !got.NextRun.After(c.t) {
		t.Fatalf("a resume moves a past next run after now: %+v", got)
	}
	if err := s.Remove(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, j.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := s.Remove(ctx, j.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := s.MarkRun(ctx, j.ID, runRec("ok", "", c.t)); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestListOrder(t *testing.T) {
	c := fixedNow(2026, 10, 27, 10, 0)
	s := store(t, c)
	a, _ := s.Create(ctx, Job{Name: "a", Schedule: "30m", Prompt: "x", Enabled: true})
	c.t = c.t.Add(time.Minute)
	b, _ := s.Create(ctx, Job{Name: "b", Schedule: "30m", Prompt: "x", Enabled: true})
	l, err := s.List(ctx)
	if err != nil || len(l) != 2 || l[0].ID != a.ID || l[1].ID != b.ID {
		t.Fatal(l, err)
	}
}

// A job that one Store creates is visible to a second Store on the same file (the chat and
// gateway roles).
func TestJobVisibleAcrossProcesses(t *testing.T) {
	c := fixedNow(2026, 10, 27, 10, 0)
	p := filepath.Join(t.TempDir(), "state.db")
	d1, _ := db.Open(p)
	defer d1.Close()
	d2, _ := db.Open(p)
	defer d2.Close()
	chat := &Store{DB: d1, Loc: time.UTC, Now: c.Now, IsPrivate: NeverPrivate}
	gw := &Store{DB: d2, Loc: time.UTC, Now: c.Now, IsPrivate: NeverPrivate}
	j, err := chat.Create(ctx, Job{Schedule: "30m", Prompt: "x", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	due, _ := gw.Due(ctx, c.t.Add(30*time.Minute))
	if len(due) != 1 || due[0].ID != j.ID {
		t.Fatal(due)
	}
}

// setStreak writes fail_streak directly, so a test can start from any count.
func setStreak(t *testing.T, s *Store, id string, n int) {
	t.Helper()
	if _, err := s.DB.ExecContext(ctx, `UPDATE cron_jobs SET fail_streak=? WHERE id=?`, n, id); err != nil {
		t.Fatal(err)
	}
}

// fail_streak goes through the insert, the scan, and the full-row write.
func TestFailStreakStoredAndRead(t *testing.T) {
	s := store(t, fixedNow(2026, 11, 16, 10, 0))
	j, err := s.Create(ctx, Job{Schedule: "every 1h", Prompt: "x", Enabled: true})
	if err != nil || j.FailStreak != 0 {
		t.Fatal(j, err)
	}
	setStreak(t, s, j.ID, 7)
	got, err := s.Get(ctx, j.ID)
	if err != nil || got.FailStreak != 7 {
		t.Fatal(got.FailStreak, err)
	}
	if l, err := s.List(ctx); err != nil || len(l) != 1 || l[0].FailStreak != 7 {
		t.Fatal(l, err)
	}
	// A pause writes the full row. The count stays.
	if err := s.SetEnabled(ctx, j.ID, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, j.ID); got.FailStreak != 7 || got.Enabled {
		t.Fatalf("%+v", got)
	}
}

// A resume sets the count to 0: SetEnabled(true) and an update with Enabled.
func TestResumeClearsFailStreak(t *testing.T) {
	s := store(t, fixedNow(2026, 11, 16, 10, 0))
	j, _ := s.Create(ctx, Job{Schedule: "every 1h", Prompt: "x", Enabled: true})
	if err := s.SetEnabled(ctx, j.ID, false); err != nil {
		t.Fatal(err)
	}
	setStreak(t, s, j.ID, 10)
	if err := s.SetEnabled(ctx, j.ID, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, j.ID); got.FailStreak != 0 || !got.Enabled {
		t.Fatalf("SetEnabled(true) clears the count: %+v", got)
	}
	if err := s.SetEnabled(ctx, j.ID, false); err != nil {
		t.Fatal(err)
	}
	setStreak(t, s, j.ID, 10)
	on := true
	got, err := s.Update(ctx, j.ID, JobPatch{Enabled: &on})
	if err != nil || got.FailStreak != 0 || !got.Enabled {
		t.Fatalf("an update with Enabled clears the count: %+v %v", got, err)
	}
}

// An edit of the task sets the count to 0. A rename, a new target, a new repeat count, or a
// patch with the same value keeps the count.
func TestUpdateFailStreakReset(t *testing.T) {
	str := func(v string) *string { return &v }
	repeat := 5
	for _, c := range []struct {
		name  string
		patch JobPatch
		want  int
	}{
		{"prompt", JobPatch{Prompt: str("y")}, 0},
		{"schedule", JobPatch{Schedule: str("every 2h")}, 0},
		{"toolsets", JobPatch{Toolsets: &[]string{"web"}}, 0},
		{"model", JobPatch{Model: &ModelPin{Provider: "cheap"}}, 0},
		{"same prompt", JobPatch{Prompt: str("x")}, 4},
		{"same schedule", JobPatch{Schedule: str("every 1h")}, 4},
		{"name", JobPatch{Name: str("renamed")}, 4},
		{"deliver", JobPatch{Deliver: str("local")}, 4},
		{"repeat", JobPatch{RepeatLeft: &repeat}, 4},
		{"effort", JobPatch{Effort: str("high")}, 0},
		{"same effort", JobPatch{Effort: str("")}, 4},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := store(t, fixedNow(2026, 11, 16, 10, 0))
			j, err := s.Create(ctx, Job{Schedule: "every 1h", Prompt: "x", Enabled: true})
			if err != nil {
				t.Fatal(err)
			}
			setStreak(t, s, j.ID, 4)
			got, err := s.Update(ctx, j.ID, c.patch)
			if err != nil || got.FailStreak != c.want {
				t.Fatalf("streak %d, want %d, err %v", got.FailStreak, c.want, err)
			}
		})
	}
}

func TestMarkRunWritesRunRow(t *testing.T) {
	c := fixedNow(2026, 11, 16, 10, 0)
	s := histStore(t, c, 50)
	j, _ := s.Create(ctx, Job{Schedule: "every 1h", Prompt: "x", Enabled: true})
	c.t = j.NextRun
	r := RunRecord{Status: "error", LastStatus: "delivery_failed", Delivery: DeliveryFailed, DeliveryErr: "flood wait",
		Output: "⚠ Cron job x failed: boom", SessionID: "19a8c4f0e10a2b7c41", RanAt: c.t,
		FinishedAt: c.t.Add(38 * time.Second)}
	if err := s.MarkRun(ctx, j.ID, r); err != nil {
		t.Fatal(err)
	}
	rows := storedRuns(t, s, j.ID)
	if len(rows) != 1 {
		t.Fatal(rows)
	}
	got := rows[0]
	if got.started != c.t.UnixMilli() || got.finished != c.t.Add(38*time.Second).UnixMilli() ||
		got.status != "error" || got.delivery != DeliveryFailed || got.output != r.Output ||
		got.deliveryErr != "flood wait" || got.sessionID != "19a8c4f0e10a2b7c41" {
		t.Fatalf("%+v", got)
	}
	job, _ := s.Get(ctx, j.ID)
	if job.LastStatus != "delivery_failed" || job.LastOutput != r.Output || job.FailStreak != 1 {
		t.Fatalf("%+v", job)
	}
}

// The prune keeps the newest RunHistory rows of the job that ran, and only of that job.
func TestMarkRunPrunesToRunHistory(t *testing.T) {
	c := fixedNow(2026, 11, 16, 10, 0)
	s := histStore(t, c, 3)
	a, _ := s.Create(ctx, Job{Name: "a", Schedule: "every 1h", Prompt: "x", Enabled: true})
	b, _ := s.Create(ctx, Job{Name: "b", Schedule: "every 1h", Prompt: "x", Enabled: true})
	if err := s.MarkRun(ctx, b.ID, runRec("ok", "b 1", c.t)); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		c.t = c.t.Add(time.Hour)
		if err := s.MarkRun(ctx, a.ID, runRec("ok", fmt.Sprintf("run %d", i), c.t)); err != nil {
			t.Fatal(err)
		}
	}
	rows := storedRuns(t, s, a.ID)
	if len(rows) != 3 || rows[0].output != "run 3" || rows[2].output != "run 5" {
		t.Fatal(rows)
	}
	if len(storedRuns(t, s, b.ID)) != 1 {
		t.Fatal("the prune deletes only the rows of the job that ran")
	}
}

// cron.run_history lowered to 0: a new run writes no row and deletes the old rows of the job.
func TestMarkRunHistoryZero(t *testing.T) {
	c := fixedNow(2026, 11, 16, 10, 0)
	s := histStore(t, c, 50)
	j, _ := s.Create(ctx, Job{Schedule: "every 1h", Prompt: "x", Enabled: true})
	for i := range 2 {
		c.t = c.t.Add(time.Hour)
		if err := s.MarkRun(ctx, j.ID, runRec("ok", fmt.Sprintf("run %d", i), c.t)); err != nil {
			t.Fatal(err)
		}
	}
	if rows := storedRuns(t, s, j.ID); len(rows) != 2 {
		t.Fatal(rows)
	}
	s.RunHistory = 0
	c.t = c.t.Add(time.Hour)
	if err := s.MarkRun(ctx, j.ID, runRec("ok", "run 2", c.t)); err != nil {
		t.Fatal(err)
	}
	if rows := storedRuns(t, s, j.ID); len(rows) != 0 {
		t.Fatal("cron.run_history 0 writes no row and deletes the old rows", rows)
	}
	if got, _ := s.Get(ctx, j.ID); got.LastOutput != "run 2" || got.LastStatus != "ok" {
		t.Fatalf("%+v", got)
	}
}

// The row keeps 4000 runes of the output and "…". last_output keeps the full text.
func TestMarkRunCutsOutput(t *testing.T) {
	c := fixedNow(2026, 11, 16, 10, 0)
	s := histStore(t, c, 50)
	j, _ := s.Create(ctx, Job{Schedule: "every 1h", Prompt: "x", Enabled: true})
	long := strings.Repeat("é", RunOutputMaxRunes+1)
	if err := s.MarkRun(ctx, j.ID, runRec("ok", long, c.t)); err != nil {
		t.Fatal(err)
	}
	rows := storedRuns(t, s, j.ID)
	if want := strings.Repeat("é", 4000) + "…"; len(rows) != 1 || rows[0].output != want {
		t.Fatal(len(rows))
	}
	if got, _ := s.Get(ctx, j.ID); got.LastOutput != long {
		t.Fatal("last_output keeps the full text")
	}
}

// The count: error +1, stopped no change, ok 0 (also a silent run). The delivery has no effect.
func TestMarkRunFailStreak(t *testing.T) {
	c := fixedNow(2026, 11, 16, 10, 0)
	s := histStore(t, c, 50)
	j, _ := s.Create(ctx, Job{Schedule: "every 1h", Prompt: "x", Enabled: true})
	mark := func(r RunRecord, want int) {
		t.Helper()
		c.t = c.t.Add(time.Hour)
		r.RanAt, r.FinishedAt = c.t, c.t.Add(time.Second)
		fn := s.MarkRun
		if r.Status == StatusStopped {
			fn = s.MarkStopped
		}
		if err := fn(ctx, j.ID, r); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.Get(ctx, j.ID); got.FailStreak != want || !got.Enabled {
			t.Fatalf("after %s/%s: streak %d, want %d (%+v)", r.Status, r.Delivery, got.FailStreak, want, got)
		}
	}
	failed := runRec("error", "e3", time.Time{})
	failed.LastStatus, failed.Delivery, failed.DeliveryErr = "delivery_failed", DeliveryFailed, "flood wait"
	silent := runRec("ok", "[SILENT]", time.Time{})
	silent.Delivery = DeliverySilent
	mark(runRec("error", "e1", time.Time{}), 1)
	mark(runRec("error", "e2", time.Time{}), 2)
	mark(stopRec("stopped", time.Time{}), 2)
	mark(failed, 3)
	mark(silent, 0)
	mark(runRec("error", "e4", time.Time{}), 1)
	mark(runRec("ok", "fine", time.Time{}), 0)
}

// The owner resumed the job during its 10th failed run, so the stored count is 0. The store
// follows the scheduler: it pauses the job after the repeat step and writes 10, not 1.
func TestMarkRunPauseWritesStreak(t *testing.T) {
	c := fixedNow(2026, 11, 16, 10, 0)
	s := histStore(t, c, 50)
	j, _ := s.Create(ctx, Job{Name: "Backup check", Schedule: "every 1h", Prompt: "x", RepeatLeft: 5, Enabled: true})
	c.t = j.NextRun
	r := runRec("error", "⚠ Cron job Backup check failed: boom\n\n⏸ The job Backup check ("+j.ID+
		") is paused: it failed 10 runs in a row. Fix the cause. Then ask me to resume the job.", c.t)
	r.Pause, r.Streak = true, 10
	if err := s.MarkRun(ctx, j.ID, r); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, j.ID)
	if got.Enabled || !got.NextRun.IsZero() || got.FailStreak != 10 || got.RepeatLeft != 4 ||
		got.LastStatus != "error" || got.LastOutput != r.Output {
		t.Fatalf("%+v", got)
	}
	if rows := storedRuns(t, s, j.ID); len(rows) != 1 || rows[0].status != "error" || rows[0].output != r.Output {
		t.Fatal(rows)
	}
	// A resume clears the count.
	if err := s.SetEnabled(ctx, j.ID, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, j.ID); !got.Enabled || got.FailStreak != 0 {
		t.Fatalf("%+v", got)
	}
}

// The bad-schedule branch writes a row with the run status, the record delivery, and the
// notice. It updates the count like a normal run. Pause has no effect there.
func TestMarkRunBadScheduleWritesRow(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     string
		pause      bool
		wantStreak int
	}{
		{"ok resets", "ok", false, 0},
		{"error counts, pause has no effect", "error", true, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := fixedNow(2026, 11, 16, 10, 0)
			s := histStore(t, c, 50)
			j, _ := s.Create(ctx, Job{Name: "a", Schedule: "every 1h", Prompt: "x", Enabled: true})
			if _, err := s.DB.ExecContext(ctx, `UPDATE cron_jobs SET schedule='sometimes', fail_streak=2 WHERE id=?`, j.ID); err != nil {
				t.Fatal(err)
			}
			r := runRec(RunStatus(tc.status), "run text", c.t)
			r.Pause, r.Streak = tc.pause, 10
			if err := s.MarkRun(ctx, j.ID, r); !errors.Is(err, errBadSchedule) {
				t.Fatal(err)
			}
			got, _ := s.Get(ctx, j.ID)
			if got.Enabled || got.LastStatus != "error" || got.FailStreak != tc.wantStreak ||
				!strings.Contains(got.LastOutput, `"sometimes"`) {
				t.Fatalf("%+v", got)
			}
			rows := storedRuns(t, s, j.ID)
			if len(rows) != 1 || rows[0].status != tc.status || rows[0].delivery != DeliverySent ||
				rows[0].output != got.LastOutput {
				t.Fatal(rows)
			}
		})
	}
}

// A stopped run writes status stopped and delivery none, keeps the count, and never pauses.
// The row of a second stop in a row has the stoppedTwiceLine.
func TestMarkStoppedWritesRow(t *testing.T) {
	c := fixedNow(2026, 11, 16, 10, 0)
	s := histStore(t, c, 50)
	j, _ := s.Create(ctx, Job{Schedule: "every 1h", Prompt: "x", Enabled: true})
	if _, err := s.DB.ExecContext(ctx, `UPDATE cron_jobs SET fail_streak=4 WHERE id=?`, j.ID); err != nil {
		t.Fatal(err)
	}
	c.t = j.NextRun
	r := RunRecord{Status: "error", LastStatus: "error", Delivery: DeliverySent, Output: "stopped",
		RanAt: c.t, FinishedAt: c.t.Add(time.Second), Pause: true, Streak: 10}
	if err := s.MarkStopped(ctx, j.ID, r); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, j.ID)
	if !got.Enabled || got.FailStreak != 4 || got.LastStatus != StatusStopped {
		t.Fatalf("%+v", got)
	}
	rows := storedRuns(t, s, j.ID)
	if len(rows) != 1 || rows[0].status != string(StatusStopped) || rows[0].delivery != DeliveryNone || rows[0].output != "stopped" {
		t.Fatal(rows)
	}
	one, _ := s.Create(ctx, Job{Schedule: "2026-11-17T09:00", Prompt: "x", Enabled: true})
	c.t = one.NextRun
	if err := s.MarkStopped(ctx, one.ID, stopRec("stopped 1", c.t)); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(time.Minute)
	if err := s.MarkStopped(ctx, one.ID, stopRec("stopped 2", c.t)); err != nil {
		t.Fatal(err)
	}
	if rows := storedRuns(t, s, one.ID); len(rows) != 2 || rows[1].output != "stopped 2\n"+stoppedTwiceLine {
		t.Fatal(rows)
	}
}

// seedHistory records n runs of the job id, one hour apart, with the outputs "run 1" … "run n"
// and the sessions "sess1" … "sessn". Each run takes 30 s.
func seedHistory(t *testing.T, s *Store, c *clock, id string, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		c.t = c.t.Add(time.Hour)
		rec := RunRecord{Status: "ok", LastStatus: "ok", Delivery: DeliverySent, Output: fmt.Sprintf("run %d", i),
			SessionID: fmt.Sprintf("sess%d", i), RanAt: c.t, FinishedAt: c.t.Add(30 * time.Second)}
		if err := s.MarkRun(ctx, id, rec); err != nil {
			t.Fatal(err)
		}
	}
}

// runOutputs joins the outputs of rs with commas.
func runOutputs(rs []Run) string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.Output
	}
	return strings.Join(out, ",")
}

func TestRunsNewestFirst(t *testing.T) {
	c := fixedNow(2026, 10, 27, 10, 0)
	s := store(t, c)
	s.RunHistory = 50
	wib := time.FixedZone("WIB", 7*3600)
	s.Loc = wib
	j, err := s.Create(ctx, Job{Schedule: "every 1h", Prompt: "x", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	seedHistory(t, s, c, j.ID, 3)
	got, err := s.Runs(ctx, j.ID, 10, 0)
	if err != nil || len(got) != 3 {
		t.Fatal(got, err)
	}
	for i, r := range got {
		n := 3 - i
		start := time.Date(2026, 10, 27, 10+n, 0, 0, 0, time.UTC)
		if r.JobID != j.ID || r.Output != fmt.Sprintf("run %d", n) || r.SessionID != fmt.Sprintf("sess%d", n) ||
			r.Status != "ok" || r.Delivery != DeliverySent || r.DeliveryErr != "" ||
			!r.StartedAt.Equal(start) || r.FinishedAt.Sub(r.StartedAt) != 30*time.Second ||
			r.StartedAt.Location() != wib || r.FinishedAt.Location() != wib {
			t.Fatalf("run %d: %+v", i, r)
		}
		if i > 0 && r.ID >= got[i-1].ID {
			t.Fatal("the runs are not newest first", got)
		}
	}
}

func TestRunsLimitAndOffset(t *testing.T) {
	c := fixedNow(2026, 10, 27, 10, 0)
	s := store(t, c)
	s.RunHistory = 50
	j, _ := s.Create(ctx, Job{Schedule: "every 1h", Prompt: "x", Enabled: true})
	seedHistory(t, s, c, j.ID, 5)
	for _, tc := range []struct {
		limit, offset int
		want          string
	}{
		{2, 0, "run 5,run 4"},
		{2, 2, "run 3,run 2"},
		{2, 4, "run 1"},
		{10, 5, ""},
	} {
		got, err := s.Runs(ctx, j.ID, tc.limit, tc.offset)
		if err != nil || runOutputs(got) != tc.want {
			t.Fatalf("limit %d, offset %d: %q, %v", tc.limit, tc.offset, runOutputs(got), err)
		}
	}
}

func TestRunOfAnotherJob(t *testing.T) {
	c := fixedNow(2026, 10, 27, 10, 0)
	s := store(t, c)
	s.RunHistory = 50
	a, _ := s.Create(ctx, Job{Name: "a", Schedule: "every 1h", Prompt: "x", Enabled: true})
	b, _ := s.Create(ctx, Job{Name: "b", Schedule: "every 1h", Prompt: "x", Enabled: true})
	seedHistory(t, s, c, a.ID, 1)
	seedHistory(t, s, c, b.ID, 1)
	ra, err := s.Runs(ctx, a.ID, 1, 0)
	if err != nil || len(ra) != 1 {
		t.Fatal(ra, err)
	}
	got, err := s.Run(ctx, a.ID, ra[0].ID)
	if err != nil || got != ra[0] {
		t.Fatal(got, err)
	}
	for _, tc := range []struct {
		job string
		id  int64
	}{
		{b.ID, ra[0].ID},
		{a.ID, 999999},
		{a.ID, 0},
	} {
		if _, err := s.Run(ctx, tc.job, tc.id); !errors.Is(err, ErrRunNotFound) {
			t.Fatalf("job %s, run %d: %v", tc.job, tc.id, err)
		}
	}
}

func TestRemoveDeletesRuns(t *testing.T) {
	c := fixedNow(2026, 10, 27, 10, 0)
	s := store(t, c)
	s.RunHistory = 50
	a, _ := s.Create(ctx, Job{Name: "a", Schedule: "every 1h", Prompt: "x", Enabled: true})
	b, _ := s.Create(ctx, Job{Name: "b", Schedule: "every 1h", Prompt: "x", Enabled: true})
	seedHistory(t, s, c, a.ID, 2)
	seedHistory(t, s, c, b.ID, 2)
	// An old gateway binary can remove a job and leave its rows.
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO cron_runs (job_id, started_at, finished_at, status, delivery)
		VALUES ('gone', 1, 2, 'ok', 'none')`); err != nil {
		t.Fatal(err)
	}
	count := func(jobID string) int {
		var n int
		if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM cron_runs WHERE job_id=?`, jobID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if err := s.Remove(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if count(a.ID) != 0 || count("gone") != 0 || count(b.ID) != 2 {
		t.Fatal(count(a.ID), count("gone"), count(b.ID))
	}
	if err := s.Remove(ctx, a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if count(b.ID) != 2 {
		t.Fatal("a failed remove must not delete rows", count(b.ID))
	}
}

// The store masks secrets before it cuts the output. A cut first can split a secret, and then
// the exact-value redactor does not find the part that is left.
func TestMarkRunRedactsBeforeCut(t *testing.T) {
	c := fixedNow(2026, 11, 16, 10, 0)
	s := histStore(t, c, 50)
	s.Redact = func(text string) string { return strings.ReplaceAll(text, "SECRET-TOKEN-VALUE", "***") }
	j, _ := s.Create(ctx, Job{Schedule: "every 1h", Prompt: "x", Enabled: true})
	out := strings.Repeat("a", RunOutputMaxRunes-10) + "SECRET-TOKEN-VALUE"
	if err := s.MarkRun(ctx, j.ID, runRec("ok", out, c.t)); err != nil {
		t.Fatal(err)
	}
	rows := storedRuns(t, s, j.ID)
	if len(rows) != 1 {
		t.Fatal(rows)
	}
	if want := strings.Repeat("a", RunOutputMaxRunes-10) + "***"; rows[0].output != want {
		t.Fatalf("stored output ends with %q", rows[0].output[len(rows[0].output)-20:])
	}
}

func TestDraftOnlyRoundTrip(t *testing.T) {
	c := fixedNow(2026, 11, 18, 9, 0)
	s := store(t, c)
	s.IsPrivate = func(_ context.Context, t Target) bool { return t.ChatID == "5" }
	j, err := s.Create(ctx, Job{Name: "drafts", Schedule: "every 2h", Prompt: "p", DraftOnly: true,
		Deliver: "telegram:5", Enabled: true})
	if err != nil || !j.DraftOnly {
		t.Fatal(j, err)
	}
	off := false
	j, err = s.Update(ctx, j.ID, JobPatch{DraftOnly: &off})
	if err != nil || j.DraftOnly {
		t.Fatal(j, err)
	}
	var n int
	if err := s.DB.QueryRowContext(ctx, `SELECT draft_only FROM cron_jobs WHERE id=?`, j.ID).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

func TestDraftOnlySaveChecks(t *testing.T) {
	c := fixedNow(2026, 11, 18, 9, 0)
	private := func(_ context.Context, t Target) bool { return t.Source == "cli" || t.ChatID == "5" }
	for _, tc := range []struct {
		name      string
		job       Job
		isPrivate func(context.Context, Target) bool
		want      error
		wantText  string
	}{
		{"local", Job{Deliver: "local"}, NeverPrivate, nil, ""},
		{"private chat", Job{Deliver: "telegram:5"}, private, nil, ""},
		{"origin private chat", Job{Origin: Origin{Source: "telegram", ChatID: "5"}}, private, nil, ""},
		{"cli origin", Job{Origin: Origin{Source: "cli"}}, private, nil, ""},
		{"group", Job{Deliver: "telegram:-100"}, private, ErrDraftDeliver, ""},
		{"origin group topic", Job{Origin: Origin{Source: "telegram", ChatID: "-100", ThreadID: "9"}}, private, ErrDraftDeliver, ""},
		{"never private", Job{Deliver: "telegram:5"}, NeverPrivate, ErrDraftDeliver, ""},
		{"no_agent", Job{Deliver: "local", NoAgent: true, Script: "x.sh", Prompt: ""}, private, nil,
			"cron: a no_agent job cannot be draft-only, because it has no tools to remove"},
	} {
		s := store(t, c)
		s.IsPrivate = tc.isPrivate
		j := tc.job
		j.Schedule, j.DraftOnly, j.Enabled = "every 2h", true, true
		if !j.NoAgent {
			j.Prompt = "p"
		}
		_, err := s.Create(ctx, j)
		switch {
		case tc.want != nil:
			if !errors.Is(err, tc.want) || err.Error() != "cron: A draft-only job delivers only to a private chat or local." {
				t.Errorf("%s: %v", tc.name, err)
			}
		case tc.wantText != "":
			if err == nil || err.Error() != tc.wantText {
				t.Errorf("%s: %v", tc.name, err)
			}
		case err != nil:
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	// An update that moves a draft-only job to a group is refused too.
	s := store(t, c)
	s.IsPrivate = private
	j, err := s.Create(ctx, Job{Schedule: "every 2h", Prompt: "p", DraftOnly: true, Deliver: "local", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	group := "telegram:-100"
	if _, err := s.Update(ctx, j.ID, JobPatch{Deliver: &group}); !errors.Is(err, ErrDraftDeliver) {
		t.Fatal(err)
	}
	// A job that is not draft-only can deliver to a group.
	if _, err := s.Create(ctx, Job{Schedule: "every 2h", Prompt: "p", Deliver: group, Enabled: true}); err != nil {
		t.Fatal(err)
	}
}

func TestDraftOnlyChangeResetsStreak(t *testing.T) {
	c := fixedNow(2026, 11, 18, 9, 0)
	s := histStore(t, c, 5)
	j, err := s.Create(ctx, Job{Schedule: "every 2h", Prompt: "p", Deliver: "local", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MarkRun(ctx, j.ID, runRec("error", "boom", c.t)); err != nil {
		t.Fatal(err)
	}
	on := true
	j, err = s.Update(ctx, j.ID, JobPatch{DraftOnly: &on})
	if err != nil || j.FailStreak != 0 {
		t.Fatal(j.FailStreak, err)
	}
}

// TestDraftOnlyUpdateChecksTargetOutsideTx runs a database query in IsPrivate, like the
// pairing check of the gateway. state.db has one connection, so the query blocks while a
// transaction holds the connection.
func TestDraftOnlyUpdateChecksTargetOutsideTx(t *testing.T) {
	c := fixedNow(2026, 11, 18, 9, 0)
	s := store(t, c)
	var qerr error
	s.IsPrivate = func(ctx context.Context, tg Target) bool {
		qctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		var one int
		if err := s.DB.QueryRowContext(qctx, `SELECT 1`).Scan(&one); err != nil {
			qerr = err
			return false
		}
		return tg.ChatID == "5"
	}
	j, err := s.Create(ctx, Job{Schedule: "every 2h", Prompt: "p", DraftOnly: true, Deliver: "telegram:5", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	next := c.t.Add(time.Minute)
	if _, err := s.Update(ctx, j.ID, JobPatch{NextRun: &next}); err != nil {
		t.Fatalf("update: %v (query in IsPrivate: %v)", err, qerr)
	}
	group := "telegram:-100"
	if _, err := s.Update(ctx, j.ID, JobPatch{Deliver: &group}); !errors.Is(err, ErrDraftDeliver) || qerr != nil {
		t.Fatalf("a move to a group: %v (query in IsPrivate: %v)", err, qerr)
	}
	if got := mustGet(t, s, j.ID); got.Deliver != "telegram:5" || !got.NextRun.Equal(next) {
		t.Fatalf("stored job: %+v", got)
	}
}

// TestDraftOnlyUpdateSeesTargetChange covers a writer that moves a draft-only job to a group
// after the draft target check of Update and before its transaction.
func TestDraftOnlyUpdateSeesTargetChange(t *testing.T) {
	c := fixedNow(2026, 11, 18, 9, 0)
	s := store(t, c)
	moved := false
	var id string
	s.IsPrivate = func(ctx context.Context, tg Target) bool {
		if id != "" && !moved {
			moved = true
			if _, err := s.DB.ExecContext(ctx, `UPDATE cron_jobs SET deliver='telegram:-100' WHERE id=?`, id); err != nil {
				t.Error(err)
			}
		}
		return tg.ChatID == "5"
	}
	j, err := s.Create(ctx, Job{Schedule: "every 2h", Prompt: "p", DraftOnly: true, Deliver: "telegram:5", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	id = j.ID
	name := "renamed"
	if _, err := s.Update(ctx, j.ID, JobPatch{Name: &name}); !errors.Is(err, ErrDraftDeliver) {
		t.Fatalf("the update must check the new target: %v", err)
	}
	if got := mustGet(t, s, j.ID); got.Name == name {
		t.Fatalf("stored job: %+v", got)
	}
}

// setCols runs one UPDATE of cron_jobs for the job id, so a test can start from any state.
func setCols(t *testing.T, s *Store, id, set string, args ...any) {
	t.Helper()
	if _, err := s.DB.ExecContext(ctx, `UPDATE cron_jobs SET `+set+` WHERE id=?`, append(args, id)...); err != nil {
		t.Fatal(err)
	}
}

// baselineIsNull reports whether watch_hash and watch_output of the job id are both NULL.
func baselineIsNull(t *testing.T, s *Store, id string) bool {
	t.Helper()
	var hash, out sql.NullString
	if err := s.DB.QueryRowContext(ctx, `SELECT watch_hash, watch_output FROM cron_jobs WHERE id=?`, id).
		Scan(&hash, &out); err != nil {
		t.Fatal(err)
	}
	return !hash.Valid && !out.Valid
}

// The new columns go through the insert, the scan, and the full-row write. Create keeps the
// settings and clears the run state.
func TestAttentionFieldsRoundTrip(t *testing.T) {
	s := store(t, fixedNow(2026, 11, 19, 9, 0))
	j, err := s.Create(ctx, Job{Name: "w", Schedule: "every 1h", Prompt: "p", Script: "check.sh",
		Watch: true, Continuity: true, Effort: "high", Enabled: true,
		LastError: "x", LastErrorKey: "k", PauseReason: PauseFailures, WatchHash: "h", WatchOutput: "o"})
	if err != nil {
		t.Fatal(err)
	}
	if !j.Watch || !j.Continuity || j.Effort != "high" || j.LastError != "" || j.LastErrorKey != "" ||
		j.PauseReason != "" || j.WatchHash != "" || j.WatchOutput != "" {
		t.Fatalf("%+v", j)
	}
	if !baselineIsNull(t, s, j.ID) {
		t.Fatal("a job with no baseline must have NULL in watch_hash and watch_output")
	}
	setCols(t, s, j.ID, `last_error=?, last_error_key=?, pause_reason=?, watch_hash=?, watch_output=?`,
		"⚠ boom", "http 503", PauseSchedule, "abc123", "line 1\nline 2")
	name := "renamed"
	if _, err := s.Update(ctx, j.ID, JobPatch{Name: &name}); err != nil {
		t.Fatal(err)
	}
	l, err := s.List(ctx)
	if err != nil || len(l) != 1 {
		t.Fatal(l, err)
	}
	got := l[0]
	if got.Name != "renamed" || !got.Watch || !got.Continuity || got.Effort != "high" || got.LastError != "⚠ boom" ||
		got.LastErrorKey != "http 503" || got.PauseReason != PauseSchedule || got.WatchHash != "abc123" ||
		got.WatchOutput != "line 1\nline 2" {
		t.Fatalf("a rename keeps each field: %+v", got)
	}
}

func TestValidateWatchAndEffort(t *testing.T) {
	s := store(t, fixedNow(2026, 11, 19, 9, 0))
	for _, c := range []struct {
		job  Job
		want string
	}{
		{Job{Schedule: "every 1h", Prompt: "p", Watch: true}, "cron: watch needs a script"},
		{Job{Schedule: "every 1h", NoAgent: true, Script: "a.sh", Watch: true}, "cron: watch cannot be used with no_agent"},
		{Job{Schedule: "2026-11-20T09:00", Prompt: "p", Script: "a.sh", Watch: true}, "cron: watch needs a recurring schedule"},
		{Job{Schedule: "every 1h", Prompt: "p", Effort: "huge"},
			`cron: effort "huge" is not valid. Use one of: none, minimal, low, medium, high, xhigh, max`},
	} {
		if _, err := s.Create(ctx, c.job); err == nil || err.Error() != c.want {
			t.Errorf("%+v: got %v, want %q", c.job, err, c.want)
		}
	}
	for _, good := range []Job{
		{Schedule: "every 1h", Prompt: "p", Script: "a.sh", Watch: true},
		{Schedule: "0 9 * * *", Prompt: "p", Script: "a.sh", Watch: true},
		{Schedule: "every 1h", Prompt: "p", Script: "a.sh", Watch: true, DraftOnly: true, Deliver: "local"},
		{Schedule: "every 1h", Prompt: "p", Effort: ""},
	} {
		if _, err := s.Create(ctx, good); err != nil {
			t.Errorf("%+v: %v", good, err)
		}
	}
	for _, level := range []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"} {
		if _, err := s.Create(ctx, Job{Schedule: "every 1h", Prompt: "p", Effort: level}); err != nil {
			t.Errorf("effort %q: %v", level, err)
		}
	}
	// An update checks the patched job.
	j, _ := s.Create(ctx, Job{Schedule: "every 1h", Prompt: "p", Script: "a.sh", Watch: true, Enabled: true})
	once := "2026-11-20T09:00"
	if _, err := s.Update(ctx, j.ID, JobPatch{Schedule: &once}); err == nil || err.Error() != "cron: watch needs a recurring schedule" {
		t.Fatal(err)
	}
	empty := ""
	if _, err := s.Update(ctx, j.ID, JobPatch{Script: &empty}); err == nil || err.Error() != "cron: watch needs a script" {
		t.Fatal(err)
	}
}

func TestUpdateAttentionFields(t *testing.T) {
	s := store(t, fixedNow(2026, 11, 19, 9, 0))
	j, _ := s.Create(ctx, Job{Schedule: "every 1h", Prompt: "p", Script: "a.sh", Enabled: true})
	on, off, high, empty, bad := true, false, "high", "", "huge"
	got, err := s.Update(ctx, j.ID, JobPatch{Watch: &on, Continuity: &on, Effort: &high})
	if err != nil || !got.Watch || !got.Continuity || got.Effort != "high" {
		t.Fatalf("%+v %v", got, err)
	}
	got, err = s.Update(ctx, j.ID, JobPatch{Watch: &off, Continuity: &off, Effort: &empty})
	if err != nil || got.Watch || got.Continuity || got.Effort != "" {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := s.Update(ctx, j.ID, JobPatch{Effort: &bad}); err == nil {
		t.Fatal("a bad effort must fail")
	}
}

// A task edit and a resume clear last_error and last_error_key. A rename and a new target keep them.
func TestEditAndResumeClearLastError(t *testing.T) {
	s := store(t, fixedNow(2026, 11, 19, 9, 0))
	j, _ := s.Create(ctx, Job{Name: "a", Schedule: "every 1h", Prompt: "x", Enabled: true})
	str := func(v string) *string { return &v }
	for _, c := range []struct {
		name    string
		patch   JobPatch
		cleared bool
	}{
		{"rename", JobPatch{Name: str("b")}, false},
		{"deliver", JobPatch{Deliver: str("local")}, false},
		{"prompt", JobPatch{Prompt: str("y")}, true},
		{"effort", JobPatch{Effort: str("low")}, true},
	} {
		setCols(t, s, j.ID, `last_error='⚠ boom', last_error_key='http 503'`)
		got, err := s.Update(ctx, j.ID, c.patch)
		if err != nil || (got.LastError == "") != c.cleared || (got.LastErrorKey == "") != c.cleared {
			t.Errorf("%s: %q %q %v, cleared must be %v", c.name, got.LastError, got.LastErrorKey, err, c.cleared)
		}
	}
	on := true
	for name, resume := range map[string]func() error{
		"SetEnabled": func() error { return s.SetEnabled(ctx, j.ID, true) },
		"Update":     func() error { _, err := s.Update(ctx, j.ID, JobPatch{Enabled: &on}); return err },
	} {
		setCols(t, s, j.ID, `enabled=0, last_error='⚠ boom', last_error_key='http 503', pause_reason='failures'`)
		if err := resume(); err != nil {
			t.Fatal(name, err)
		}
		if got, _ := s.Get(ctx, j.ID); !got.Enabled || got.LastError != "" || got.LastErrorKey != "" || got.PauseReason != "" {
			t.Errorf("%s: a resume clears the error and the pause reason: %+v", name, got)
		}
	}
}

// An owner pause and a task edit clear pause_reason. A rename keeps it.
func TestPauseReasonResets(t *testing.T) {
	s := store(t, fixedNow(2026, 11, 19, 9, 0))
	j, _ := s.Create(ctx, Job{Name: "a", Schedule: "every 1h", Prompt: "x", Enabled: true})
	setCols(t, s, j.ID, `enabled=0, pause_reason='failures'`)
	if err := s.SetEnabled(ctx, j.ID, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, j.ID); got.PauseReason != "" {
		t.Fatalf("an owner pause clears the reason: %+v", got)
	}
	name, prompt, off := "b", "y", false
	setCols(t, s, j.ID, `pause_reason='schedule'`)
	if got, err := s.Update(ctx, j.ID, JobPatch{Name: &name}); err != nil || got.PauseReason != PauseSchedule {
		t.Fatalf("a rename keeps the reason: %+v %v", got, err)
	}
	if got, err := s.Update(ctx, j.ID, JobPatch{Enabled: &off}); err != nil || got.PauseReason != "" {
		t.Fatalf("an owner pause through Update clears the reason: %+v %v", got, err)
	}
	setCols(t, s, j.ID, `pause_reason='failures'`)
	if got, err := s.Update(ctx, j.ID, JobPatch{Prompt: &prompt}); err != nil || got.PauseReason != "" {
		t.Fatalf("a task edit clears the reason: %+v %v", got, err)
	}
}

// An edit of script, workdir, watch, or no_agent sets the baseline to NULL. Other edits keep it.
func TestWatchBaselineClearedByEdit(t *testing.T) {
	dir := t.TempDir()
	str := func(v string) *string { return &v }
	on, off := true, false
	watchJob := Job{Name: "w", Schedule: "every 1h", Prompt: "p", Script: "a.sh", Watch: true, Enabled: true}
	plainJob := Job{Name: "p", Schedule: "every 1h", Prompt: "p", Script: "a.sh", Enabled: true}
	for _, c := range []struct {
		name    string
		base    Job
		patch   JobPatch
		cleared bool
	}{
		{"script", watchJob, JobPatch{Script: str("b.sh")}, true},
		{"workdir", watchJob, JobPatch{Workdir: str(dir)}, true},
		{"watch off", watchJob, JobPatch{Watch: &off}, true},
		{"no_agent", plainJob, JobPatch{NoAgent: &on}, true},
		{"prompt", watchJob, JobPatch{Prompt: str("q")}, false},
		{"rename", watchJob, JobPatch{Name: str("w2")}, false},
		{"same script", watchJob, JobPatch{Script: str("a.sh")}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := store(t, fixedNow(2026, 11, 19, 9, 0))
			j, err := s.Create(ctx, c.base)
			if err != nil {
				t.Fatal(err)
			}
			setCols(t, s, j.ID, `watch_hash='abc', watch_output='old'`)
			got, err := s.Update(ctx, j.ID, c.patch)
			if err != nil {
				t.Fatal(err)
			}
			if c.cleared != (got.WatchHash == "" && got.WatchOutput == "") || c.cleared != baselineIsNull(t, s, j.ID) {
				t.Fatalf("cleared must be %v: %q %q", c.cleared, got.WatchHash, got.WatchOutput)
			}
		})
	}
}

// A run that skipped the model moves last_run and next_run only. It writes no cron_runs row,
// and it keeps the failure state, the last status, the last output, and the repeat count.
func TestMarkRunSkippedKeepsFailureState(t *testing.T) {
	c := fixedNow(2026, 11, 19, 9, 0)
	s := histStore(t, c, 50)
	j, _ := s.Create(ctx, Job{Name: "w", Schedule: "every 1h", Prompt: "p", Script: "a.sh", Watch: true,
		RepeatLeft: 5, Enabled: true})
	setCols(t, s, j.ID, `fail_streak=3, last_error='⚠ boom', last_error_key='http 503', last_status='error',
		last_output='old text'`)
	c.t = j.NextRun
	r := runRec("ok", "", c.t)
	r.Skipped, r.Delivery = true, DeliveryNone
	if err := s.MarkRun(ctx, j.ID, r); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, j.ID)
	if !got.LastRun.Equal(c.t) || !got.NextRun.Equal(c.t.Add(time.Hour)) || got.FailStreak != 3 ||
		got.LastError != "⚠ boom" || got.LastErrorKey != "http 503" || got.LastStatus != "error" ||
		got.LastOutput != "old text" || got.RepeatLeft != 5 || !got.Enabled {
		t.Fatalf("%+v", got)
	}
	if rows := storedRuns(t, s, j.ID); len(rows) != 0 {
		t.Fatal("a skipped run writes no cron_runs row:", rows)
	}
}

// An alert that went out sets last_error (redacted) and last_error_key. An error with no alert
// and a stopped run keep them. An ok run clears them.
func TestMarkRunErrorColumns(t *testing.T) {
	c := fixedNow(2026, 11, 19, 9, 0)
	s := histStore(t, c, 50)
	s.Redact = func(x string) string { return strings.ReplaceAll(x, "sk-secret", "[REDACTED]") }
	j, _ := s.Create(ctx, Job{Name: "a", Schedule: "every 1h", Prompt: "x", Enabled: true})
	mark := func(r RunRecord) Job {
		t.Helper()
		if err := s.MarkRun(ctx, j.ID, r); err != nil {
			t.Fatal(err)
		}
		got, _ := s.Get(ctx, j.ID)
		return got
	}
	c.t = c.t.Add(time.Hour)
	r := runRec("error", "⚠ Cron job a failed: key sk-secret", c.t)
	r.ErrKey, r.AlertSent = "http 401", true
	if got := mark(r); got.LastError != "⚠ Cron job a failed: key [REDACTED]" || got.LastErrorKey != "http 401" {
		t.Fatalf("an alert that went out sets the columns: %q %q", got.LastError, got.LastErrorKey)
	}
	c.t = c.t.Add(time.Hour)
	r = runRec("error", "⚠ Cron job a failed: connection", c.t)
	r.ErrKey, r.Delivery, r.LastStatus = "connection", DeliveryFailed, "delivery_failed"
	if got := mark(r); got.LastError != "⚠ Cron job a failed: key [REDACTED]" || got.LastErrorKey != "http 401" ||
		got.FailStreak != 2 {
		t.Fatalf("an alert that did not go out keeps the columns: %+v", got)
	}
	c.t = c.t.Add(time.Hour)
	if err := s.MarkStopped(ctx, j.ID, stopRec("", c.t)); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, j.ID); got.LastErrorKey != "http 401" {
		t.Fatalf("a stopped run keeps the columns: %+v", got)
	}
	c.t = c.t.Add(time.Hour)
	if got := mark(runRec("ok", "all good", c.t)); got.LastError != "" || got.LastErrorKey != "" || got.FailStreak != 0 {
		t.Fatalf("an ok run clears the columns: %+v", got)
	}
}

// A streak pause sets pause_reason 'failures', and a bad stored schedule sets 'schedule'. A
// failed run with no pause and a job that ended keep an empty value.
func TestMarkRunPauseReason(t *testing.T) {
	c := fixedNow(2026, 11, 19, 9, 0)
	s := histStore(t, c, 50)
	j, _ := s.Create(ctx, Job{Name: "a", Schedule: "every 1h", Prompt: "x", Enabled: true})
	c.t = j.NextRun
	r := runRec("error", "⚠ Cron job a failed: boom", c.t)
	r.ErrKey, r.AlertSent = "http 503", true
	if err := s.MarkRun(ctx, j.ID, r); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, j.ID); got.PauseReason != "" || !got.Enabled {
		t.Fatalf("a failed run with no pause keeps '': %+v", got)
	}
	c.t = c.t.Add(time.Hour)
	r = runRec("error", "⚠ Cron job a failed: boom\n\n⏸ The job a ("+j.ID+
		") is paused: it failed 10 runs in a row. Fix the cause. Then ask me to resume the job.", c.t)
	r.Pause, r.Streak, r.ErrKey, r.AlertSent = true, 10, "http 503", true
	if err := s.MarkRun(ctx, j.ID, r); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, j.ID); got.PauseReason != PauseFailures || got.Enabled {
		t.Fatalf("a streak pause sets failures: %+v", got)
	}

	bad, _ := s.Create(ctx, Job{Name: "b", Schedule: "every 1h", Prompt: "x", Enabled: true})
	setCols(t, s, bad.ID, `schedule='sometimes'`)
	if err := s.MarkRun(ctx, bad.ID, runRec("ok", "run text", c.t)); !errors.Is(err, errBadSchedule) {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, bad.ID); got.PauseReason != PauseSchedule || got.Enabled {
		t.Fatalf("a bad schedule sets schedule: %+v", got)
	}

	once, _ := s.Create(ctx, Job{Name: "c", Schedule: "every 1h", Prompt: "x", RepeatLeft: 1, Enabled: true})
	if err := s.MarkRun(ctx, once.ID, runRec("error", "⚠ boom", c.t)); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, once.ID); got.PauseReason != "" || got.Enabled {
		t.Fatalf("a job that ended is not a pause: %+v", got)
	}
}

// Manual changes nothing for a job without watch: the run counts and writes its row.
func TestMarkRunManualPlainJob(t *testing.T) {
	c := fixedNow(2026, 11, 19, 9, 0)
	s := histStore(t, c, 50)
	j, _ := s.Create(ctx, Job{Name: "a", Schedule: "every 1h", Prompt: "x", RepeatLeft: 3, Enabled: true})
	r := runRec("ok", "done", c.t)
	r.Manual = true
	if err := s.MarkRun(ctx, j.ID, r); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, j.ID); got.RepeatLeft != 2 || len(storedRuns(t, s, j.ID)) != 1 {
		t.Fatalf("%+v", got)
	}
}

// watchRec is the record of a run of the watch job j that woke the model, ended ok, and was
// sent. The run read hash and output from the script of j.
func watchRec(j Job, at time.Time, hash, output string) RunRecord {
	r := runRec("ok", "answer", at)
	r.WatchHash, r.WatchOutput, r.RunScript, r.RunWorkdir = hash, output, j.Script, j.Workdir
	return r
}

// newWatchJob creates a watch job on check.sh with repeat count repeat.
func newWatchJob(t *testing.T, s *Store, repeat int) Job {
	t.Helper()
	j, err := s.Create(ctx, Job{Name: "w", Schedule: "every 1h", Prompt: "p", Script: "check.sh", Watch: true,
		RepeatLeft: repeat, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	return j
}

// A model run saves the new baseline only when it ended ok and was delivered, and it is not a
// manual run.
func TestWatchBaselineSaved(t *testing.T) {
	for _, c := range []struct {
		name  string
		mut   func(*RunRecord)
		saved bool
	}{
		{"sent", func(*RunRecord) {}, true},
		{"local", func(r *RunRecord) { r.Delivery = DeliveryLocal }, true},
		{"silent", func(r *RunRecord) { r.Delivery = DeliverySilent }, true},
		{"failed delivery", func(r *RunRecord) { r.Delivery, r.LastStatus = DeliveryFailed, "delivery_failed" }, false},
		{"held", func(r *RunRecord) { r.Delivery = DeliveryHeld }, false},
		{"failed turn", func(r *RunRecord) { r.Status, r.LastStatus = "error", "error" }, false},
		{"manual", func(r *RunRecord) { r.Manual = true }, false},
		{"no hash", func(r *RunRecord) { r.WatchHash, r.WatchOutput = "", "" }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			cl := fixedNow(2026, 11, 19, 9, 0)
			s := histStore(t, cl, 50)
			j := newWatchJob(t, s, 0)
			setCols(t, s, j.ID, `watch_hash='old', watch_output='old text'`)
			cl.t = j.NextRun
			r := watchRec(j, cl.t, "new", "new text")
			c.mut(&r)
			if err := s.MarkRun(ctx, j.ID, r); err != nil {
				t.Fatal(err)
			}
			got, _ := s.Get(ctx, j.ID)
			wantHash, wantOut := "old", "old text"
			if c.saved {
				wantHash, wantOut = "new", "new text"
			}
			if got.WatchHash != wantHash || got.WatchOutput != wantOut {
				t.Fatalf("baseline %q %q, want %q %q", got.WatchHash, got.WatchOutput, wantHash, wantOut)
			}
		})
	}
}

// The owner edits the script or the workdir of a watch job during a run. The run started with
// the old values, so its output must not become the baseline.
func TestWatchBaselineSkipsAfterScriptEdit(t *testing.T) {
	dir := t.TempDir()
	str := func(v string) *string { return &v }
	for _, c := range []struct {
		name    string
		patch   JobPatch
		skipped bool
	}{
		{"script, model run", JobPatch{Script: str("b.sh")}, false},
		{"workdir, model run", JobPatch{Workdir: str(dir)}, false},
		{"script, baseline run", JobPatch{Script: str("b.sh")}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			cl := fixedNow(2026, 11, 19, 9, 0)
			s := histStore(t, cl, 50)
			j := newWatchJob(t, s, 0)
			setCols(t, s, j.ID, `watch_hash='old', watch_output='old text'`)
			cl.t = j.NextRun
			r := watchRec(j, cl.t, "new", "new text") // the run started with the old script
			if c.skipped {
				r.Skipped, r.Delivery = true, DeliveryNone
			}
			if _, err := s.Update(ctx, j.ID, c.patch); err != nil { // the edit clears the baseline
				t.Fatal(err)
			}
			if err := s.MarkRun(ctx, j.ID, r); err != nil {
				t.Fatal(err)
			}
			if got, _ := s.Get(ctx, j.ID); got.WatchHash != "" || got.WatchOutput != "" || !baselineIsNull(t, s, j.ID) {
				t.Fatalf("an edit during the run must not save the old baseline: %q %q", got.WatchHash, got.WatchOutput)
			}
		})
	}
}

// The first good output of a watch job is the baseline: a skipped run saves it when the job has
// none. A later skipped run does not change it. Neither run writes a cron_runs row.
func TestWatchFirstBaselineOnSkip(t *testing.T) {
	cl := fixedNow(2026, 11, 19, 9, 0)
	s := histStore(t, cl, 50)
	j := newWatchJob(t, s, 0)
	for i, want := range []string{"h1", "h1"} {
		cl.t = cl.t.Add(time.Hour)
		r := watchRec(j, cl.t, fmt.Sprintf("h%d", i+1), fmt.Sprintf("output %d", i+1))
		r.Skipped, r.Delivery = true, DeliveryNone
		if err := s.MarkRun(ctx, j.ID, r); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.Get(ctx, j.ID); got.WatchHash != want || got.WatchOutput != "output 1" {
			t.Fatalf("run %d: baseline %q %q", i+1, got.WatchHash, got.WatchOutput)
		}
	}
	if rows := storedRuns(t, s, j.ID); len(rows) != 0 {
		t.Fatal(rows)
	}
}

// In a watch job, repeat counts only the runs that woke the model, ended ok, and were delivered.
// A watch with repeat 1 ends after the first such run. A plain job counts each run, as before.
func TestWatchRepeatCountsModelRuns(t *testing.T) {
	cl := fixedNow(2026, 11, 19, 9, 0)
	s := histStore(t, cl, 50)
	j := newWatchJob(t, s, 1)
	cl.t = j.NextRun
	for _, c := range []struct {
		name string
		mut  func(*RunRecord)
	}{
		{"skipped", func(r *RunRecord) { r.Skipped, r.Delivery = true, DeliveryNone }},
		{"failed turn", func(r *RunRecord) { r.Status, r.LastStatus = "error", "error" }},
		{"failed delivery", func(r *RunRecord) { r.Delivery, r.LastStatus = DeliveryFailed, "delivery_failed" }},
		{"held", func(r *RunRecord) { r.Delivery = DeliveryHeld }},
		{"manual", func(r *RunRecord) { r.Manual = true }},
	} {
		r := watchRec(j, cl.t, "h", "out")
		c.mut(&r)
		if err := s.MarkRun(ctx, j.ID, r); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.Get(ctx, j.ID); got.RepeatLeft != 1 || !got.Enabled {
			t.Fatalf("%s: repeat %d, enabled %v", c.name, got.RepeatLeft, got.Enabled)
		}
		cl.t = cl.t.Add(time.Hour)
	}
	if err := s.MarkRun(ctx, j.ID, watchRec(j, cl.t, "h2", "changed")); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, j.ID); got.RepeatLeft != 0 || got.Enabled || !got.NextRun.IsZero() {
		t.Fatalf("the first delivered model run ends the wait: %+v", got)
	}

	plain, _ := s.Create(ctx, Job{Name: "p", Schedule: "every 1h", Prompt: "x", RepeatLeft: 2, Enabled: true})
	if err := s.MarkRun(ctx, plain.ID, runRec("error", "⚠ boom", cl.t)); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, plain.ID); got.RepeatLeft != 1 {
		t.Fatalf("a failed run of a plain job still counts: %+v", got)
	}
}

// The cron_runs row keeps the cost, the median, and the flag. No cost is NULL.
func TestRunCostColumns(t *testing.T) {
	cl := fixedNow(2026, 11, 19, 9, 0)
	s := histStore(t, cl, 50)
	j, _ := s.Create(ctx, Job{Name: "a", Schedule: "every 1h", Prompt: "x", Enabled: true})
	cost, median := 0.42, 0.12
	r := runRec("ok", "first", cl.t)
	r.CostUSD, r.CostMedian, r.CostFlag = &cost, &median, true
	if err := s.MarkRun(ctx, j.ID, r); err != nil {
		t.Fatal(err)
	}
	cl.t = cl.t.Add(time.Hour)
	if err := s.MarkRun(ctx, j.ID, runRec("ok", "second", cl.t)); err != nil {
		t.Fatal(err)
	}
	runs, err := s.Runs(ctx, j.ID, 10, 0) // newest first
	if err != nil || len(runs) != 2 {
		t.Fatal(runs, err)
	}
	if runs[0].CostUSD != nil || runs[0].CostMedian != nil || runs[0].CostFlag {
		t.Fatalf("a run with no cost: %+v", runs[0])
	}
	first, err := s.Run(ctx, j.ID, runs[1].ID)
	if err != nil || first.CostUSD == nil || *first.CostUSD != 0.42 || first.CostMedian == nil ||
		*first.CostMedian != 0.12 || !first.CostFlag {
		t.Fatalf("%+v %v", first, err)
	}
	var n int
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM cron_runs WHERE job_id=? AND cost_usd IS NULL
		AND cost_median IS NULL AND cost_flag=0`, j.ID).Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}

// A skipped watch run ends a chain of stops. Two stops with a skip between them are not two
// stops in a row, so a wait job with repeat 1 keeps its run.
func TestSkipBreaksStopChain(t *testing.T) {
	c := fixedNow(2026, 11, 19, 9, 0)
	s := histStore(t, c, 50)
	j := newWatchJob(t, s, 1)
	c.t = j.NextRun
	if err := s.MarkStopped(ctx, j.ID, stopRec("", c.t)); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(time.Hour)
	r := runRec("ok", "", c.t)
	r.Skipped, r.Delivery = true, DeliveryNone
	if err := s.MarkRun(ctx, j.ID, r); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(time.Hour)
	if err := s.MarkStopped(ctx, j.ID, stopRec("", c.t)); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, j.ID)
	if got.RepeatLeft != 1 || !got.Enabled {
		t.Fatalf("a skip between two stops must keep the job: %+v", got)
	}
}

func TestNewStoreRequiresIsPrivate(t *testing.T) {
	d := dbtest.Open(t)
	if _, err := NewStore(StoreDeps{DB: d}); !errors.Is(err, ErrIsPrivateRequired) {
		t.Fatal(err)
	}
	s, err := NewStore(StoreDeps{DB: d, Loc: time.UTC, RunHistory: 7, FailStreakLimit: 3, IsPrivate: NeverPrivate})
	if err != nil || s.DB != d || s.Loc != time.UTC || s.RunHistory != 7 || s.FailStreakLimit != 3 || s.IsPrivate == nil {
		t.Fatalf("%+v %v", s, err)
	}
}

// A draft-only job with an empty origin source counts as local, as today.
func TestDraftCheckMapsEmptySourceToLocal(t *testing.T) {
	s := store(t, fixedNow(2026, 12, 7, 9, 0))
	s.IsPrivate = func(_ context.Context, t Target) bool { return t.Source == "local" }
	if err := s.checkDraftTarget(context.Background(), Job{DraftOnly: true, Deliver: "origin"}); err != nil {
		t.Fatal(err)
	}
}

// The typed statuses go to the database and come back as the same strings.
func TestRunStatusRoundTrip(t *testing.T) {
	c := fixedNow(2026, 10, 28, 8, 0)
	s := store(t, c)
	j, err := s.Create(ctx, Job{Schedule: "0 1 * * *", Prompt: "x", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range []RunStatus{StatusOK, StatusError, StatusDeliveryFailed} {
		rec := runRec(StatusOK, "done", c.t)
		rec.LastStatus = st
		if err := s.MarkRun(ctx, j.ID, rec); err != nil {
			t.Fatal(err)
		}
		got, err := s.Get(ctx, j.ID)
		if err != nil || got.LastStatus != st {
			t.Fatalf("%q: got %q %v", st, got.LastStatus, err)
		}
	}
}

// The binding fields go through the insert, the scan, and the full-row write. The two origin
// fields are columns, not fields of the origin JSON.
func TestBindingFieldsRoundTrip(t *testing.T) {
	s := store(t, fixedNow(2026, 12, 9, 9, 0))
	hash1, hash2 := strings.Repeat("ab", 32), strings.Repeat("cd", 32)
	j, err := s.Create(ctx, Job{Name: "n", Schedule: "every 1h", Script: "job.sh", NoAgent: true, Enabled: true,
		ScriptSHA256: hash1, Origin: Origin{Source: "telegram", ChatID: "-100", UserID: "7", Kept: true}})
	if err != nil {
		t.Fatal(err)
	}
	if j.ScriptSHA256 != hash1 || j.Origin.UserID != "7" || !j.Origin.Kept || j.Origin.ChatID != "-100" {
		t.Fatalf("%+v", j)
	}
	var origin, user string
	var kept int
	if err := s.DB.QueryRowContext(ctx, `SELECT origin, origin_user_id, origin_kept FROM cron_jobs WHERE id=?`, j.ID).
		Scan(&origin, &user, &kept); err != nil || origin != `{"source":"telegram","chat_id":"-100"}` || user != "7" || kept != 1 {
		t.Fatalf("%q %q %d %v", origin, user, kept, err)
	}
	// An update with a hash writes it. An update with no hash keeps it.
	got, err := s.Update(ctx, j.ID, JobPatch{ScriptSHA256: &hash2})
	if err != nil || got.ScriptSHA256 != hash2 || got.Origin.UserID != "7" || !got.Origin.Kept {
		t.Fatalf("%+v %v", got, err)
	}
	name := "renamed"
	if got, err = s.Update(ctx, j.ID, JobPatch{Name: &name}); err != nil || got.ScriptSHA256 != hash2 {
		t.Fatalf("%+v %v", got, err)
	}
	l, err := s.List(ctx)
	if err != nil || len(l) != 1 || l[0].ScriptSHA256 != hash2 || l[0].Origin.UserID != "7" || !l[0].Origin.Kept {
		t.Fatalf("%+v %v", l, err)
	}
	// A job with no binding data reads the three fields as no data.
	plain, err := s.Create(ctx, Job{Name: "p", Schedule: "every 1h", Prompt: "x", Enabled: true})
	if err != nil || plain.ScriptSHA256 != "" || plain.Origin.UserID != "" || plain.Origin.Kept {
		t.Fatalf("%+v %v", plain, err)
	}
}

func TestPauseText(t *testing.T) {
	for reason, want := range map[string]string{
		PauseScript:   "Paused: its script changed after you approved it.",
		PauseOwner:    "Paused: the user who made it is no longer an owner.",
		PauseFailures: "",
		PauseSchedule: "",
		"":            "",
		"later":       "",
	} {
		if got := PauseText(reason); got != want {
			t.Errorf("%q: got %q, want %q", reason, got, want)
		}
	}
	if PauseScript != "script" || PauseOwner != "owner" {
		t.Fatal(PauseScript, PauseOwner)
	}
}

// pausedJob returns a script job that is paused with the reason, with the hash old.
func pausedJob(t *testing.T, s *Store, reason, old string) Job {
	t.Helper()
	j, err := s.Create(ctx, Job{Name: "n", Schedule: "every 1h", Script: "job.sh", NoAgent: true, Enabled: true,
		ScriptSHA256: old, Origin: Origin{Source: "telegram", ChatID: "5", UserID: "7"}})
	if err != nil {
		t.Fatal(err)
	}
	setCols(t, s, j.ID, `enabled=0, next_run=NULL, fail_streak=3, pause_reason=?, last_error=?`, reason, PauseText(reason))
	return j
}

// Only a resume clears the reasons script and owner.
func TestScriptAndOwnerReasonsStay(t *testing.T) {
	s := store(t, fixedNow(2026, 12, 9, 9, 0))
	for _, reason := range []string{PauseScript, PauseOwner} {
		j := pausedJob(t, s, reason, "")
		name, off := "renamed", false
		got, err := s.Update(ctx, j.ID, JobPatch{Name: &name, NoAgent: &off, Prompt: &name})
		if err != nil || got.PauseReason != reason || got.LastError != PauseText(reason) || got.FailStreak != 0 {
			t.Fatalf("%s: a task edit keeps the reason: %+v %v", reason, got, err)
		}
		if got, err = s.Update(ctx, j.ID, JobPatch{Enabled: &off}); err != nil || got.PauseReason != reason {
			t.Fatalf("%s: a pause through Update keeps the reason: %+v %v", reason, got, err)
		}
		if err := s.SetEnabled(ctx, j.ID, false); err != nil {
			t.Fatal(err)
		}
		if got := mustGet(t, s, j.ID); got.PauseReason != reason || got.LastError != PauseText(reason) || got.Enabled {
			t.Fatalf("%s: a pause keeps the reason: %+v", reason, got)
		}
		// Only Resume enables such a job, and a refused enable does not change the row.
		on := true
		if _, err := s.Update(ctx, j.ID, JobPatch{Enabled: &on}); err == nil {
			t.Fatalf("%s: Update with Enabled true must fail", reason)
		}
		if err := s.SetEnabled(ctx, j.ID, true); err == nil {
			t.Fatalf("%s: SetEnabled(true) must fail", reason)
		}
		if got := mustGet(t, s, j.ID); got.Enabled || got.PauseReason != reason || got.LastError != PauseText(reason) {
			t.Fatalf("%s: a refused enable changed the row: %+v", reason, got)
		}
	}
}

func TestResume(t *testing.T) {
	s := store(t, fixedNow(2026, 12, 9, 9, 0))
	s.ScriptsDir = t.TempDir()
	if err := os.WriteFile(filepath.Join(s.ScriptsDir, "job.sh"), []byte("echo new\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("echo new\n"))
	fileHash := hex.EncodeToString(sum[:])
	old, given := strings.Repeat("0", 64), strings.Repeat("ab", 32)

	// The reason script with a hash of the caller: the store writes that hash.
	j := pausedJob(t, s, PauseScript, old)
	got, err := s.Resume(ctx, j.ID, given)
	if err != nil || !got.Enabled || got.PauseReason != "" || got.LastError != "" || got.FailStreak != 0 ||
		got.NextRun.IsZero() || got.ScriptSHA256 != given || got.Origin.Kept {
		t.Fatalf("%+v %v", got, err)
	}
	// The reason script with no hash: the store computes the hash of the present file.
	j = pausedJob(t, s, PauseScript, old)
	if got, err = s.Resume(ctx, j.ID, ""); err != nil || !got.Enabled || got.PauseReason != "" || got.ScriptSHA256 != fileHash {
		t.Fatalf("%+v %v", got, err)
	}
	// The reason owner: the store sets the keep mark and keeps the hash.
	j = pausedJob(t, s, PauseOwner, old)
	if got, err = s.Resume(ctx, j.ID, given); err != nil || !got.Enabled || got.PauseReason != "" || !got.Origin.Kept ||
		got.ScriptSHA256 != old || got.Origin.UserID != "7" {
		t.Fatalf("%+v %v", got, err)
	}
	// Each other reason: the same result as SetEnabled(true).
	j = pausedJob(t, s, PauseFailures, old)
	if got, err = s.Resume(ctx, j.ID, given); err != nil || !got.Enabled || got.PauseReason != "" || got.FailStreak != 0 ||
		got.Origin.Kept || got.ScriptSHA256 != old {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestResumeErrorsKeepThePause(t *testing.T) {
	c := fixedNow(2026, 12, 9, 9, 0)
	s := store(t, c)
	s.ScriptsDir = t.TempDir() // no script file
	old := strings.Repeat("0", 64)
	j := pausedJob(t, s, PauseScript, old)
	if _, err := s.Resume(ctx, j.ID, ""); err == nil {
		t.Fatal("a script that cannot be read must stop the resume")
	}
	if got := mustGet(t, s, j.ID); got.Enabled || got.PauseReason != PauseScript || got.ScriptSHA256 != old {
		t.Fatalf("%+v", got)
	}
	if _, err := s.Resume(ctx, "nope", ""); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	// A one-shot job whose time is in the past cannot resume, and it gets no keep mark.
	once, err := s.Create(ctx, Job{Name: "o", Schedule: "2026-12-09T10:00:00", Prompt: "x", Enabled: true,
		Origin: Origin{Source: "telegram", ChatID: "5", UserID: "7"}})
	if err != nil {
		t.Fatal(err)
	}
	setCols(t, s, once.ID, `enabled=0, next_run=NULL, pause_reason=?`, PauseOwner)
	c.t = c.t.Add(2 * time.Hour)
	if _, err := s.Resume(ctx, once.ID, ""); err == nil || !strings.Contains(err.Error(), "Update the schedule first") {
		t.Fatal(err)
	}
	if got := mustGet(t, s, once.ID); got.Enabled || got.PauseReason != PauseOwner || got.Origin.Kept {
		t.Fatalf("%+v", got)
	}
}

// ResumeIfReason acts only on the pause reason that the caller saw, and it never computes a hash.
func TestResumeIfReasonNeedsTheSeenReason(t *testing.T) {
	s := store(t, fixedNow(2026, 12, 9, 9, 0))
	s.ScriptsDir = t.TempDir()
	if err := os.WriteFile(filepath.Join(s.ScriptsDir, "job.sh"), []byte("echo new\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	old, given := strings.Repeat("0", 64), strings.Repeat("ab", 32)
	for _, c := range []struct{ name, stored, seen, hash string }{
		// The caller saw no reason, and the scheduler then paused the job for its script.
		{"script after no reason", PauseScript, "", ""},
		{"script after failures", PauseScript, PauseFailures, ""},
		// The caller showed the script card, and the reason then became owner.
		{"owner after script", PauseOwner, PauseScript, given},
		{"failures after script", PauseFailures, PauseScript, given},
		// The reason script needs the hash of the caller. The store computes none.
		{"script with no hash", PauseScript, PauseScript, ""},
	} {
		j := pausedJob(t, s, c.stored, old)
		_, err := s.ResumeIfReason(ctx, j.ID, c.seen, c.hash)
		if err == nil {
			t.Fatalf("%s: the resume must fail", c.name)
		}
		if c.seen != PauseScript || c.hash != "" {
			if want := "cron: job " + j.ID + " changed while it resumed. Try again"; err.Error() != want {
				t.Errorf("%s: %q", c.name, err)
			}
		}
		if got := mustGet(t, s, j.ID); got.Enabled || got.PauseReason != c.stored || got.ScriptSHA256 != old ||
			got.Origin.Kept || got.LastError != PauseText(c.stored) {
			t.Fatalf("%s: a refused resume changed the row: %+v", c.name, got)
		}
	}
	// The reason that the caller saw: the same result as Resume.
	j := pausedJob(t, s, PauseScript, old)
	got, err := s.ResumeIfReason(ctx, j.ID, PauseScript, given)
	if err != nil || !got.Enabled || got.PauseReason != "" || got.ScriptSHA256 != given || got.Origin.Kept {
		t.Fatalf("%+v %v", got, err)
	}
	for _, reason := range []string{PauseFailures, ""} {
		j = pausedJob(t, s, reason, old)
		if got, err = s.ResumeIfReason(ctx, j.ID, reason, ""); err != nil || !got.Enabled || got.PauseReason != "" ||
			got.ScriptSHA256 != old || got.Origin.Kept {
			t.Fatalf("%q: %+v %v", reason, got, err)
		}
	}
	if _, err := s.ResumeIfReason(ctx, "nope", "", ""); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

// An update that removes the script of a job that paused for its script keeps that reason.
// Only a resume by the owner starts the job again.
func TestUpdateWithNoScriptKeepsTheScriptPause(t *testing.T) {
	s := store(t, fixedNow(2026, 12, 9, 9, 0))
	s.ScriptsDir = t.TempDir() // job.sh does not exist
	empty, off, prompt := "", false, "p"
	patch := JobPatch{Script: &empty, NoAgent: &off, Prompt: &prompt}
	j := pausedJob(t, s, PauseScript, strings.Repeat("0", 64))
	got, err := s.Update(ctx, j.ID, patch)
	if err != nil || got.Enabled || got.PauseReason != PauseScript || got.LastError != PauseText(PauseScript) || got.Script != "" {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := s.ResumeIfReason(ctx, j.ID, PauseScript, ""); err == nil {
		t.Fatal("a resume with no approved hash must fail")
	}
	if got, err = s.Resume(ctx, j.ID, ""); err != nil || !got.Enabled || got.PauseReason != "" {
		t.Fatalf("%+v %v", got, err)
	}
	// The reason owner stays: only the owner keeps such a job.
	j = pausedJob(t, s, PauseOwner, "")
	if got, err = s.Update(ctx, j.ID, patch); err != nil || got.Enabled || got.PauseReason != PauseOwner ||
		got.LastError != PauseText(PauseOwner) {
		t.Fatalf("%+v %v", got, err)
	}
}

// A row that paused for its script and has no script resumes with no hash.
func TestResumeScriptPauseWithNoScript(t *testing.T) {
	s := store(t, fixedNow(2026, 12, 9, 9, 0))
	s.ScriptsDir = t.TempDir()
	j, err := s.Create(ctx, Job{Name: "n", Schedule: "every 1h", Prompt: "p", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	setCols(t, s, j.ID, `enabled=0, next_run=NULL, pause_reason=?, last_error=?`, PauseScript, PauseText(PauseScript))
	got, err := s.Resume(ctx, j.ID, "")
	if err != nil || !got.Enabled || got.PauseReason != "" || got.ScriptSHA256 != "" {
		t.Fatalf("%+v %v", got, err)
	}
}

// CheckCreate and CheckUpdate give the error of Create and Update, and they write nothing.
func TestCheckCreateAndUpdate(t *testing.T) {
	s := store(t, fixedNow(2026, 12, 9, 9, 0))
	for _, sched := range []string{"not a schedule", "2026-12-09T08:00:00"} {
		bad := Job{Name: "n", Schedule: sched, Prompt: "p", Enabled: true}
		want, cerr := s.Create(ctx, bad)
		if err := s.CheckCreate(ctx, bad); err == nil || cerr == nil || err.Error() != cerr.Error() {
			t.Fatalf("%q: %v, Create gives %v (%+v)", sched, err, cerr, want)
		}
	}
	good := Job{Name: "n", Schedule: "every 1h", Prompt: "p", Enabled: true}
	if err := s.CheckCreate(ctx, good); err != nil {
		t.Fatal(err)
	}
	if jobs, err := s.List(ctx); err != nil || len(jobs) != 0 {
		t.Fatalf("CheckCreate must write nothing: %d %v", len(jobs), err)
	}
	j, err := s.Create(ctx, good)
	if err != nil {
		t.Fatal(err)
	}
	for _, sched := range []string{"not a schedule", "2026-12-09T08:00:00"} {
		_, uerr := s.Update(ctx, j.ID, JobPatch{Schedule: &sched})
		if err := s.CheckUpdate(ctx, j.ID, JobPatch{Schedule: &sched}); err == nil || uerr == nil || err.Error() != uerr.Error() {
			t.Fatalf("%q: %v, Update gives %v", sched, err, uerr)
		}
	}
	next := "every 2h"
	if err := s.CheckUpdate(ctx, j.ID, JobPatch{Schedule: &next}); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, s, j.ID); got.Schedule != j.Schedule {
		t.Fatalf("CheckUpdate must write nothing: %+v", got)
	}
	// An enable of a job that only Resume starts is refused, as in Update.
	setCols(t, s, j.ID, `enabled=0, pause_reason=?`, PauseScript)
	on := true
	if err := s.CheckUpdate(ctx, j.ID, JobPatch{Enabled: &on}); err == nil {
		t.Fatal("CheckUpdate must refuse the enable")
	}
	if err := s.CheckUpdate(ctx, "nope", JobPatch{Schedule: &next}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

// CheckResume gives the error of a resume that cannot work, and it writes nothing.
func TestCheckResume(t *testing.T) {
	c := fixedNow(2026, 12, 9, 9, 0)
	s := store(t, c)
	once, err := s.Create(ctx, Job{Name: "o", Schedule: "2026-12-09T10:00:00", Prompt: "x", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	setCols(t, s, once.ID, `enabled=0, next_run=NULL, pause_reason=?`, PauseScript)
	if err := s.CheckResume(ctx, once.ID); err != nil {
		t.Fatal(err)
	}
	c.t = c.t.Add(2 * time.Hour)
	if err := s.CheckResume(ctx, once.ID); err == nil || !strings.Contains(err.Error(), "Update the schedule first") {
		t.Fatal(err)
	}
	if got := mustGet(t, s, once.ID); got.Enabled || got.PauseReason != PauseScript {
		t.Fatalf("%+v", got)
	}
	if err := s.CheckResume(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestNewStoreCopiesScriptsDir(t *testing.T) {
	s, err := NewStore(StoreDeps{DB: dbtest.Open(t), IsPrivate: NeverPrivate, ScriptsDir: "/data/scripts"})
	if err != nil || s.ScriptsDir != "/data/scripts" {
		t.Fatal(s, err)
	}
}

// A run record with a pause reason pauses the job and writes the run row in one transaction.
func TestMarkRunPausesWithReason(t *testing.T) {
	c := fixedNow(2026, 12, 9, 9, 0)
	s := histStore(t, c, 50)
	for _, reason := range []string{PauseScript, PauseOwner} {
		j, err := s.Create(ctx, Job{Name: "a", Schedule: "every 1h", Prompt: "x", RepeatLeft: 3, Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		setCols(t, s, j.ID, `fail_streak=2`)
		r := runRec(StatusError, "the alert text", c.t)
		r.Delivery, r.PauseReason = DeliveryNone, reason
		if err := s.MarkRun(ctx, j.ID, r); err != nil {
			t.Fatal(err)
		}
		got := mustGet(t, s, j.ID)
		if got.Enabled || !got.NextRun.IsZero() || got.PauseReason != reason || got.LastError != PauseText(reason) ||
			got.FailStreak != 2 || got.RepeatLeft != 3 || got.LastStatus != StatusError || got.LastOutput != "the alert text" ||
			!got.LastRun.Equal(c.t) {
			t.Fatalf("%s: %+v", reason, got)
		}
		rows := storedRuns(t, s, j.ID)
		if len(rows) != 1 || rows[0].status != "error" || rows[0].delivery != DeliveryNone || rows[0].output != "the alert text" {
			t.Fatalf("%s: %+v", reason, rows)
		}
	}
}

// The first run of a job from before the hash stores its hash, in the form of the watch baseline.
func TestMarkRunStoresFirstScriptHash(t *testing.T) {
	c := fixedNow(2026, 12, 9, 9, 0)
	s := histStore(t, c, 50)
	hash1, hash2 := strings.Repeat("ab", 32), strings.Repeat("cd", 32)
	j, err := s.Create(ctx, Job{Name: "a", Schedule: "every 1h", Script: "a.sh", NoAgent: true, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	r := runRec(StatusOK, "out", c.t)
	r.RunScript, r.ScriptHash = "a.sh", hash1
	if err := s.MarkRun(ctx, j.ID, r); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, s, j.ID); got.ScriptSHA256 != hash1 {
		t.Fatalf("the first run stores the hash: %+v", got)
	}
	// A row with a hash keeps it.
	r.ScriptHash = hash2
	if err := s.MarkRun(ctx, j.ID, r); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, s, j.ID); got.ScriptSHA256 != hash1 {
		t.Fatalf("a stored hash does not change at a run: %+v", got)
	}
	// A run that ends after an update of the script does not store its hash.
	b, err := s.Create(ctx, Job{Name: "b", Schedule: "every 1h", Script: "new.sh", NoAgent: true, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	r = runRec(StatusOK, "out", c.t)
	r.RunScript, r.ScriptHash = "old.sh", hash1
	if err := s.MarkRun(ctx, b.ID, r); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, s, b.ID); got.ScriptSHA256 != "" {
		t.Fatalf("the hash of an old script must not be stored: %+v", got)
	}
	// A skipped run of a watch job stores the hash too.
	w, err := s.Create(ctx, Job{Name: "w", Schedule: "every 1h", Prompt: "p", Script: "w.sh", Watch: true, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	r = runRec(StatusOK, "", c.t)
	r.Skipped, r.Delivery, r.RunScript, r.ScriptHash = true, DeliveryNone, "w.sh", hash2
	if err := s.MarkRun(ctx, w.ID, r); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, s, w.ID); got.ScriptSHA256 != hash2 {
		t.Fatalf("a skipped run stores the hash: %+v", got)
	}
}
