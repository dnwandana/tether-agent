package cron

import "testing"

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
	} {
		if got := StateOf(c.j); got != c.want {
			t.Errorf("%+v: got %q, want %q", c.j, got, c.want)
		}
	}
	for s, want := range map[JobState]string{StateDone: "done", StatePaused: "paused", StateFailing: "failing",
		StateWatch: "watch", StateOK: "ok", StatePending: "pending"} {
		if string(s) != want {
			t.Errorf("%q != %q", s, want)
		}
	}
	for s, want := range map[RunStatus]string{StatusNone: "", StatusOK: "ok", StatusError: "error",
		StatusDeliveryFailed: "delivery_failed"} {
		if string(s) != want {
			t.Errorf("%q != %q", s, want)
		}
	}
}
