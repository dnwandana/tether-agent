package cron

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

// waitRec is the record of a run that stopped at a limit.
func waitRec(at time.Time) RunRecord {
	r := runRec(StatusWaiting, "waits", at)
	r.Delivery = DeliveryNone
	return r
}

// setWait puts the job id in a wait that started at since.
func setWait(t *testing.T, s *Store, id string, since, next time.Time) {
	t.Helper()
	setCols(t, s, id, "last_status='waiting', limit_since=?, limit_tries=1, limit_used_tools=1, next_run=?",
		since.UnixMilli(), next.UnixMilli())
}

func noWait(j Job) bool {
	return j.LimitSince.IsZero() && j.LimitTries == 0 && !j.LimitUsedTools && j.LastStatus != StatusWaiting
}

// waitFixture makes a job with the schedule sched at 09:00 and puts it in a wait until 14:00.
// The clock of the store is then at 14:01.
func waitFixture(t *testing.T, sched string) (*clock, *Store, string) {
	t.Helper()
	c := fixedNow(2026, 12, 25, 9, 0)
	s := histStore(t, c, 10)
	id := mustCreate(t, s, Job{Name: "a", Schedule: sched, Prompt: "x", Enabled: true})
	setWait(t, s, id, c.t, c.t.Add(5*time.Hour))
	c.t = c.t.Add(5*time.Hour + time.Minute)
	return c, s, id
}

func TestMarkWaiting(t *testing.T) {
	c := fixedNow(2026, 12, 25, 9, 0)
	s := histStore(t, c, 10)
	id := mustCreate(t, s, Job{Name: "a", Schedule: "0 9 * * *", Prompt: "x", RepeatLeft: 3, Enabled: true})
	setCols(t, s, id, "fail_streak=2, last_error='old', last_error_key='k', watch_hash='h', watch_output='w'")
	reset := c.t.Add(5 * time.Hour)
	first, err := s.MarkWaiting(ctx, id, waitRec(c.t), WaitMark{Next: reset, Since: c.t, Reset: reset, Schedule: "0 9 * * *"})
	j := mustGet(t, s, id)
	if err != nil || !first || j.LastStatus != StatusWaiting || !j.NextRun.Equal(reset) || !j.LastRun.Equal(c.t) ||
		!j.LimitSince.Equal(c.t) || !j.LimitReset.Equal(reset) || j.LimitTries != 0 || j.LimitUsedTools || j.LastOutput != "waits" {
		t.Fatalf("%v %v %+v", first, err, j)
	}
	if j.FailStreak != 2 || j.RepeatLeft != 3 || j.LastError != "old" || j.LastErrorKey != "k" ||
		j.WatchHash != "h" || j.WatchOutput != "w" || !j.Enabled {
		t.Fatalf("the wait changes no other state: %+v", j)
	}
	// A try writes no run row and keeps the start of the wait.
	since, rec := j.LimitSince, waitRec(reset)
	rec.Output = "try"
	first, err = s.MarkWaiting(ctx, id, rec, WaitMark{Next: reset.Add(15 * time.Minute), Since: since, Tries: 1,
		UsedTools: true, Schedule: "0 9 * * *"})
	j = mustGet(t, s, id)
	if err != nil || first || !j.LimitSince.Equal(since) || !j.LimitReset.IsZero() || j.LimitTries != 1 || !j.LimitUsedTools || j.LastOutput != "waits" {
		t.Fatalf("%v %v %+v", first, err, j)
	}
	// UsedTools stays true after a try with no tool.
	if _, err := s.MarkWaiting(ctx, id, rec, WaitMark{Next: reset, Since: reset, Tries: 2, Schedule: "0 9 * * *"}); err != nil {
		t.Fatal(err)
	}
	rows := storedRuns(t, s, id)
	if j = mustGet(t, s, id); !j.LimitUsedTools || len(rows) != 1 || rows[0].status != "waiting" || rows[0].output != "waits" {
		t.Fatalf("%+v %+v", j, rows)
	}
}

func TestMarkWaitingRefused(t *testing.T) {
	c := fixedNow(2026, 12, 25, 9, 0)
	s := histStore(t, c, 10)
	id := mustCreate(t, s, Job{Name: "a", Schedule: "0 9 * * *", Prompt: "x", Enabled: true})
	before := mustGet(t, s, id)
	if _, err := s.MarkWaiting(ctx, id, waitRec(c.t), WaitMark{Next: c.t, Since: c.t, Schedule: "30m"}); !errors.Is(err, ErrNoWait) {
		t.Fatal(err)
	}
	if j := mustGet(t, s, id); !reflect.DeepEqual(j, before) || len(storedRuns(t, s, id)) != 0 {
		t.Fatalf("%+v", j)
	}
	if err := s.SetEnabled(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MarkWaiting(ctx, id, waitRec(c.t), WaitMark{Next: c.t, Since: c.t, Schedule: "0 9 * * *"}); !errors.Is(err, ErrNoWait) {
		t.Fatal(err)
	}
	if _, err := s.MarkWaiting(ctx, "none", waitRec(c.t), WaitMark{}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestMarkRunEndsTheWait(t *testing.T) {
	for name, edit := range map[string]func(*RunRecord){
		"ok":    func(*RunRecord) {},
		"error": func(r *RunRecord) { r.Status, r.LastStatus = StatusError, StatusError },
		"skip":  func(r *RunRecord) { r.Skipped = true },
		"pause": func(r *RunRecord) { r.PauseReason = PauseOwner },
	} {
		t.Run(name, func(t *testing.T) {
			c, s, id := waitFixture(t, "0 9 * * *")
			rec := runRec(StatusOK, "done", c.t)
			edit(&rec)
			if err := s.MarkRun(ctx, id, rec); err != nil {
				t.Fatal(err)
			}
			j := mustGet(t, s, id)
			if !noWait(j) || (name == "skip" && j.LastStatus != StatusNone) ||
				(name == "ok" && !j.NextRun.Equal(time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC))) {
				t.Fatalf("%+v", j)
			}
		})
	}
}

func TestMarkStoppedAndTheWait(t *testing.T) {
	c, s, id := waitFixture(t, "0 9 * * *")
	if err := s.MarkStopped(ctx, id, stopRec("stop", c.t)); err != nil {
		t.Fatal(err)
	}
	if j := mustGet(t, s, id); !noWait(j) || j.LastStatus != StatusStopped ||
		!j.NextRun.Equal(time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("%+v", j)
	}

	c, s, id = waitFixture(t, "2026-12-25T10:00")
	if err := s.MarkStopped(ctx, id, stopRec("stop", c.t)); err != nil {
		t.Fatal(err)
	}
	if j := mustGet(t, s, id); j.LimitSince.IsZero() || j.LimitTries != 1 || !j.LimitUsedTools ||
		!j.Enabled || !j.NextRun.Equal(c.t) {
		t.Fatalf("the job stays due: %+v", j)
	}
	if err := s.MarkStopped(ctx, id, stopRec("stop", c.t)); err != nil {
		t.Fatal(err)
	}
	if j := mustGet(t, s, id); !noWait(j) || j.Enabled {
		t.Fatalf("%+v", j)
	}
}

func TestPauseEndsTheWait(t *testing.T) {
	_, s, id := waitFixture(t, "0 9 * * *")
	if err := s.SetEnabled(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	if j := mustGet(t, s, id); !noWait(j) {
		t.Fatalf("%+v", j)
	}

	_, s, id = waitFixture(t, "0 9 * * *")
	off := false
	if j, err := s.Update(ctx, id, JobPatch{Enabled: &off}); err != nil || !noWait(j) {
		t.Fatalf("%v %+v", err, j)
	}
}

func TestEditEndsTheWait(t *testing.T) {
	noon, model, name := "0 12 * * *", ModelPin{Model: "m"}, "b"
	day := func(h int) time.Time { return time.Date(2026, 12, 26, h, 0, 0, 0, time.UTC) }
	for _, tc := range []struct {
		name, sched string
		patch       JobPatch
		next        time.Time // the zero time means now
	}{
		{"schedule", "0 9 * * *", JobPatch{Schedule: &noon}, day(12)},
		{"model", "0 9 * * *", JobPatch{Model: &model}, day(9)},
		{"one-shot model", "2026-12-25T10:00", JobPatch{Model: &model}, time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, s, id := waitFixture(t, tc.sched)
			want := tc.next
			if want.IsZero() {
				want = c.t
			}
			if j, err := s.Update(ctx, id, tc.patch); err != nil || !noWait(j) || !j.NextRun.Equal(want) {
				t.Fatalf("%v %+v", err, j)
			}
		})
	}

	c, s, id := waitFixture(t, "0 9 * * *")
	for _, patch := range []JobPatch{{Name: &name}, {NextRun: &c.t}} {
		if j, err := s.Update(ctx, id, patch); err != nil || !j.LimitUsedTools || j.LastStatus != StatusWaiting {
			t.Fatalf("the wait stays: %v %+v", err, j)
		}
	}
}

// A pause and a resume drop the old reset, so a recurring job runs at its next slot. A one-shot
// job keeps its next run, because a one-shot job with a past time cannot resume.
func TestResumeAfterAWaitUsesTheNextSlot(t *testing.T) {
	c := fixedNow(2026, 12, 25, 9, 0)
	s := histStore(t, c, 10)
	reset := c.t.Add(5 * 24 * time.Hour)
	for _, patch := range []bool{false, true} {
		id := mustCreate(t, s, Job{Name: "a", Schedule: "30m", Prompt: "x", Enabled: true})
		setWait(t, s, id, c.t, reset)
		for _, on := range []bool{false, true} {
			var err error
			if patch {
				_, err = s.Update(ctx, id, JobPatch{Enabled: &on})
			} else {
				err = s.SetEnabled(ctx, id, on)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		if j := mustGet(t, s, id); !noWait(j) || !j.Enabled || !j.NextRun.Equal(c.t.Add(30*time.Minute)) {
			t.Fatalf("patch %v: %+v", patch, j)
		}
	}
	id := mustCreate(t, s, Job{Name: "once", Schedule: "2026-12-25T10:00", Prompt: "x", Enabled: true})
	setWait(t, s, id, c.t, reset)
	for _, on := range []bool{false, true} {
		if err := s.SetEnabled(ctx, id, on); err != nil {
			t.Fatal(err)
		}
	}
	if j := mustGet(t, s, id); !noWait(j) || !j.NextRun.Equal(reset) {
		t.Fatalf("%+v", j)
	}
}
