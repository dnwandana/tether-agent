package goals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// The step keeps the outside facts of the turn, and the continuation carries them.
func TestStepKeepsTheOutsideFactsOfTheTurn(t *testing.T) {
	ctx := context.Background()
	facts := tools.OutsideFacts{Sources: []string{"web_fetch"}, Hosts: []string{"x.io"}, ToolCounts: map[string]int{"web_fetch": 2}}
	next := `{"verdict":"continue","reason":"not verified"}`
	f := newStepFix(t, stepState("ship it", 20), next, next)
	out := TurnOutcome{Key: f.sess.Key, Session: f.sess, Final: "an answer", Outside: facts}
	res := f.m.AfterTurn(ctx, out)
	if res.Continuation == nil || !reflect.DeepEqual(res.Continuation.Outside, facts) || res.Continuation.Limit {
		t.Fatalf("the continuation carries the facts: %+v", res.Continuation)
	}
	if got := f.state(t); got.LastOutside == nil || !reflect.DeepEqual(got.TurnOutside(), facts) {
		t.Fatalf("the goal keeps the facts: %+v", got.LastOutside)
	}
	// A turn that read no outside content keeps the facts, because the session history still
	// has the content.
	out.Outside = tools.OutsideFacts{}
	res = f.m.AfterTurn(ctx, out)
	if res.Continuation == nil || !reflect.DeepEqual(res.Continuation.Outside, facts) {
		t.Fatalf("%+v", res.Continuation)
	}
	// Another turn adds its facts. The counts keep the larger value, not the sum.
	out.Outside = tools.OutsideFacts{Sources: []string{"web_search"}, ToolCounts: map[string]int{"web_fetch": 1, "web_search": 3}}
	res = f.m.AfterTurn(ctx, out)
	want := tools.OutsideFacts{Sources: []string{"web_fetch", "web_search"}, Hosts: []string{"x.io"},
		ToolCounts: map[string]int{"web_fetch": 2, "web_search": 3}}
	if res.Continuation == nil || !reflect.DeepEqual(res.Continuation.Outside, want) {
		t.Fatalf("%+v", res.Continuation)
	}
}

// A failed turn with no outside content keeps the facts of the earlier turns.
func TestStepFailedTurnClearsNoOutsideFacts(t *testing.T) {
	facts := tools.OutsideFacts{Sources: []string{"web_fetch"}}
	st := stepState("ship it", 20)
	st.LastOutside = &facts
	f := newStepFix(t, st)
	f.m.AfterTurn(context.Background(), TurnOutcome{Key: f.sess.Key, Session: f.sess, Err: errors.New("HTTP 503")})
	if got := f.state(t); !reflect.DeepEqual(got.TurnOutside(), facts) {
		t.Fatalf("%+v", got.LastOutside)
	}
}

// The join keeps the hosts that it has, and it takes new hosts up to the limit.
func TestJoinOutsideLimitsTheHosts(t *testing.T) {
	old := &tools.OutsideFacts{Sources: []string{"web_fetch"}}
	for i := range 19 {
		old.Hosts = append(old.Hosts, fmt.Sprintf("m%02d.io", i))
	}
	got := joinOutside(old, tools.OutsideFacts{Sources: []string{"web_fetch"}, Hosts: []string{"a.io", "b.io", "m01.io"}})
	if len(got.Hosts) != 20 || got.Hosts[0] != "a.io" || slices.Contains(got.Hosts, "b.io") || !slices.Contains(got.Hosts, "m18.io") {
		t.Fatalf("%q", got.Hosts)
	}
	if len(old.Hosts) != 19 {
		t.Fatalf("the join changed its input: %q", old.Hosts)
	}
}

// A step that ends with no result also stores the outside facts of the turn. It changes no
// status, no epoch, and no counter.
func TestStepWithNoResultKeepsTheOutsideFacts(t *testing.T) {
	facts := tools.OutsideFacts{Sources: []string{"web_fetch"}}
	limit := func(s *State) {
		s.WaitForLimit(provider.Limit{Entry: "go", ResetAt: stepNow.Add(2 * time.Hour)}, stepNow.Add(2*time.Hour), stepNow)
	}
	for _, c := range []struct {
		name   string
		edit   func(*State)
		err    error
		cancel bool
		keeps  bool
	}{
		{"paused", func(s *State) { s.SetStatus(StatusPaused, "paused by the owner") }, nil, false, true},
		{"parked", func(s *State) { s.WaitFor(3600, 0, "the build", stepNow) }, nil, false, true},
		{"failed in a limit wait", limit, errors.New("HTTP 400"), false, true},
		{"cancelled step", func(*State) {}, nil, true, true},
		{"done", func(s *State) { s.SetStatus(StatusDone, "") }, nil, false, false},
		{"cleared", func(s *State) { s.SetStatus(StatusCleared, "") }, nil, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := stepState("ship it", 20)
			c.edit(&st)
			f, _ := newLimitFix(t, st, contVerdict)
			before, rev, err := f.m.d.Store.Get(context.Background(), f.sess.ID)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if c.cancel {
				f.prov.onCall = cancel
			}
			out := TurnOutcome{Key: f.sess.Key, Session: f.sess, Final: "an answer", Err: c.err, Outside: facts}
			f.m.AfterTurn(ctx, out)
			got, newRev, err := f.m.d.Store.Get(context.Background(), f.sess.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !c.keeps {
				if newRev != rev {
					t.Fatalf("a finished goal gets no write: %+v", got)
				}
				return
			}
			if !reflect.DeepEqual(got.TurnOutside(), facts) {
				t.Fatalf("the facts are lost: %+v", got.LastOutside)
			}
			got.LastOutside = nil
			if !reflect.DeepEqual(got, before) {
				t.Fatalf("got %+v, want %+v", got, before)
			}
			// The same facts, or no facts, write nothing.
			if !c.cancel {
				f.m.AfterTurn(ctx, out)
				out.Outside = tools.OutsideFacts{ToolCounts: map[string]int{"read_file": 4}}
				f.m.AfterTurn(ctx, out)
				if _, r, _ := f.m.d.Store.Get(context.Background(), f.sess.ID); r != newRev {
					t.Fatalf("revision %d, want %d", r, newRev)
				}
			}
		})
	}
}

// A session with no goal gets no goal row.
func TestStepWithNoGoalWritesNoOutsideFacts(t *testing.T) {
	f := newStepFix(t, stepState("ship it", 20))
	ctx := context.Background()
	if err := f.m.Delete(ctx, f.sess.ID); err != nil {
		t.Fatal(err)
	}
	f.m.AfterTurn(ctx, TurnOutcome{Key: f.sess.Key, Session: f.sess, Final: "hi", Outside: tools.OutsideFacts{Sources: []string{"web_fetch"}}})
	if _, ok, err := f.m.Load(ctx, f.sess.ID); ok || err != nil {
		t.Fatal(ok, err)
	}
}

// A row of an older version can have only the facts of the limit wait. The end of the wait
// keeps them. A new goal starts with no facts.
func TestClearLimitKeepsTheOutsideFacts(t *testing.T) {
	facts := tools.OutsideFacts{Sources: []string{"web_fetch"}}
	st := stepState("ship it", 20)
	st.LimitOutside = &facts
	if got := st.TurnOutside(); !reflect.DeepEqual(got, facts) {
		t.Fatalf("%+v", got)
	}
	st.ClearLimit()
	if got := st.TurnOutside(); st.LimitOutside != nil || !reflect.DeepEqual(got, facts) {
		t.Fatalf("%+v", got)
	}
	if st = NewState("a new goal", Contract{}, 20, stepNow); st.LastOutside != nil {
		t.Fatalf("%+v", st.LastOutside)
	}
}

// A failed turn also read its sources, so the retry turn starts with them.
func TestStepFailedTurnKeepsTheOutsideFacts(t *testing.T) {
	facts := tools.OutsideFacts{Sources: []string{"terminal:curl"}}
	f := newStepFix(t, stepState("ship it", 20))
	res := f.m.AfterTurn(context.Background(), TurnOutcome{Key: f.sess.Key, Session: f.sess,
		Err: errors.New("HTTP 503: the provider is down"), Outside: facts})
	if res.RetryAfter <= 0 {
		t.Fatalf("%+v", res)
	}
	if got := f.state(t); !reflect.DeepEqual(got.TurnOutside(), facts) {
		t.Fatalf("%+v", got.LastOutside)
	}
}

// A row of an older version has no facts, and a goal with no facts writes no key.
func TestStateLastOutsideIsOptional(t *testing.T) {
	var st State
	if err := json.Unmarshal([]byte(`{"goal":"ship it","status":"active","epoch":1}`), &st); err != nil {
		t.Fatal(err)
	}
	if st.LastOutside != nil || !reflect.DeepEqual(st.TurnOutside(), tools.OutsideFacts{}) {
		t.Fatalf("%+v", st.LastOutside)
	}
	raw, err := json.Marshal(st)
	if err != nil || strings.Contains(string(raw), "last_outside") {
		t.Fatalf("%s %v", raw, err)
	}
	st.LastOutside = &tools.OutsideFacts{Sources: []string{"web_fetch"}}
	// A pause and a resume keep the facts.
	st.SetStatus(StatusPaused, "paused by the owner")
	st.Resume()
	raw, err = json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var back State
	if err := json.Unmarshal(raw, &back); err != nil || !reflect.DeepEqual(back.TurnOutside().Sources, []string{"web_fetch"}) {
		t.Fatalf("%s %v", raw, err)
	}
}

// A turn that stops at a limit or at an account with no credit also read its sources, so a
// resume after the pause starts with them.
func TestStepLimitStopKeepsTheOutsideFacts(t *testing.T) {
	facts := tools.OutsideFacts{Sources: []string{"web_fetch"}}
	for name, err := range map[string]error{
		"limit":     limitErr("go", stepNow.Add(time.Hour)),
		"too far":   limitErr("go", stepNow.Add(9*24*time.Hour)),
		"no credit": classErr(provider.ClassNoCredit),
	} {
		f, _ := newLimitFix(t, stepState("ship it", 20))
		f.m.AfterTurn(context.Background(), TurnOutcome{Key: f.sess.Key, Session: f.sess, Err: err, Outside: facts})
		st := f.state(t)
		if st.Status == StatusActive {
			st.SetStatus(StatusPaused, "paused by the owner")
		}
		st.Resume()
		if got := st.TurnOutside(); !reflect.DeepEqual(got.Sources, facts.Sources) {
			t.Errorf("%s: got %+v", name, got)
		}
	}
}
