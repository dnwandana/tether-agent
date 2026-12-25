package gateway

import "testing"

func TestPendingTurnAccessors(t *testing.T) {
	kinds := []struct {
		name         string
		p            *pendingTurn
		sender, goal bool
	}{
		{"sender", &pendingTurn{}, true, false},
		{"system", &pendingTurn{kind: turnSystem}, false, false},
		// A goal turn is also a system turn.
		{"goal", &pendingTurn{kind: turnGoal}, false, true},
		{"limit", &pendingTurn{kind: turnLimit}, false, false},
	}
	for _, c := range kinds {
		if c.p.isSender() != c.sender || c.p.isGoal() != c.goal {
			t.Errorf("%s: isSender %v, isGoal %v", c.name, c.p.isSender(), c.p.isGoal())
		}
	}
	stops := []struct {
		m                 stopMark
		dropped, tookOver bool
	}{
		{stopNone, false, false},
		{stopDropped, true, false},
		{stopTookOver, true, true},
	}
	for _, c := range stops {
		p := &pendingTurn{}
		p.setStop(c.m)
		if p.dropped() != c.dropped || p.tookOver() != c.tookOver {
			t.Errorf("stop %d: dropped %v, tookOver %v", c.m, p.dropped(), p.tookOver())
		}
	}
}
