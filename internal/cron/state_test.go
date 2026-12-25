package cron

import (
	"testing"
	"time"
)

func TestStateOf(t *testing.T) {
	for _, c := range []struct {
		j    Job
		want JobState
	}{
		{Job{Enabled: false, RepeatLeft: 0}, StateDone},
		{Job{Enabled: false, RepeatLeft: -1}, StatePaused},
		{Job{Enabled: true, RepeatLeft: -1, FailStreak: 2}, StateFailing},
		{Job{Enabled: true, RepeatLeft: -1, Watch: true}, StateWatch},
		{Job{Enabled: true, RepeatLeft: -1, LastStatus: "ok"}, StateOK},
		{Job{Enabled: true, RepeatLeft: -1}, StatePending},
		{Job{Enabled: true, RepeatLeft: -1, LastStatus: StatusWaiting}, StateWaiting},
		{Job{Enabled: true, RepeatLeft: -1, FailStreak: 2, LastStatus: StatusWaiting}, StateWaiting},
		{Job{Enabled: true, RepeatLeft: -1, Watch: true, LastStatus: StatusWaiting}, StateWaiting},
		{Job{Enabled: false, RepeatLeft: 0, LastStatus: StatusWaiting}, StateDone},
		{Job{Enabled: false, RepeatLeft: -1, LastStatus: StatusWaiting}, StatePaused},
	} {
		if got := StateOf(c.j); got != c.want {
			t.Errorf("%+v: got %q, want %q", c.j, got, c.want)
		}
	}
	for s, want := range map[JobState]string{StateDone: "done", StatePaused: "paused", StateFailing: "failing",
		StateWatch: "watch", StateOK: "ok", StatePending: "pending",
		StateWaiting: "waiting"} {
		if string(s) != want {
			t.Errorf("%q != %q", s, want)
		}
	}
	for s, want := range map[RunStatus]string{StatusNone: "", StatusOK: "ok", StatusError: "error",
		StatusDeliveryFailed: "delivery_failed", StatusWaiting: "waiting"} {
		if string(s) != want {
			t.Errorf("%q != %q", s, want)
		}
	}
}

func TestClearLimit(t *testing.T) {
	at := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	for status, want := range map[RunStatus]RunStatus{
		StatusWaiting: StatusNone, StatusStopped: StatusStopped, StatusOK: StatusOK, StatusNone: StatusNone,
	} {
		j := Job{LastStatus: status, NextRun: at, FailStreak: 2, LimitSince: at, LimitTries: 3, LimitUsedTools: true}
		clearLimit(&j)
		if !j.LimitSince.IsZero() || j.LimitTries != 0 || j.LimitUsedTools || j.LastStatus != want ||
			!j.NextRun.Equal(at) || j.FailStreak != 2 {
			t.Errorf("%q: %+v", status, j)
		}
	}
}
