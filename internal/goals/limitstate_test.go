package goals

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/tools"
)

func TestWaitForLimit(t *testing.T) {
	reset := statusNow.Add(72 * time.Hour)
	st := State{Goal: "g", Status: StatusActive, TurnsUsed: 3, MaxTurns: 20, Epoch: 4, LimitTries: 2}
	st.WaitForLimit(provider.Limit{Entry: "opencode-go", ResetAt: reset}, reset.Add(time.Minute), statusNow)
	if st.LimitEntry != "opencode-go" || st.LimitBusy || st.LimitReset != secsOf(reset) || st.LimitSince != secsOf(statusNow) ||
		st.LimitTries != 2 || st.WaitingUntil != secsOf(reset.Add(time.Minute)) || st.WaitingSince != secsOf(statusNow) ||
		stepStr(st.WaitingReason) != "the quota of opencode-go is used up" || st.Epoch != 4 || !st.LimitWaiting() {
		t.Fatalf("%+v", st)
	}
	// The wait is longer than the 24 hours of another timed wait.
	if st.SecondsDeadline() != st.WaitingUntil || !st.IsWaiting(WaitEnv{Now: statusNow.Add(71 * time.Hour)}) {
		t.Fatalf("the wait must hold for 3 days: %+v", st)
	}
	// A second park keeps the start of the wait. A limit with no known reset clears LimitReset.
	later := statusNow.Add(time.Hour)
	st.WaitForLimit(provider.Limit{Entry: "opencode-go", Busy: true}, later.Add(15*time.Minute), later)
	if st.LimitSince != secsOf(statusNow) || st.LimitReset != 0 || !st.LimitBusy || st.WaitingSince != secsOf(later) {
		t.Fatalf("%+v", st)
	}
	// A lifted barrier keeps the limit fields for the goal turn.
	if st.IsWaiting(WaitEnv{Now: later.Add(16 * time.Minute)}) || st.LimitWaiting() || st.LimitEntry != "opencode-go" || st.LimitTries != 2 {
		t.Fatalf("%+v", st)
	}
}

func TestLimitFieldsAreCleared(t *testing.T) {
	limited := func() State {
		st := State{Goal: "g", Status: StatusActive, MaxTurns: 20, LimitTries: 1, LimitUser: "7",
			LimitOutside: &tools.OutsideFacts{Sources: []string{"web_fetch"}}}
		st.WaitForLimit(provider.Limit{Entry: "e", ResetAt: statusNow, Busy: true}, statusNow.Add(time.Minute), statusNow)
		return st
	}
	for name, f := range map[string]func(*State){
		"ClearLimit": func(s *State) { s.ClearLimit() },
		"pause":      func(s *State) { s.SetStatus(StatusPaused, "x") },
		"resume":     func(s *State) { s.Resume() },
		"done":       func(s *State) { s.SetStatus(StatusDone, "") },
		"pid":        func(s *State) { s.WaitOnPID(4242, "ci", statusNow) },
		"process":    func(s *State) { s.WaitOnSession("4242", "ci", statusNow) },
		"seconds":    func(s *State) { s.WaitFor(60, 0, "x", statusNow) },
	} {
		st := limited()
		f(&st)
		if st.LimitEntry != "" || st.LimitBusy || st.LimitReset != 0 || st.LimitSince != 0 || st.LimitTries != 0 ||
			st.LimitOutside != nil || st.LimitUser != "" || st.LimitWaiting() {
			t.Errorf("%s: %+v", name, st)
		}
	}
	st := limited()
	st.ClearWait()
	if st.LimitEntry != "e" || st.LimitTries != 1 || st.LimitUser != "7" || st.LimitOutside == nil || st.WaitingUntil != 0 {
		t.Fatalf("ClearWait keeps the limit fields: %+v", st)
	}
}

func TestLimitWaitTexts(t *testing.T) {
	for _, c := range []struct {
		wait time.Duration
		at   string
	}{{5 * time.Hour, "14:30 UTC"}, {72 * time.Hour, "Wed 4 Nov 09:30 UTC"}} {
		st := State{Goal: "Fix it", Status: StatusActive, TurnsUsed: 3, MaxTurns: 20}
		st.WaitForLimit(provider.Limit{Entry: "opencode-go"}, statusNow.Add(c.wait), statusNow)
		if got, want := st.WaitTarget(statusNow), "opencode-go until "+c.at; got != want {
			t.Errorf("%q, want %q", got, want)
		}
		if got, want := StatusLine(st, statusNow), "⏳ Goal (waits for opencode-go until "+c.at+", 3/20 turns): Fix it"; got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

func TestLimitFieldsJSON(t *testing.T) {
	raw, err := json.Marshal(State{Goal: "g"})
	if err != nil || strings.Contains(string(raw), "limit_") {
		t.Fatalf("empty limit fields stay out of the row: %s %v", raw, err)
	}
	ctx := context.Background()
	s := &Store{DB: openGoalsDB(t)}
	st := State{Goal: "g", Status: StatusActive, MaxTurns: 20, LimitTries: 2, LimitUser: "7",
		LimitOutside: &tools.OutsideFacts{Sources: []string{"web_fetch"}, Hosts: []string{"x.io"}, ToolCounts: map[string]int{"web_fetch": 2}}}
	st.WaitForLimit(provider.Limit{Entry: "e", ResetAt: statusNow, Busy: true}, statusNow.Add(time.Minute), statusNow)
	if _, err := s.Put(ctx, "s1", st, 0); err != nil {
		t.Fatal(err)
	}
	got, _, err := s.Get(ctx, "s1")
	if err != nil || !reflect.DeepEqual(got, st) {
		t.Fatalf("%+v %v", got, err)
	}
	raw, _ = json.Marshal(st)
	for _, name := range []string{"limit_entry", "limit_busy", "limit_reset", "limit_since", "limit_tries", "limit_outside", "limit_user"} {
		if !strings.Contains(string(raw), `"`+name+`"`) {
			t.Errorf("no %s in %s", name, raw)
		}
	}
}
