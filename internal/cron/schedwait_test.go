package cron

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/provider"
)

// waitSched returns a scheduler at 2026-10-27 10:00 UTC whose turn returns *err. A nil *err answers "report".
func waitSched(t *testing.T) (*schedFixture, *clock, *error) {
	t.Helper()
	s, clk := scheduler(t)
	s.Store.RunHistory, s.LimitWaitMax = 10, 8*24*time.Hour
	var fail error
	ok := s.Runner.Turn
	s.Runner.Turn = func(ctx context.Context, ct CronTurn) (TurnOutput, error) {
		out, _ := ok(ctx, ct)
		if fail != nil {
			return TurnOutput{}, fail
		}
		return out, nil
	}
	return s, clk, &fail
}

func limitErr(reset time.Time) error {
	return &provider.ClassedError{Entry: "primary", Class: provider.ClassQuota, ResetAt: reset, Err: errors.New("quota")}
}

// endedStatuses keeps the status of each run of s.
func endedStatuses(s *schedFixture) *[]RunStatus {
	var ended []RunStatus
	s.RunEnd = func(_ string, st RunStatus) { ended = append(ended, st) }
	return &ended
}

func TestLimitWaitsAndRunsAtTheReset(t *testing.T) {
	s, clk, fail := waitSched(t)
	s.EscapeName = func(n string) string { return "<" + n + ">" }
	ended := endedStatuses(s)
	id := mustCreate(t, s.Store, Job{Name: "a", Schedule: "30m", Prompt: "x", Enabled: true})
	clk.t = clk.t.Add(31 * time.Minute) // 10:31
	reset := time.Date(2026, 10, 27, 13, 0, 0, 0, time.UTC)
	*fail = limitErr(reset)
	start := clk.t
	s.TickOnce(ctx)
	next := reset.Add(time.Minute)
	want := limitwait.CronText("<a>", limitwait.Info{Entry: "primary", ResetAt: reset, Next: next,
		End: limitwait.End(start, s.LimitWaitMax), Now: start})
	j := mustGet(t, s.Store, id)
	if j.LastStatus != StatusWaiting || !j.NextRun.Equal(next) || j.FailStreak != 0 || !j.LimitSince.Equal(start) {
		t.Fatalf("%+v", j)
	}
	if got := s.sends(); len(got) != 1 || got[0] != want || !strings.Contains(want, "waits: the quota of `primary` is used up") {
		t.Fatalf("%q, want %q", got, want)
	}
	rows := storedRuns(t, s.Store, id)
	if len(rows) != 1 || rows[0].status != "waiting" || rows[0].delivery != DeliverySent || rows[0].output != want {
		t.Fatalf("%+v", rows)
	}
	// The missed slots do not run. A try at the reset is silent and writes no row.
	clk.t = reset
	s.TickOnce(ctx)
	if n := runs(t, s, id); n != 1 {
		t.Fatal("no run before the reset:", n)
	}
	clk.t = next
	s.TickOnce(ctx)
	j = mustGet(t, s.Store, id)
	if runs(t, s, id) != 2 || len(s.sends()) != 1 || len(storedRuns(t, s.Store, id)) != 1 || j.LimitTries != 1 || !j.NextRun.After(next) {
		t.Fatalf("%+v %q", j, s.sends())
	}
	// The next run answers, and the job goes back to its schedule.
	*fail = nil
	clk.t = j.NextRun
	s.TickOnce(ctx)
	j = mustGet(t, s.Store, id)
	if got := s.sends(); len(got) != 2 || got[1] != "report" || j.LastStatus != StatusOK || !j.LimitSince.IsZero() || !j.NextRun.Equal(clk.t.Add(30*time.Minute)) {
		t.Fatalf("%+v %q", j, got)
	}
	if !reflect.DeepEqual(*ended, []RunStatus{StatusWaiting, StatusWaiting, StatusOK}) {
		t.Fatal(*ended)
	}
}

// A wait uses no repeat. The answer after the wait uses the last one.
func TestLimitOneShotAndLastRepeat(t *testing.T) {
	s, clk, fail := waitSched(t)
	once := mustCreate(t, s.Store, Job{Name: "a", Schedule: "2026-10-27T10:30", Prompt: "x", Enabled: true})
	last := mustCreate(t, s.Store, Job{Name: "b", Schedule: "30m", Prompt: "x", RepeatLeft: 1, Enabled: true})
	clk.t = clk.t.Add(31 * time.Minute)
	reset := clk.t.Add(2 * time.Hour)
	*fail = limitErr(reset)
	s.TickOnce(ctx)
	for _, id := range []string{once, last} {
		if j := mustGet(t, s.Store, id); !j.Enabled || j.RepeatLeft != 1 || j.LastStatus != StatusWaiting {
			t.Fatalf("%+v", j)
		}
	}
	*fail = nil
	clk.t = reset.Add(time.Minute)
	s.TickOnce(ctx)
	for _, id := range []string{once, last} {
		if j := mustGet(t, s.Store, id); j.Enabled || j.RepeatLeft != 0 || j.LastStatus != StatusOK || !noWait(j) {
			t.Fatalf("%+v", j)
		}
	}
}

func TestLimitTooFarIsAnError(t *testing.T) {
	s, clk, fail := waitSched(t)
	id := mustCreate(t, s.Store, Job{Name: "a", Schedule: "30m", Prompt: "x", Enabled: true})
	clk.t = clk.t.Add(31 * time.Minute)
	reset := clk.t.Add(9 * 24 * time.Hour)
	*fail = limitErr(reset)
	s.TickOnce(ctx)
	j := mustGet(t, s.Store, id)
	if j.LastStatus != StatusError || j.FailStreak != 1 || !j.LimitSince.IsZero() {
		t.Fatalf("%+v", j)
	}
	end := limitwait.EndText(limitwait.Info{Entry: "primary", ResetAt: reset, Now: clk.t})
	if got := s.sends(); len(got) != 1 || !strings.HasPrefix(got[0], "⚠ Cron job a failed: ") || !strings.Contains(got[0], end) {
		t.Fatalf("%q, want %q", got, end)
	}
}

func TestLimitWaitOff(t *testing.T) {
	s, clk, fail := waitSched(t)
	s.LimitWaitMax = 0
	s.Runner.LimitText = func(error) (string, bool) { return "LT", true }
	id := mustCreate(t, s.Store, Job{Name: "a", Schedule: "30m", Prompt: "x", Enabled: true})
	clk.t = clk.t.Add(31 * time.Minute)
	*fail = limitErr(clk.t.Add(time.Hour))
	s.TickOnce(ctx)
	if j := mustGet(t, s.Store, id); j.LastStatus != StatusError || !noWait(j) {
		t.Fatalf("%+v", j)
	}
	if got := s.sends(); len(got) != 1 || !strings.HasPrefix(got[0], "⚠ Cron job a failed: LT") {
		t.Fatalf("%q", got)
	}
}

func TestLimitJobChangedDuringRun(t *testing.T) {
	s, clk, _ := waitSched(t)
	id := mustCreate(t, s.Store, Job{Name: "a", Schedule: "30m", Prompt: "x", Enabled: true})
	clk.t = clk.t.Add(31 * time.Minute)
	s.Runner.Turn = func(ctx context.Context, _ CronTurn) (TurnOutput, error) {
		sched := "45m"
		if _, err := s.Store.Update(ctx, id, JobPatch{Schedule: &sched}); err != nil {
			t.Error(err)
		}
		return TurnOutput{}, limitErr(clk.t.Add(time.Hour))
	}
	s.TickOnce(ctx)
	j := mustGet(t, s.Store, id)
	if j.LastStatus != StatusError || !noWait(j) || !j.NextRun.Equal(clk.t.Add(45*time.Minute)) {
		t.Fatalf("%+v", j)
	}
}

func TestLimitFailedSendKeepsTheWait(t *testing.T) {
	s, clk, fail := waitSched(t)
	s.sendErr = errors.New("telegram down")
	id := mustCreate(t, s.Store, Job{Name: "a", Schedule: "30m", Prompt: "x", Enabled: true})
	clk.t = clk.t.Add(31 * time.Minute)
	*fail = limitErr(clk.t.Add(time.Hour))
	s.TickOnce(ctx)
	rows := storedRuns(t, s.Store, id)
	if j := mustGet(t, s.Store, id); j.LastStatus != StatusWaiting || len(rows) != 1 || rows[0].delivery != DeliveryFailed {
		t.Fatalf("%+v %+v", j, rows)
	}
}

func TestLimitLocalAndDraftOnly(t *testing.T) {
	t.Run("local", func(t *testing.T) {
		s, clk, fail := waitSched(t)
		id := mustCreate(t, s.Store, Job{Name: "a", Schedule: "30m", Prompt: "x", Deliver: "local", Enabled: true})
		clk.t = clk.t.Add(31 * time.Minute)
		*fail = limitErr(clk.t.Add(time.Hour))
		s.TickOnce(ctx)
		rows := storedRuns(t, s.Store, id)
		if j := mustGet(t, s.Store, id); j.LastStatus != StatusWaiting || len(s.sends()) != 0 ||
			len(rows) != 1 || rows[0].delivery != DeliveryLocal {
			t.Fatalf("%+v %q %+v", j, s.sends(), rows)
		}
	})
	t.Run("draft only", func(t *testing.T) {
		s, clk, fail := waitSched(t)
		s.Deliver.IsPrivate = func(_ context.Context, to Target) bool { return to.ChatID != "-100" }
		s.Deliver.OwnerHome = func(context.Context) (Target, bool) { return Target{Source: "telegram", ChatID: "7"}, true }
		var chats []string
		s.Deliver.Send = func(_ context.Context, to Target, _ string, _ []string, _ bool) error {
			chats = append(chats, to.ChatID)
			return nil
		}
		id := mustCreate(t, s.Store, Job{Name: "a", Schedule: "30m", Prompt: "x", Enabled: true})
		setCols(t, s.Store, id, "draft_only=1, deliver='telegram:-100'")
		clk.t = clk.t.Add(31 * time.Minute)
		*fail = limitErr(clk.t.Add(time.Hour))
		s.TickOnce(ctx)
		if j := mustGet(t, s.Store, id); j.LastStatus != StatusWaiting || !reflect.DeepEqual(chats, []string{"7"}) {
			t.Fatalf("%+v %q", j, chats)
		}
	})
}

func TestLimitWatchSkipEndsTheWait(t *testing.T) {
	s, clk, fail := waitSched(t)
	ended := endedStatuses(s)
	data := filepath.Join(t.TempDir(), "data")
	setData := func(v string) {
		t.Helper()
		if err := os.WriteFile(data, []byte(v+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The script stays the same, so its stored hash stays valid. Only its data changes.
	writeScript(t, s, "w.sh", fmt.Sprintf("cat %q\n", data))
	setData("v1")
	id := mustCreate(t, s.Store, Job{Name: "a", Schedule: "30m", Prompt: "x", Script: "w.sh", Watch: true, Enabled: true})
	clk.t = clk.t.Add(31 * time.Minute)
	s.TickOnce(ctx) // the baseline
	setData("v2")
	clk.t = clk.t.Add(31 * time.Minute)
	*fail = limitErr(clk.t.Add(time.Hour))
	s.TickOnce(ctx)
	j := mustGet(t, s.Store, id)
	if j.LastStatus != StatusWaiting || len(s.sends()) != 1 {
		t.Fatalf("%+v %q", j, s.sends())
	}
	setData("v1")
	clk.t = j.NextRun
	s.TickOnce(ctx)
	if j = mustGet(t, s.Store, id); !noWait(j) || len(s.sends()) != 1 || runs(t, s, id) != 1 ||
		len(*ended) != 3 || (*ended)[2] != StatusNone {
		t.Fatalf("%+v %q %q", j, s.sends(), *ended)
	}
}

func TestLimitStoppedRun(t *testing.T) {
	for name, tc := range map[string]struct {
		schedule string
		keeps    bool
	}{
		"one-shot":  {"2026-10-27T10:30", true},
		"recurring": {"30m", false},
	} {
		t.Run(name, func(t *testing.T) {
			s, clk, fail := waitSched(t)
			id := mustCreate(t, s.Store, Job{Name: "a", Schedule: tc.schedule, Prompt: "x", Enabled: true})
			clk.t = clk.t.Add(31 * time.Minute)
			*fail = limitErr(clk.t.Add(time.Hour))
			s.TickOnce(ctx)
			since := mustGet(t, s.Store, id).LimitSince
			clk.t = mustGet(t, s.Store, id).NextRun
			shutdownRun(t, s)
			j := mustGet(t, s.Store, id)
			if j.LastStatus != StatusStopped || (tc.keeps && !j.LimitSince.Equal(since)) || (!tc.keeps && !noWait(j)) {
				t.Fatalf("%+v", j)
			}
		})
	}
}

func TestMissedWaitingJob(t *testing.T) {
	for name, tc := range map[string]struct {
		late time.Duration
		runs int
	}{
		"23 h": {23 * time.Hour, 1},
		"25 h": {25 * time.Hour, 0},
	} {
		t.Run(name, func(t *testing.T) {
			s, clk, _ := waitSched(t)
			id := mustCreate(t, s.Store, Job{Name: "a", Schedule: "0 1 * * *", Prompt: "x", Enabled: true})
			since := clk.t
			clk.t = time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
			setWait(t, s.Store, id, since, clk.t.Add(-tc.late))
			startOnce(t, s.Scheduler)
			j := mustGet(t, s.Store, id)
			if runs(t, s, id) != tc.runs || !noWait(j) || !j.NextRun.Equal(time.Date(2026, 10, 30, 1, 0, 0, 0, time.UTC)) {
				t.Fatalf("%d %+v", runs(t, s, id), j)
			}
		})
	}
}

func TestDropWaits(t *testing.T) {
	s, clk, _ := waitSched(t)
	daily := mustCreate(t, s.Store, Job{Name: "a", Schedule: "0 1 * * *", Prompt: "x", Enabled: true})
	once := mustCreate(t, s.Store, Job{Name: "b", Schedule: "2026-10-27T10:30", Prompt: "x", Enabled: true})
	other := mustCreate(t, s.Store, Job{Name: "c", Schedule: "0 1 * * *", Prompt: "x", Enabled: true})
	setCols(t, s.Store, other, "last_status='ok'")
	since := clk.t
	clk.t = clk.t.Add(2 * time.Hour)
	for _, id := range []string{daily, once} {
		setWait(t, s.Store, id, since, clk.t.Add(time.Hour))
	}
	before := mustGet(t, s.Store, other)
	if err := s.Store.DropWaits(ctx); err != nil {
		t.Fatal(err)
	}
	if j := mustGet(t, s.Store, daily); !noWait(j) || !j.NextRun.Equal(time.Date(2026, 10, 28, 1, 0, 0, 0, time.UTC)) {
		t.Fatalf("%+v", j)
	}
	if j := mustGet(t, s.Store, once); !noWait(j) || !j.NextRun.Equal(clk.t) {
		t.Fatalf("%+v", j)
	}
	if j := mustGet(t, s.Store, other); !reflect.DeepEqual(j, before) {
		t.Fatalf("%+v", j)
	}
}

// After a known reset of some days, an error with no reset time gets its own 24 hours.
func TestLimitUnknownResetAfterALongKnownOne(t *testing.T) {
	s, clk, fail := waitSched(t)
	id := mustCreate(t, s.Store, Job{Name: "a", Schedule: "2026-10-27T10:30", Prompt: "x", Enabled: true})
	clk.t = clk.t.Add(31 * time.Minute)
	reset := clk.t.Add(5 * 24 * time.Hour)
	*fail = limitErr(reset)
	s.TickOnce(ctx)
	clk.t = reset.Add(time.Minute)
	*fail = limitErr(time.Time{})
	s.TickOnce(ctx)
	j := mustGet(t, s.Store, id)
	if j.LastStatus != StatusWaiting || !j.Enabled || !j.NextRun.After(clk.t) || !j.LimitSince.Equal(reset) {
		t.Fatalf("the job must wait again: %+v", j)
	}
	for range 40 {
		if j = mustGet(t, s.Store, id); j.LastStatus != StatusWaiting {
			break
		}
		clk.t = j.NextRun
		s.TickOnce(ctx)
	}
	if d := clk.t.Sub(reset); j.LastStatus == StatusWaiting || d < 22*time.Hour || d > 25*time.Hour {
		t.Fatalf("the tries must end about 24 hours after the reset: %v %+v", d, j)
	}
}

// The end text of a limit wait is a text of Tether Agent, so a group gets it and not the
// short alert of the run.
func TestLimitEndTextInAGroup(t *testing.T) {
	s, clk, fail := waitSched(t)
	s.Deliver.IsPrivate = NeverPrivate
	mustCreate(t, s.Store, Job{Name: "a", Schedule: "30m", Prompt: "x", Enabled: true})
	clk.t = clk.t.Add(31 * time.Minute)
	reset := clk.t.Add(9 * 24 * time.Hour)
	*fail = limitErr(reset)
	s.TickOnce(ctx)
	want := "⚠ Cron job a failed: " + limitwait.EndText(limitwait.Info{Entry: "primary", ResetAt: reset, Now: clk.t}) + "\n\n" + firstAlertLine
	if got := s.sends(); len(got) != 1 || got[0] != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
