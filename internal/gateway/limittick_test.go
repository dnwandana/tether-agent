package gateway

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// tick moves the clock to at, runs one tick, and waits for the turns.
func (r *limitRig) tick(t *testing.T, at time.Time) {
	t.Helper()
	r.now = at
	setNow(t, at)
	r.g.ContinueLimits(context.Background(), at)
	if !r.g.Wait(5 * time.Second) {
		t.Fatal("wait")
	}
}

func (r *limitRig) userTexts(t *testing.T, sessionID string) []string {
	t.Helper()
	msgs, err := r.g.Deps.Store.Messages(context.Background(), sessionID)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range msgs {
		if m.Msg.Role == provider.RoleUser {
			out = append(out, m.Msg.Content)
		}
	}
	return out
}

// Two chats wait for the same entry. Both continue in the same tick, each in its own session.
func TestContinueTwoTopicsInOneTick(t *testing.T) {
	r := newLimitRig(t)
	limit := step{err: limitErr(r.now.Add(2 * time.Hour))}
	r.fp.script = []step{limit, limit}
	s2 := r.session(t, "k2")
	r.handle(r.owner("k", "task one"))
	r.put(t, sessions.LimitWait{Key: "k2", SessionID: s2.ID, NextAt: r.row(t, "k").NextAt})
	r.fp.script = nil
	r.tick(t, r.row(t, "k").NextAt.Add(-time.Millisecond))
	if n := requests(r.fp); n != 1 {
		t.Fatal("no start before next_at:", n)
	}
	r.tick(t, r.now.Add(time.Millisecond))
	if got := r.userTexts(t, r.sess.ID); !slices.Equal(got, []string{"task one", agent.LimitNote}) {
		t.Fatalf("%q", got)
	}
	if got := r.userTexts(t, s2.ID); !slices.Equal(got, []string{agent.LimitNote}) {
		t.Fatalf("%q", got)
	}
	if r.row(t, "k") != nil || r.row(t, "k2") != nil {
		t.Fatal("an answer deletes the row")
	}
	last := r.rends[len(r.rends)-1]
	if !slices.Equal(last.lines, []string{"▶ The quota is available again. I continue the task."}) || last.final != "ok" {
		t.Fatalf("%q %q", last.lines, last.final)
	}
}

// Tries for 24 hours add one note row, send nothing, and end with one message.
func TestContinueManyTriesOneNote(t *testing.T) {
	limit := step{err: limitErr(time.Time{})}
	r := newLimitRig(t, slices.Repeat([]step{limit}, 40)...)
	r.handle(r.owner("k", "build it"))
	r.cards()
	tries := 0
	for w := r.row(t, "k"); w != nil && tries < 40; w = r.row(t, "k") {
		if got := r.cards(); len(got) != 0 {
			t.Fatalf("a try is silent: %+v", got)
		}
		r.tick(t, w.NextAt)
		tries++
	}
	if tries < 20 || tries > 26 {
		t.Fatal("tries:", tries)
	}
	if got := r.userTexts(t, r.sess.ID); !slices.Equal(got, []string{"build it", agent.LimitNote}) {
		t.Fatalf("%q", got)
	}
	if got := r.cards(); len(got) != 1 || !strings.Contains(got[0].Text, "I tried for 24 hours, so I stop here.") {
		t.Fatalf("%+v", got)
	}
}

func TestContinueAsksFirst(t *testing.T) {
	for name, c := range map[string]struct {
		w      sessions.LimitWait
		late   time.Duration
		member bool
		want   string
	}{
		"late":   {late: 24*time.Hour + time.Minute, want: "⏸ **A paused task waits for you**\nI planned to continue it at "},
		"crash":  {w: sessions.LimitWait{Continues: 3}, want: "⏸ **A paused task stopped 3 times**\nThe gateway restarted each time that I continued it."},
		"member": {member: true, want: "⏸ **The quota of `primary` is available again**\nAnother person wrote in this chat, so I do not continue by myself."},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLimitRig(t)
			c.w.Since = r.now.Add(-time.Hour)
			c.w.NextAt = r.now.Add(-c.late)
			w := r.put(t, c.w)
			if c.member {
				if _, err := r.g.Deps.Store.Append(context.Background(), r.sess.ID,
					provider.Message{Role: provider.RoleUser, Content: "do that"}, sessions.MessageMeta{Member: true}); err != nil {
					t.Fatal(err)
				}
			}
			r.tick(t, r.now)
			got := r.cards()
			want := [][]Button{{{Text: "▶ Continue", Data: fmt.Sprintf("/wait ok %d.%s", w.ID, w.Stamp)}}}
			if n := r.row(t, "k"); n.State != sessions.LimitStopped || !n.Since.Equal(r.now) || !n.NextAt.Equal(w.NextAt) || requests(r.fp) != 0 || len(got) != 1 ||
				!strings.HasPrefix(got[0].Text, c.want) || !reflect.DeepEqual(got[0].Buttons, want) {
				t.Fatalf("%+v %+v", n, got)
			}
			r.tick(t, r.now)
			if len(r.cards()) != 0 {
				t.Fatal("a stopped row asks one time")
			}
		})
	}
}

func TestContinueOwnerCheck(t *testing.T) {
	r := newLimitRig(t)
	r.put(t, sessions.LimitWait{NextAt: r.now})
	owner, cerr := false, errors.New("database is locked")
	r.g.Deps.LimitOwner = func(_ context.Context, s *sessions.Session, uid string) (bool, error) {
		if s.ID != r.sess.ID || uid != "7" {
			t.Error(s.ID, uid)
		}
		return owner, cerr
	}
	r.tick(t, r.now)
	if r.row(t, "k") == nil || len(r.cards()) != 0 {
		t.Fatal("an error leaves the row")
	}
	cerr = nil
	r.tick(t, r.now)
	if got := r.cards(); r.row(t, "k") != nil || requests(r.fp) != 0 || len(got) != 1 || got[0].Text != limitwait.TextOwnerChanged {
		t.Fatalf("%+v", got)
	}
}

func TestContinueOtherSessionBusyAndOff(t *testing.T) {
	r := newLimitRig(t)
	r.put(t, sessions.LimitWait{NextAt: r.now, SessionID: "old"})
	r.tick(t, r.now)
	if r.row(t, "k") != nil || len(r.cards()) != 0 {
		t.Fatal("/resume ends the wait with no message")
	}
	r.put(t, sessions.LimitWait{NextAt: r.now})
	r.g.mu.Lock()
	r.g.key("k").busy = true
	r.g.mu.Unlock()
	r.g.ContinueLimits(context.Background(), r.now)
	if w := r.row(t, "k"); w.State != sessions.LimitWaiting || w.Continues != 0 {
		t.Fatalf("a busy key waits for the next tick: %+v", w)
	}
	r.g.mu.Lock()
	r.g.key("k").busy = false
	r.g.mu.Unlock()
	r.g.Deps.Cfg.Agent.LimitWaitMaxS = 0
	r.tick(t, r.now)
	if requests(r.fp) != 0 {
		t.Fatal("the feature is off")
	}
}

// A cancel or a new stamp before the start drops the queued continuation.
func TestStaleLimitTurnIsDropped(t *testing.T) {
	r := newLimitRig(t)
	w := r.put(t, sessions.LimitWait{State: sessions.LimitRunning})
	for name, run := range map[string]*limitRun{
		"id": {waitID: w.ID + 1, stamp: w.Stamp}, "stamp": {waitID: w.ID, stamp: otherStamp(w.Stamp)},
	} {
		in := textTurn(r.owner("k", ""), agent.LimitNote, true)
		if end := r.g.turn(context.Background(), &pendingTurn{kind: turnLimit, limit: run, in: in, newRenderer: r.rend}); end.ran || requests(r.fp) != 0 {
			t.Error(name)
		}
	}
}

func TestStartLimitFails(t *testing.T) {
	r := newLimitRig(t)
	w := r.put(t, sessions.LimitWait{NextAt: r.now})
	r.g.stopping.Store(true)
	if ok, err := r.g.startLimit(context.Background(), w, false); ok || !errors.Is(err, ErrStopping) {
		t.Fatal(ok, err)
	}
	if n := r.row(t, "k"); n.State != sessions.LimitWaiting || n.Continues != 0 {
		t.Fatalf("%+v", n)
	}
	r.g.stopping.Store(false)
	w.Stamp = otherStamp(w.Stamp)
	if ok, err := r.g.startLimit(context.Background(), w, false); ok || err != nil {
		t.Fatal(ok, err)
	}
}

func TestLimitTurnInQueue(t *testing.T) {
	p := &pendingTurn{kind: turnLimit, in: Inbound{Text: agent.LimitNote}, limit: &limitRun{line: limitwait.LineAvailable}}
	if got := queuedTexts([]*pendingTurn{p}); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	if it := queueItem(p); it.Kind != "system" || it.Preview != "▶ The quota is available again. I continue the task." {
		t.Fatalf("%+v", it)
	}
}
