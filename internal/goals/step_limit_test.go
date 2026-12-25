package goals

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/tools"
)

const contVerdict = `{"verdict":"continue","reason":"more to do"}`

func limitErr(entry string, reset time.Time) error {
	return errors.Join(&provider.ClassedError{Entry: entry, Class: provider.ClassQuota, ResetAt: reset, Err: errors.New("used up")})
}

func classErr(c provider.Class) error {
	return errors.Join(&provider.ClassedError{Entry: "go", Class: c, Err: errors.New("failed")})
}

// newLimitFix is newStepFix with the limit wait on and a clock that the test moves.
func newLimitFix(t *testing.T, st State, replies ...string) (*stepFix, *time.Time) {
	t.Helper()
	f, now := newStepFix(t, st, replies...), stepNow
	f.m.d.Now = func() time.Time { return now }
	f.m.d.LimitWaitMax = func() time.Duration { return 8 * 24 * time.Hour }
	return f, &now
}

func (f *stepFix) turn(final string, err error, streamed bool) StepResult {
	return f.m.AfterTurn(context.Background(), TurnOutcome{Key: f.sess.Key, Session: f.sess, Final: final, Err: err,
		Streamed: streamed, User: "7", Outside: tools.OutsideFacts{Sources: []string{"web_fetch"}, ToolCounts: map[string]int{"web_fetch": 2}}})
}

func TestStepParksAtAKnownReset(t *testing.T) {
	f, _ := newLimitFix(t, stepState("ship it", 20), contVerdict)
	reset := stepNow.Add(72 * time.Hour)
	res := f.turn("", limitErr("go", reset), false)
	if !res.Ran || !res.Parked || !res.LimitPark || res.RetryAfter != 0 || res.Continuation != nil || len(res.Notices) != 1 {
		t.Fatalf("%+v", res)
	}
	n := res.Notices[0]
	if n.Kind != NoticeParkedLimit || n.Limit.Entry != "go" || !n.Limit.ResetAt.Equal(reset) ||
		!n.Limit.Next.Equal(reset.Add(time.Minute)) || !n.Limit.Now.Equal(stepNow) {
		t.Fatalf("%+v", n)
	}
	st := f.state(t)
	if !st.LimitWaiting() || st.TurnsUsed != 0 || st.ConsecutiveTurnFailures != 0 || st.LimitTries != 0 || f.prov.calls() != 0 ||
		st.LimitOutside == nil || st.LimitOutside.ToolCounts["web_fetch"] != 2 || st.LimitUser != "7" {
		t.Fatalf("%+v", st)
	}
	// A turn with no known user keeps the stored one.
	f.m.AfterTurn(context.Background(), TurnOutcome{Key: f.sess.Key, Session: f.sess, Err: limitErr("go", reset)})
	if st := f.state(t); st.LimitUser != "7" {
		t.Fatalf("%+v", st)
	}
}

// Silent tries at 15, 30, and then 60 minutes, and a pause at 24 hours.
func TestStepLimitTriesWithNoReset(t *testing.T) {
	f, now := newLimitFix(t, stepState("ship it", 20), contVerdict)
	f.turn("", limitErr("go", time.Time{}), false)
	for i, want := range []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour, time.Hour} {
		st := f.state(t)
		if got := st.WaitingUntil - secsOf(*now); got != want.Seconds() || st.LimitTries != i || st.LimitOutside.ToolCounts["web_fetch"] != 2 {
			t.Fatalf("try %d: waits %v s, %+v", i, got, st)
		}
		*now = now.Add(want)
		if res := f.turn("", limitErr("go", time.Time{}), false); !res.LimitPark || len(res.Notices) != 0 {
			t.Fatalf("try %d must be silent: %+v", i, res)
		}
	}
	for range 40 {
		*now = now.Add(time.Hour)
		res := f.turn("", limitErr("go", time.Time{}), false)
		if res.LimitPark {
			continue
		}
		st := f.state(t)
		if len(res.Notices) != 1 || res.Notices[0].Kind != NoticeLimitPause || !res.Notices[0].StopButtons ||
			st.Status != StatusPaused || stepStr(st.PausedReason) != limitwait.PauseReason("go") || st.LimitEntry != "" || now.Sub(stepNow) > 25*time.Hour {
			t.Fatalf("%+v %+v", res, st)
		}
		return
	}
	t.Fatal("the tries never stop")
}

func TestStepLimitAfterWorkCountsATurn(t *testing.T) {
	f, now := newLimitFix(t, stepState("ship it", 2), contVerdict)
	f.turn("", limitErr("go", stepNow.Add(time.Hour)), false)
	*now = now.Add(2 * time.Hour)
	res := f.turn("part", limitErr("go", now.Add(5*time.Hour)), true)
	if st := f.state(t); !res.LimitPark || len(res.Notices) != 1 || st.TurnsUsed != 1 || st.LimitTries != 0 || st.LimitSince != secsOf(*now) {
		t.Fatalf("%+v %+v", res, st)
	}
	*now = now.Add(6 * time.Hour)
	res = f.turn("part", limitErr("go", now.Add(5*time.Hour)), true)
	if st := f.state(t); res.LimitPark || len(res.Notices) != 1 || res.Notices[0].Kind != NoticeBudget || stepStr(st.PausedReason) != "turn budget exhausted (2/2)" {
		t.Fatalf("goals.max_turns stops the goal: %+v %+v", res, st)
	}
}

func TestStepMessageDuringTheLimitWait(t *testing.T) {
	f, _ := newLimitFix(t, stepState("ship it", 20), contVerdict)
	reset := stepNow.Add(time.Hour)
	f.turn("", limitErr("go", reset), false)
	before := f.state(t)
	for _, err := range []error{limitErr("go", reset), limitErr("go", time.Time{})} {
		res := f.turn("", err, false)
		if st := f.state(t); !res.LimitPark || len(res.Notices) != 0 || st.LimitTries != 0 || st.WaitingUntil != before.WaitingUntil || st.LimitReset != before.LimitReset {
			t.Fatalf("%+v %+v", res, st)
		}
	}
	if res := f.turn("", errors.New("bad request"), false); !res.Parked || res.LimitPark || len(res.Notices) != 0 {
		t.Fatalf("another error keeps the wait and sends nothing: %+v", res)
	}
	res := f.turn("I fixed it.", nil, true)
	if st := f.state(t); res.Continuation == nil || res.Parked || st.LimitEntry != "" || st.WaitingUntil != 0 || st.TurnsUsed != 1 {
		t.Fatalf("an answer ends the wait: %+v %+v", res, st)
	}
}

func TestStepOtherLimitCases(t *testing.T) {
	far := limitErr("go", stepNow.Add(9*24*time.Hour))
	t.Run("too far", func(t *testing.T) {
		f, _ := newLimitFix(t, stepState("g", 20), contVerdict)
		if res := f.turn("", far, false); res.LimitPark || res.Notices[0].Kind != NoticeLimitPause || res.Notices[0].Limit.ResetAt.IsZero() {
			t.Fatalf("%+v", res)
		}
	})
	t.Run("no credit", func(t *testing.T) {
		f, _ := newLimitFix(t, stepState("g", 20), contVerdict)
		res := f.turn("", classErr(provider.ClassNoCredit), false)
		if st := f.state(t); len(res.Notices) != 1 || res.Notices[0].Kind != NoticeNoCredit || res.Notices[0].Limit.Entry != "go" ||
			!res.Notices[0].StopButtons || stepStr(st.PausedReason) != "the account of go has no credit" {
			t.Fatalf("%+v %+v", res, st)
		}
	})
	t.Run("no network at the reset", func(t *testing.T) {
		f, now := newLimitFix(t, stepState("g", 20), contVerdict)
		f.turn("", limitErr("go", stepNow.Add(time.Hour)), false)
		*now = now.Add(2 * time.Hour)
		res := f.turn("", classErr(provider.ClassRetry), false)
		if st := f.state(t); !res.LimitPark || res.RetryAfter != 0 || st.LimitTries != 1 || st.LimitReset != 0 || st.ConsecutiveTurnFailures != 0 {
			t.Fatalf("%+v %+v", res, st)
		}
	})
	t.Run("pid barrier", func(t *testing.T) {
		st := stepState("g", 20)
		st.WaitOnPID(4242, "ci", stepNow)
		f, _ := newLimitFix(t, st, contVerdict)
		f.alive[4242] = true
		if res := f.turn("", far, false); res.LimitPark || len(res.Notices) != 1 || res.Notices[0].Kind != NoticeStillParked {
			t.Fatalf("%+v", res)
		}
	})
	t.Run("off", func(t *testing.T) {
		for _, err := range []error{far, classErr(provider.ClassNoCredit)} {
			f, _ := newLimitFix(t, stepState("g", 20), contVerdict)
			f.m.d.LimitWaitMax = nil
			if res := f.turn("", err, false); res.LimitPark || res.RetryAfter != RetryDelay || len(res.Notices) != 0 {
				t.Fatalf("%+v", res)
			}
		}
	})
}
