package gateway

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"strings"

	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// BusyCommandReply is the reply to a command that cannot run while the key is busy. %s is
// the command name.
const BusyCommandReply = "⏳ **Busy**\n`/%s` cannot run during a task. Wait for the answer, or stop the task."

// ownerOnlyReply is the reply to a member that sends an owner-only command. %s is the
// command word, with its Markdown characters escaped.
const ownerOnlyReply = "⛔ Only the owner can use /%s."

// ownerOnlySharedReply is the reply to a member that sends a command that changes a shared
// session. %s is the command word, with its Markdown characters escaped.
const ownerOnlySharedReply = "⛔ Only the owner can use /%s in a shared session."

// commandErrorReply is the reply to a command that failed. The first %s is the command name,
// and the second %s is the error text with its Markdown characters escaped.
const commandErrorReply = "⚠️ **/%s failed**\n%s. Try again later."

// runCommand runs one slash command for the key of in. The owner check comes first: a
// member gets a refusal for an owner-only command, before any session, run, or goal step is
// touched. While the key is busy, a command without WhileBusy gets BusyCommandReply, unless
// its BusyOK accepts the arguments. The command can change the session of the turn
// (Hermes). A WhileBusy command can refuse some arguments on a busy key through its
// BusyCheck, and can take a slow form through its SlowPath. A command with
// StopsKey (/new and /reset) first stops the run of the key and drops its queue. For an
// owner, such a command also ends the limit wait of the key.
// It returns the rest of the command: the turn of /steer on a free key.
func (g *Gateway) runCommand(ctx context.Context, in Inbound, newRenderer func() Renderer, cmd Command, args string) (rest func() error) {
	rest = func() error { return nil }
	r := newRenderer()
	if !in.Owner && !cmd.MemberOK {
		ackReply(r, Reply{Text: fmt.Sprintf(ownerOnlyReply, EscapeMarkdown(cmd.Name))})
		return rest
	}
	if !in.Owner && in.Shared && cmd.MemberOwnSession {
		ackReply(r, Reply{Text: fmt.Sprintf(ownerOnlySharedReply, EscapeMarkdown(cmd.Name))})
		return rest
	}
	if !cmd.WhileBusy {
		g.mu.Lock()
		ks := g.key(in.Key)
		busy := ks.busy
		var sessionID string
		if ks.running != nil {
			sessionID = ks.running.SessionID
		}
		g.mu.Unlock()
		if busy && cmd.BusyOK != nil {
			running := sessionID
			if running == "" {
				if sess, err := g.Deps.Store.Active(ctx, in.Key); err == nil && sess != nil {
					running = sess.ID
				}
			}
			bc := &CommandCtx{Deps: g.Deps, Key: in.Key, Source: in.Source, Owner: in.Owner, Shared: in.Shared}
			if running != "" {
				bc.Session = &sessions.Session{ID: running, Key: in.Key}
			}
			if cmd.BusyOK(bc, args) {
				busy = false
			}
		}
		if busy {
			text := fmt.Sprintf(BusyCommandReply, cmd.Name)
			if g.busyGoalActive(ctx, in.Key, sessionID) {
				text += "\n" + GoalBusyLine
			}
			ackReply(r, Reply{Text: text, Buttons: [][]Button{stopButton}})
			return rest
		}
	}
	if cmd.WhileBusy && cmd.BusyCheck != nil {
		g.mu.Lock()
		busy := g.key(in.Key).busy
		g.mu.Unlock()
		if busy {
			bc := &CommandCtx{Deps: g.Deps, Key: in.Key, Source: in.Source, Owner: in.Owner, Shared: in.Shared}
			if rep, refused := cmd.BusyCheck(bc, args); refused {
				ackReply(r, rep)
				return rest
			}
		}
	}
	if cmd.StopsKey {
		g.stopKey(in.Key)
		if in.Owner {
			// The delete comes after the stop, and before the command changes the session.
			g.forgetLimit(ctx, in.Key)
		}
	}
	sess, err := g.Deps.Store.ActiveOrCreate(ctx, in.Key, sessions.Session{
		Source: in.Source, ChatID: in.ChatID, ThreadID: in.ThreadID, UserID: in.UserID, Kind: "chat",
	})
	if err != nil {
		return func() error { return err }
	}
	c := &CommandCtx{
		Deps:    g.Deps,
		Key:     in.Key,
		Source:  in.Source,
		Owner:   in.Owner,
		Shared:  in.Shared,
		Session: sess,
		Reply:   func(text string) { r.Ack(text) },
		Hooks: CommandHooks{
			// The pause comes before the stop. So the after-turn step finds the new epoch
			// when its write conflicts, and it drops its result. The wait ends after the
			// stop, so a turn that stores a wait at the same moment sees the stop.
			Stop: func() {
				paused := g.pauseGoalForStop(ctx, in.Key, sess)
				stopped := g.stopKey(in.Key)
				cancelled := in.Owner && g.cancelLimit(ctx, in.Key, "")
				reply := NoTaskReply
				switch {
				case stopped:
					reply = StopReply
				case cancelled:
					reply = limitwait.TextCancelled
				}
				r.Ack(stopGoalText(reply, paused))
			},
			// stopKeep ends the wait through WaitCancel after this hook.
			StopKeep: func() (bool, int, bool) {
				paused := g.pauseGoalForStop(ctx, in.Key, sess)
				stopped, waiting := g.stopKeepQueue(in.Key)
				return stopped, waiting, paused
			},
			Now:              func(turn int) (bool, int, bool) { return g.takeOver(in.Key, turn, in.ButtonMsgID) },
			Steer:            func(text string) { rest = g.steerCommand(ctx, in, newRenderer, r, text) },
			StartGoalTurn:    func(gc goals.Continuation) { g.startGoalTurn(ctx, in, newRenderer, gc) },
			DropGoalTurns:    func() { g.dropGoalTurns(in.Key) },
			DropGoalTurnsFor: func(key string) { g.dropGoalTurns(key) },
			ArmWake:          func(id string, st goals.State) { g.GoalWaker().Arm(in.Key, id, st) },
			WaitShow: func(ctx context.Context) (Reply, bool) {
				rep, ok := g.waitShow(ctx, in.Key)
				if _, buttons := r.(ReplyRenderer); !buttons && len(rep.Buttons) > 0 {
					rep.Text += "\n" + limitwait.HintCommands
				}
				return rep, ok
			},
			WaitCancel: func(ctx context.Context, ref string) bool { return g.cancelLimit(ctx, in.Key, ref) },
			WaitNow:    func(ctx context.Context, ref string) bool { return g.waitNow(ctx, in.Key, ref) },
			WaitOK:     func(ctx context.Context, ref string) bool { return g.waitOK(ctx, in.Key, ref) },
		},
	}
	if rr, ok := r.(ReplyRenderer); ok {
		c.Send = rr.AckReply
	}
	// A slow form of a command takes its key and runs in the rest. The busy check above
	// comes first, so a slow form on a busy key does not come here.
	if cmd.SlowPath != nil {
		if o, ok := cmd.SlowPath(c, args); ok {
			return g.slowRest(ctx, in, r, o)
		}
	}
	// A slow command takes its key and runs in the rest, so the poll worker is free at once.
	if cmd.Slow != nil && cmd.Slow(args) {
		return g.slowRest(ctx, in, r, slowOpts{
			BusyReply: Reply{Text: fmt.Sprintf(BusyCommandReply, cmd.Name), Buttons: [][]Button{stopButton}},
			ErrorReply: func(err error) Reply {
				return Reply{Text: fmt.Sprintf(commandErrorReply, cmd.Name, EscapeMarkdown(strings.TrimSuffix(err.Error(), ".")))}
			},
			Run: func(ctx context.Context, keep func() bool) error {
				c.Keep = keep
				return cmd.Run(ctx, c, args)
			},
		})
	}
	if err := cmd.Run(ctx, c, args); err != nil {
		g.logger().Error("gateway: the command failed", "command", cmd.Name, "key", in.Key, "err", err.Error())
		ackReply(r, Reply{Text: fmt.Sprintf(commandErrorReply, cmd.Name, EscapeMarkdown(strings.TrimSuffix(err.Error(), ".")))})
		return func() error { return err }
	}
	return rest
}

// errSlowPanic is the error of a slow command that panicked.
var errSlowPanic = errors.New("internal error in the command")

// slowOpts describes one slow command for slowRest.
type slowOpts struct {
	// BusyReply is the reply when the key is busy.
	BusyReply Reply
	// FirstAck is the first line for the user. Empty means none.
	FirstAck string
	// ErrorReply returns the reply for an error of Run, or errSlowPanic after a panic.
	ErrorReply func(error) Reply
	// Run does the work. keep is false after /stop, /now, or /new, and while the gateway stops.
	Run func(ctx context.Context, keep func() bool) error
}

// slowRest takes the key for a slow command and returns the rest of the command, which
// runs o.Run. The key stays busy until Run ends, and then the queue of the key goes on.
func (g *Gateway) slowRest(ctx context.Context, in Inbound, r Renderer, o slowOpts) (rest func() error) {
	g.mu.Lock()
	if g.stopping.Load() {
		g.mu.Unlock()
		return func() error { return ErrStopping }
	}
	ks := g.key(in.Key)
	if ks.busy {
		g.mu.Unlock()
		ackReply(r, o.BusyReply)
		return func() error { return nil }
	}
	// /stop cancels sctx, so the key does not wait for the end of the work.
	sctx, cancel := context.WithCancel(ctx)
	p := &pendingTurn{in: in, newRenderer: func() Renderer { return r }, cancel: cancel}
	ks.claim(p)
	// The command counts as active from now, so Wait does not miss it.
	g.active.Add(1)
	g.mu.Unlock()
	if o.FirstAck != "" {
		r.Ack(o.FirstAck)
	}
	return func() (err error) {
		defer g.active.Add(-1)
		defer cancel()
		// A /stop during the work drops the result. A stop of the gateway drops it too,
		// because no turn starts while the gateway stops. A cancel of ctx also drops it,
		// because the caller does not wait for the result.
		keep := func() bool {
			g.mu.Lock()
			defer g.mu.Unlock()
			return !p.dropped() && !g.stopping.Load() && sctx.Err() == nil
		}
		// next runs the queue of the key in order. A panic in Run also frees the key.
		defer func() {
			g.mu.Lock()
			g.next(ctx, in.Key, g.key(in.Key))
		}()
		defer func() {
			if v := recover(); v != nil {
				name, _, _ := IsCommand(in.Text)
				g.logger().Error("gateway: the slow command panicked", "command", name, "key", in.Key, "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
				err = errSlowPanic
				// The user may have seen a first line, so the user must also see the end. A
				// stopped command sends nothing, as on the error path.
				if keep() {
					ackReply(r, o.ErrorReply(err))
				}
			}
		}()
		if err := o.Run(sctx, keep); err != nil {
			if !keep() {
				// The /stop cancel can fail the work after the last keep check. The user
				// stopped the command, so no error goes out.
				return nil
			}
			name, _, _ := IsCommand(in.Text)
			g.logger().Error("gateway: the slow command failed", "command", name, "key", in.Key, "err", err.Error())
			ackReply(r, o.ErrorReply(err))
			return err
		}
		return nil
	}
}

// busyGoalActive reports whether the session of a busy key has an active goal. sessionID
// is the session of the run, or "" when no run exists, and then the active session of key
// is read.
func (g *Gateway) busyGoalActive(ctx context.Context, key, sessionID string) bool {
	if g.Deps.Goals == nil {
		return false
	}
	if sessionID == "" {
		sess, err := g.Deps.Store.Active(ctx, key)
		if err != nil || sess == nil {
			return false
		}
		sessionID = sess.ID
	}
	st, ok, err := g.Deps.Goals.Load(ctx, sessionID)
	return err == nil && ok && st.Status == goals.StatusActive
}
