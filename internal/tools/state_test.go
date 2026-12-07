package tools

import (
	"sync"
	"testing"
)

func TestStateCreatedOnFirstUse(t *testing.T) {
	e := &Env{}
	s, tn := e.session(), e.turn()
	if s == nil || tn == nil {
		t.Fatal("session and turn must exist after the first call")
	}
	if e.session() != s || e.turn() != tn {
		t.Fatal("a second call must give the same pointers")
	}

	e2 := &Env{}
	got := make([]*SessionState, 8)
	var wg sync.WaitGroup
	for i := range got {
		wg.Go(func() {
			got[i] = e2.session()
		})
	}
	wg.Wait()
	for _, g := range got {
		if g != got[0] {
			t.Fatal("concurrent calls must give one pointer")
		}
	}
}

func TestTurnStateResetsInPlace(t *testing.T) {
	e := &Env{}
	ts := e.turn()
	ts.Edits = []EditRef{{}}
	ts.Outside = outsideSet{sources: map[string]bool{"a": true}, hosts: map[string]bool{"h": true}, counts: map[string]int{"a": 1}}
	ts.TurnTools = turnTools{sets: map[string]bool{"x": true}, names: map[string]bool{"y": true}}
	ResetTurn(e)
	if e.turn() != ts {
		t.Fatal("ResetTurn must keep the pointer")
	}
	if len(ts.Edits) != 0 || len(ts.Outside.sources) != 0 || len(ts.Outside.hosts) != 0 ||
		len(ts.Outside.counts) != 0 || len(ts.TurnTools.sets) != 0 || len(ts.TurnTools.names) != 0 {
		t.Fatal("ResetTurn must empty the three fields:", ts)
	}
	ResetTurn(nil)
}

func TestNewSessionStateLimits(t *testing.T) {
	s := NewSessionState(TodoLimits{MaxItems: 3})
	if s.Read == nil || s.Todo == nil {
		t.Fatal("Read and Todo must not be nil")
	}
	if s.Todo.lim.MaxItems != 3 {
		t.Fatal("Todo must keep the limit:", s.Todo.lim)
	}
}
