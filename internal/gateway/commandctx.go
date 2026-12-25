package gateway

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"

	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// CommandCtx is the context of one slash command. The commands act on Key only.
type CommandCtx struct {
	Deps *Deps
	// Key is the session key of the caller.
	Key string
	// Source is the channel of the caller: "cli", "telegram", or "dashboard". Each caller
	// sets it.
	Source string
	// Owner is true when the caller is an owner. The CLI is always the owner.
	Owner bool
	// Shared is true when all users of the chat or the topic share the session of Key.
	Shared bool
	// Session is the active session of Key. It can be nil.
	Session *sessions.Session
	// Reply sends a text to the caller.
	Reply func(text string)
	// Send sends a Reply with buttons to the caller. It is nil on a text-only channel.
	Send func(r Reply)
	// Confirm asks the caller a yes or no question. Nil means that the channel cannot ask.
	Confirm func(prompt string) bool
	Hooks   CommandHooks
	// Keep reports whether the result of a slow command is still wanted. It is false after
	// /stop, /now, or /new, and while the gateway stops. Nil means always.
	Keep func() bool
}

// Reply is one command reply with optional buttons.
type Reply struct {
	// Text is common Markdown. It is the only part that a text-only channel shows.
	Text string
	// Buttons holds rows of buttons. Button.Text is the label, and Button.Data is the action.
	Buttons [][]Button
	// Rich is optional rich-message Markdown. Text is the fallback.
	Rich string
	// Edit replaces the message of the pressed button, when there is one.
	Edit bool
	// Silent sends the message with no sound. Only Telegram uses it.
	Silent bool
}

// CommandHooks connect the commands to the run of the key. With a nil Stop, StopKeep, or
// Steer hook, the command replies NoTaskReply. With a nil Now hook, /now replies that
// nothing waits.
type CommandHooks struct {
	// Stop stops the run of the key.
	Stop func()
	// StopKeep stops the running task of the key and keeps its queue. It returns false when
	// no task runs, and the number of messages that wait. paused is true when the stop paused
	// the active goal of the session.
	StopKeep func() (stopped bool, waiting int, paused bool)
	// Steer adds guidance to the run of the key.
	Steer func(text string)
	// Now stops the task of the key and runs the waiting messages of the sender at once. A
	// turn of 0 is the current turn. It returns false when nothing waits, the number of
	// the turns that wait, and true for stopping when the gateway stops.
	Now func(turn int) (took bool, waiting int, stopping bool)
	// StartGoalTurn starts a goal turn of the key: the kick turn of a new goal, or the
	// turn of /goal resume. On a busy key, the turn waits at the end of the queue. Nil
	// starts no turn.
	StartGoalTurn func(c goals.Continuation)
	// DropGoalTurns removes the queued goal turns of the key. Nil does nothing.
	DropGoalTurns func()
	// DropGoalTurnsFor removes the queued goal turns of another key. A --session command
	// uses it for the key that owns the target session. Nil does nothing.
	DropGoalTurnsFor func(key string)
	// ArmWake arms the waker of the key for a goal that waits on a barrier. Nil does nothing.
	ArmWake func(sessionID string, st goals.State)
	// WaitShow returns the card of the limit wait of the key. ok is false when no wait
	// exists. Nil counts as no wait. In the three hooks below, an empty ref names the wait of
	// the key, false means that no such wait exists, and nil counts as false.
	WaitShow func(ctx context.Context) (Reply, bool)
	// WaitCancel ends the wait and stops its continuation.
	WaitCancel func(ctx context.Context, ref string) bool
	// WaitNow tries the task again before the planned time.
	WaitNow func(ctx context.Context, ref string) bool
	// WaitOK starts a wait that stopped and asked the owner.
	WaitOK func(ctx context.Context, ref string) bool
}

// Command is one slash command.
type Command struct {
	Name, Help string
	Run        func(ctx context.Context, c *CommandCtx, args string) error
	// WhileBusy lets the command run while the key has a turn or a queue. A command that
	// can change the session of the turn must not set it (Hermes). /new and /reset set it,
	// because they stop the run first.
	WhileBusy bool
	// StopsKey makes the command stop the run of the key and drop its queue before it runs.
	// /new and /reset set it.
	StopsKey bool
	// BusyOK lets the command run while the key is busy when it returns true for the
	// arguments. c.Session is the session of the running turn. Nil means never.
	BusyOK func(c *CommandCtx, args string) bool
	// BusyCheck runs on a busy key before a WhileBusy command. It returns true to refuse
	// the arguments with the Reply. Nil means no check.
	BusyCheck func(c *CommandCtx, args string) (Reply, bool)
	// SlowPath returns the options of a slow form of the command. True makes the command
	// run through slowRest with those options. Nil means no slow form.
	SlowPath func(c *CommandCtx, args string) (slowOpts, bool)
	// Slow makes the command take its key and run in the rest of Submit, when it returns
	// true for the arguments. The poll worker of the chat is then free at once. Nil means
	// never slow.
	Slow func(args string) bool
	// MemberOK lets a member run the command. A command without it is owner-only.
	MemberOK bool
	// MemberOwnSession lets a member run the command only in a session of its own, not in a
	// shared session.
	MemberOwnSession bool
}

var (
	commandsMu sync.RWMutex
	commands   = map[string]Command{}
)

// Register adds cmd to the command table. A command with the same name replaces the old one.
func Register(cmd Command) {
	commandsMu.Lock()
	defer commandsMu.Unlock()
	commands[cmd.Name] = cmd
}

// Unregister removes the command name from the command table. Tests use it to restore the
// table after a test that registers a command.
func Unregister(name string) {
	commandsMu.Lock()
	defer commandsMu.Unlock()
	delete(commands, name)
}

// Commands returns a copy of the command table.
func Commands() map[string]Command {
	commandsMu.RLock()
	defer commandsMu.RUnlock()
	out := make(map[string]Command, len(commands))
	maps.Copy(out, commands)
	return out
}

func lookupCommand(name string) (Command, bool) {
	commandsMu.RLock()
	defer commandsMu.RUnlock()
	c, ok := commands[name]
	return c, ok
}

// IsCommand splits a slash command into its name and its arguments. It removes the bot
// name of "/cmd@bot". The name is in lower case. A text such as "/etc/hosts" is not a
// command, because a name has only letters, digits, "_", and "-".
func IsCommand(text string) (name, args string, ok bool) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "/") {
		return "", "", false
	}
	head, rest, _ := strings.Cut(text[1:], " ")
	if i := strings.IndexAny(head, "\n\t"); i >= 0 {
		rest = head[i+1:] + " " + rest
		head = head[:i]
	}
	head, _, _ = strings.Cut(head, "@")
	if head == "" {
		return "", "", false
	}
	for _, r := range head {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return "", "", false
		}
	}
	return strings.ToLower(head), strings.TrimSpace(rest), true
}

// store returns the session store of the command.
func (c *CommandCtx) store() *sessions.Store { return c.Deps.Store }

// kept reports whether the result of the command is still wanted. It is true when Keep is nil.
func (c *CommandCtx) kept() bool { return c.Keep == nil || c.Keep() }

// reply sends a formatted text to the caller. It sends nothing when the result is not kept.
func (c *CommandCtx) reply(format string, args ...any) {
	if c.Reply != nil && c.kept() {
		c.Reply(fmt.Sprintf(format, args...))
	}
}

// interactive reports whether the channel of the caller shows buttons.
func (c *CommandCtx) interactive() bool { return c.Send != nil }

// channel returns Source, the channel of the caller.
func (c *CommandCtx) channel() string { return c.Source }

// send sends r with its buttons. A text-only channel gets r.Text only. It sends nothing when
// the result is not kept.
func (c *CommandCtx) send(r Reply) {
	if !c.kept() {
		return
	}
	switch {
	case c.Send != nil:
		c.Send(r)
	case c.Reply != nil:
		c.Reply(r.Text)
	}
}

// current returns the session of the key. It creates one when the key has none.
func (c *CommandCtx) current(ctx context.Context) (*sessions.Session, error) {
	if c.Session != nil {
		return c.Session, nil
	}
	s, err := c.store().ActiveOrCreate(ctx, c.Key, sessionTemplate(c.Key, nil))
	if err != nil {
		return nil, err
	}
	c.Session = s
	return s, nil
}

// owned returns the session with the id when it belongs to the key of the caller. For a
// session that does not exist or that belongs to another key, the error is a
// notFoundError, and its text is the reply to send.
func (c *CommandCtx) owned(ctx context.Context, id string) (*sessions.Session, error) {
	s, err := c.store().Get(ctx, id)
	if errors.Is(err, sessions.ErrNotFound) || err == nil && s.Key != c.Key {
		return nil, notFoundError{id: id}
	}
	return s, err
}

// notFoundError tells that this chat has no session with the id.
type notFoundError struct{ id string }

func (e notFoundError) Error() string { return notFoundText(e.id) }

// notFoundText returns the reply for a session ID that this chat does not have. The reply
// shows the ID, because the sender typed it.
func notFoundText(id string) string {
	return fmt.Sprintf("⚠️ **Session not found**\nThis chat has no session `%s`. Send /sessions to see your sessions.", id)
}

// ownedOrReply returns the session with the id, like owned. When this chat has no such
// session, it sends the not-found reply and returns nil and no error.
func (c *CommandCtx) ownedOrReply(ctx context.Context, id string) (*sessions.Session, error) {
	s, err := c.owned(ctx, id)
	if nf, ok := errors.AsType[notFoundError](err); ok {
		c.send(Reply{Text: nf.Error()})
		return nil, nil
	}
	return s, err
}

// forkFromUsage is the reply to /fork from with no valid session id.
const forkFromUsage = "🍴 **Fork from which session?**\nSend `/fork from <id> [title]`."

// sessionArg reads a leading session id of args when c.Source is "dashboard". It
// returns ok false and args unchanged on another source, or when the first word is not
// a session id. For an id of another key, it sends the not-found reply and returns a
// nil session with ok true.
func (c *CommandCtx) sessionArg(ctx context.Context, args string) (s *sessions.Session, rest string, ok bool, err error) {
	fields := strings.Fields(args)
	if c.Source != "dashboard" || len(fields) == 0 || !isSessionID(fields[0]) {
		return nil, args, false, nil
	}
	s, err = c.ownedOrReply(ctx, fields[0])
	return s, strings.Join(fields[1:], " "), true, err
}

// busyOtherSession reports whether args start with the id of a session that is not the
// session of the running turn. Only the dashboard takes an id, so other sources get false.
func busyOtherSession(c *CommandCtx, args string) bool {
	f := strings.Fields(args)
	return c.Source == "dashboard" && len(f) > 0 && isSessionID(f[0]) &&
		(c.Session == nil || !strings.EqualFold(f[0], c.Session.ID))
}

// messageCount returns the number of messages of the session with the id.
func (c *CommandCtx) messageCount(ctx context.Context, id string) (int, error) {
	return c.store().CountMessages(ctx, id)
}

// sessionTemplate returns the fields of a new session for key, copied from old when it
// is set. The source is the part of the key before the first ":".
func sessionTemplate(key string, old *sessions.Session) sessions.Session {
	if old != nil {
		return sessions.Session{Source: old.Source, ChatID: old.ChatID, ThreadID: old.ThreadID, UserID: old.UserID, Kind: "chat"}
	}
	src, _, _ := strings.Cut(key, ":")
	return sessions.Session{Source: src, Kind: "chat"}
}
