package goals

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/provider"
)

func TestJudgeEvaluateLimit(t *testing.T) {
	in := JudgeInput{Goal: "g", Response: "r", Now: stepNow}
	prov := &judgeFakeProv{err: limitErr("judge", stepNow.Add(time.Hour))}
	v := (&Judge{Timeout: time.Second, Force: true}).Evaluate(context.Background(), prov, in)
	if l, ok := provider.LimitOf(v.LimitErr); !ok || l.Entry != "judge" || !v.TransportFailed || v.Kind != VerdictContinue {
		t.Fatalf("%+v", v)
	}
	v = (&Judge{Timeout: time.Second}).Evaluate(context.Background(), &judgeFakeProv{err: errors.New("dial tcp: no route")}, in)
	if v.LimitErr != nil || !v.TransportFailed {
		t.Fatalf("another error is not a limit: %+v", v)
	}
	for _, force := range []bool{true, false} {
		p := &judgeFakeProv{reply: contVerdict}
		(&Judge{Timeout: time.Second, Force: force}).Evaluate(context.Background(), p, in)
		if p.last.Force != force {
			t.Fatalf("Force %v, want %v", p.last.Force, force)
		}
	}
}

func TestStepJudgeLimitParksTheGoal(t *testing.T) {
	f, now := newLimitFix(t, stepState("ship it", 20), "LIMIT", "LIMIT", contVerdict)
	res := f.turn("step one", nil, true)
	st := f.state(t)
	if !res.LimitPark || !res.Parked || res.Continuation != nil || len(res.Notices) != 1 || res.Notices[0].Kind != NoticeParkedLimit ||
		res.Notices[0].Limit.Entry != "judge" || st.TurnsUsed != 1 || !st.LimitWaiting() || st.LimitTries != 0 ||
		st.ConsecutiveTransportFailures != 0 || st.LastVerdict != nil || f.prov.reqs[0].Force {
		t.Fatalf("%+v %+v", res, st)
	}
	if st.LimitUser != "7" || st.LimitOutside == nil || st.LimitOutside.ToolCounts["web_fetch"] != 2 {
		t.Fatalf("the wait keeps the facts of the turn: %+v", st)
	}
	since := st.LimitSince
	*now = now.Add(16 * time.Minute)
	res = f.turn("step two", nil, true)
	if st = f.state(t); !res.LimitPark || len(res.Notices) != 0 || st.LimitSince != since || st.LimitTries != 0 || st.TurnsUsed != 2 || !f.prov.reqs[1].Force {
		t.Fatalf("the wait keeps its start: %+v %+v", res, st)
	}
	*now = now.Add(16 * time.Minute)
	res = f.turn("step three", nil, true)
	if st = f.state(t); res.Continuation == nil || res.LimitPark || st.LimitEntry != "" || st.TurnsUsed != 3 || !f.prov.reqs[2].Force {
		t.Fatalf("a verdict ends the wait: %+v %+v", res, st)
	}
}

func TestStepJudgeLimitStops(t *testing.T) {
	f, _ := newLimitFix(t, stepState("ship it", 1), "LIMIT")
	if res := f.turn("step", nil, true); res.LimitPark || len(res.Notices) != 1 || res.Notices[0].Kind != NoticeBudget {
		t.Fatalf("the budget stops the goal: %+v", res)
	}
	f, now := newLimitFix(t, stepState("ship it", 1000), "LIMIT")
	for range 120 {
		if res := f.turn("step", nil, true); !res.LimitPark {
			if res.Notices[0].Kind != NoticeLimitPause || now.Sub(stepNow) < 23*time.Hour || now.Sub(stepNow) > 25*time.Hour {
				t.Fatalf("%v %+v", now.Sub(stepNow), res)
			}
			return
		}
		*now = now.Add(16 * time.Minute)
	}
	t.Fatal("the wait must stop after 24 hours")
}

// With the feature off, a limit of the judge is a transport failure.
func TestStepJudgeLimitOff(t *testing.T) {
	f, _ := newLimitFix(t, stepState("ship it", 20), "LIMIT")
	f.m.d.LimitWaitMax = nil
	res := f.turn("step", nil, true)
	if st := f.state(t); res.Continuation == nil || res.LimitPark || st.ConsecutiveTransportFailures != 1 {
		t.Fatalf("%+v %+v", res, st)
	}
}

// streamLimitProv answers with a good status, and then its stream sends a limit.
type streamLimitProv struct{ judgeFakeProv }

func (p *streamLimitProv) Stream(context.Context, provider.Request) (<-chan provider.Event, error) {
	ch := make(chan provider.Event, 1)
	ch <- provider.Event{Type: provider.EventError, Err: fmt.Errorf("provider judge: stream error: %w",
		&provider.HTTPStatusError{Code: 429, Body: "weekly usage limit"})}
	close(ch)
	return ch, nil
}

func TestJudgeSeesALimitInTheStream(t *testing.T) {
	chain := provider.NewChain([]provider.ChainEntry{{Name: "judge", P: &streamLimitProv{}}}, provider.NewHealth(nil), slog.New(slog.DiscardHandler))
	v := (&Judge{Timeout: time.Second}).Evaluate(context.Background(), chain, JudgeInput{Goal: "g", Response: "r", Now: stepNow})
	if l, ok := provider.LimitOf(v.LimitErr); !ok || l.Entry != "judge" || l.Busy {
		t.Fatalf("%+v", v)
	}
	if chain.HasFree() {
		t.Fatal("the entry must be in a skip")
	}
}
