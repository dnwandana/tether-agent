package gateway

import (
	"cmp"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// A goal turn after a limit wait runs only when its user is still an owner.
func TestFireGoalChecksTheOwner(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		limit, owner bool
		err          error
		user, chat   string
		contUser     string // the user that the goal stored
		runs, paused bool
	}{
		"owner":          {limit: true, owner: true, user: "7", chat: "1", runs: true},
		"not owner":      {limit: true, user: "7", chat: "1", paused: true},
		"error":          {limit: true, err: errors.New("database is locked"), user: "7", chat: "1"},
		"topic owner":    {limit: true, owner: true, contUser: "7", chat: "-100", runs: true},
		"topic other":    {limit: true, contUser: "7", chat: "-100", paused: true},
		"topic, no user": {limit: true, chat: "-100", runs: true},
		"other wake":     {user: "7", chat: "1", runs: true},
	} {
		t.Run(name, func(t *testing.T) {
			g, fp, _, notices := goalResumeGateway(t)
			sess, err := g.Deps.Store.ActiveOrCreate(ctx, "g", sessions.Session{Source: "telegram", ChatID: c.chat, UserID: c.user, Kind: "chat"})
			if err != nil {
				t.Fatal(err)
			}
			st := setGoal(t, g.Deps, sess.ID, "ship it")
			g.Deps.LimitOwner = func(_ context.Context, s *sessions.Session, uid string) (bool, error) {
				if s.ID != sess.ID || uid != cmp.Or(c.contUser, c.user) {
					t.Error(s.ID, uid)
				}
				return c.owner, c.err
			}
			err = g.fireGoal(ctx, "g", goals.Continuation{SessionID: sess.ID, Text: "CONTINUE", Epoch: st.Epoch, LineKind: goals.LineLimit, Limit: c.limit, User: c.contUser})
			if !errors.Is(err, c.err) {
				t.Fatal(err)
			}
			if !g.Wait(5 * time.Second) {
				t.Fatal("wait")
			}
			if got := len(fp.lastUserTexts()) > 0; got != c.runs {
				t.Fatal("runs:", got)
			}
			if c.paused {
				if got := loadGoal(t, g.Deps, sess.ID); got.Status != goals.StatusPaused {
					t.Fatalf("%+v", got)
				}
				if n := notices(); len(n) != 1 || n[0].Text != limitwait.TextOwnerChanged {
					t.Fatalf("%+v", n)
				}
			}
		})
	}
}
