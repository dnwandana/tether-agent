package gateway

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// limitTurn returns a continuation with no wait row.
func limitTurn(f func() Renderer) *pendingTurn {
	return &pendingTurn{in: inb("k", agent.LimitNote), newRenderer: f, kind: turnSystem,
		limit: &limitRun{line: limitwait.LineAvailable, outside: tools.OutsideFacts{Sources: []string{"web_fetch"}}}}
}

func TestLimitTurnContinues(t *testing.T) {
	ctx := context.Background()
	prov := &quotaProv{err: goLimit(time.Now().Add(time.Hour))}
	database := openTestDB(t)
	g := &Gateway{Deps: providerDeps(t, sessions.New(database), prov)}
	// The reuse of the note row reads the database.
	g.Deps.Agent.DB = database
	r := &goalLineRenderer{}
	newR := func() Renderer { return r }
	end := g.turn(ctx, &pendingTurn{in: inb("k", "fix the build"), newRenderer: newR})
	if end.err == nil || SilentEnd(r.err) || len(prov.requests()) != 1 {
		t.Fatalf("a normal turn shows its error: %v", r.err)
	}

	// Two tries: silent, forced, and with one note row.
	for i := range 2 {
		r = &goalLineRenderer{}
		end = g.turn(ctx, limitTurn(newR))
		if _, ok := provider.LimitOf(end.err); !ok || !SilentEnd(r.err) || r.final != "" || len(r.lines) != 0 || end.res.Streamed {
			t.Fatalf("try %d: %v, %v, %q", i, end.err, r.err, r.lines)
		}
		if reqs := prov.requests(); len(reqs) != i+2 || !reqs[i+1].Force {
			t.Fatalf("try %d must call the entry in the skip: %d calls", i, len(reqs))
		}
	}

	prov.set(nil)
	r = &goalLineRenderer{}
	end = g.turn(ctx, limitTurn(newR))
	if end.err != nil || r.err != nil || r.final != "ok" || !slices.Equal(r.lines, []string{limitwait.LineAvailable}) || r.afterDelta || !end.res.Streamed {
		t.Fatalf("%+v %q", end, r.lines)
	}
	if !slices.Contains(end.res.Outside.Sources, "web_fetch") {
		t.Fatalf("the outside facts are lost: %+v", end.res.Outside)
	}
	msgs, err := g.Deps.Store.Messages(ctx, end.sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	users := 0
	for _, m := range msgs {
		if m.Msg.Role == provider.RoleUser {
			users++
		}
	}
	if users != 2 {
		t.Fatalf("one owner row and one note row, got %d", users)
	}
	sess, err := g.Deps.Store.Get(ctx, end.sess.ID)
	if err != nil || sess.Title != "fix the build" {
		t.Fatalf("%q %v", sess.Title, err)
	}
}

func TestForceOnlyWhenAsked(t *testing.T) {
	ctx := context.Background()
	for _, force := range []bool{false, true} {
		prov := &quotaProv{}
		g := &Gateway{Deps: providerDeps(t, sessions.New(openTestDB(t)), prov)}
		r := &goalLineRenderer{}
		g.turn(ctx, &pendingTurn{in: inb("k", "hi"), newRenderer: func() Renderer { return r }, force: force})
		if got := prov.requests()[0].Force; got != force || len(r.lines) != 0 {
			t.Fatalf("Force %v, want %v, lines %q", got, force, r.lines)
		}
	}
}

func TestLimitTry(t *testing.T) {
	class := func(c provider.Class) error {
		return errors.Join(&provider.ClassedError{Entry: "e", Class: c, Err: errors.New("x")})
	}
	run := &pendingTurn{limit: &limitRun{}}
	for _, c := range []struct {
		name     string
		p        *pendingTurn
		err      error
		streamed bool
		want     bool
	}{
		{"quota", run, class(provider.ClassQuota), false, true},
		{"retry", run, class(provider.ClassRetry), false, true},
		{"busy", run, class(provider.ClassBusy), false, true},
		{"timeout", run, class(provider.ClassTimeout), false, true},
		{"after work", run, class(provider.ClassQuota), true, false},
		{"no credit", run, class(provider.ClassNoCredit), false, false},
		{"stop class", run, class(provider.ClassStop), false, false},
		{"cancel", run, context.Canceled, false, false},
		{"answer", run, nil, false, false},
		{"normal turn", &pendingTurn{}, class(provider.ClassQuota), false, false},
	} {
		if got := limitTry(c.p, agent.TurnResult{Streamed: c.streamed}, c.err); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
