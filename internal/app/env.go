package app

import (
	"context"
	"strconv"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/dashboard"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// todoItems returns the todo list of a session. A load error logs a warning and gives no
// items.
func (a *App) todoItems(ctx context.Context, sessionID string) []tools.TodoItem {
	state, err := a.todoState(ctx, sessionID)
	if err != nil {
		a.Log.Warn("todo: cannot read the session of the task list", "session", sessionID, "err", err.Error())
		return nil
	}
	items, err := tools.LoadTodos(ctx, a.Store, state.Todo, sessionID)
	if err != nil {
		a.Log.Warn("todo: cannot restore the task list from the history", "session", sessionID, "err", err.Error())
		return nil
	}
	return items
}

// todoLimits returns the limits of the todo list from todo.max_items and todo.max_item_chars.
func (a *App) todoLimits() tools.TodoLimits {
	return tools.TodoLimits{MaxItems: a.Cfg.Todo.MaxItems, MaxChars: a.Cfg.Todo.MaxItemChars}
}

// todoState returns the SessionState that holds the todo list of a session. A delegate_task
// child keeps its list in the state of its own run, not in a.states. Thus a child gets a
// new state each time: the load reads the newest stored result and adds no a.states entry.
func (a *App) todoState(ctx context.Context, sessionID string) (*tools.SessionState, error) {
	a.statesMu.Lock()
	_, ok := a.states[sessionID]
	a.statesMu.Unlock()
	if !ok {
		sess, err := a.Store.Get(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		if sess.Kind == agent.KindSubagent {
			return tools.NewSessionState(a.todoLimits()), nil
		}
	}
	return a.sessionState(sessionID), nil
}

// todoSnapshot returns the open items of the todo list for a compaction summary, or "".
func (a *App) todoSnapshot(ctx context.Context, sessionID string) string {
	return tools.FormatTodoSnapshot(a.todoItems(ctx, sessionID))
}

// todoOpen returns the open items of the todo list for the goal judge, or "".
func (a *App) todoOpen(ctx context.Context, sessionID string) string {
	return tools.FormatOpenTodos(a.todoItems(ctx, sessionID), 2000)
}

// NewEnv returns the tool context of a session on a channel. Its Session state is the same
// for a session across turns, because the read tracker of the file tools and the todo list
// live there.
// The terminal tool checks each command with the approval gate. On the CLI, the gate and
// the clarify tool ask on the terminal. On Telegram, they ask with buttons in the chat of the
// session. On the dashboard, they ask with cards on the open pages. Other channels,
// for example cron, have no prompt, so the gate blocks each
// dangerous command that needs a question.
func (a *App) NewEnv(sess *sessions.Session, channel string) *tools.Env {
	return a.NewTurnEnv(sess, channel, "")
}

// NewTurnEnv returns the tool context of a session on a channel for a turn of userID. On
// Telegram, the clarify prompt of the turn binds to userID. userID is "" for a turn with
// no user.
func (a *App) NewTurnEnv(sess *sessions.Session, channel, userID string) *tools.Env {
	env := &tools.Env{
		Channel: channel,
		WorkDir: a.WorkDir,
		DataDir: a.DataDir,
		Log:     a.Log,
		Todo:    a.todoLimits(),
	}
	env.UserID = userID
	gate := tools.GateApprover{Gate: a.Gate}
	switch {
	case channel == "cli":
		if a.CLIAsk != nil {
			gate.Prompter = a.CLIAsk
			gate.OwnerPrompter = a.CLIAsk
			env.Ask = a.CLIAsk
		}
		// gateway.Deps.Turn sends the "🔀 [i/n] tool" lines of the delegate_task children and
		// the "🔀 [agent] kind" lines of the acp_delegate tool calls through the CLI sink.
	case channel == "telegram" && sess != nil && a.Telegram != nil:
		ch := a.Telegram
		if chat, err := strconv.ParseInt(sess.ChatID, 10, 64); err == nil && ch.UI != nil {
			ui := ch.UI.For(chat, sess.ThreadID, userID)
			gate.Prompter = ui
			env.Ask = ui
			if chat > 0 {
				gate.OwnerPrompter = ui
			} else {
				gate.OwnerPrompter = &ownerPrompter{ch: ch, userID: userID, chatID: sess.ChatID, threadID: sess.ThreadID}
			}
		}
		key := sess.Key
		env.Progress = func(batch uint64, child, tool, preview string) {
			ch.Progress(key, batch, child, tool, preview)
		}
		env.ChildTime = func(batch uint64, child, tool string) func() {
			return ch.ChildTime(key, batch, child, tool)
		}
	case channel == "dashboard" && a.Dashboard != nil:
		// The dashboard has one owner, so every prompt is an owner prompt.
		cards := a.Dashboard.Cards()
		gate.Prompter, gate.OwnerPrompter, env.Ask = cards, cards, cards
		hub := a.Dashboard.Hub()
		env.Progress = func(batch uint64, child, tool, preview string) {
			hub.Publish(dashboard.Event{Name: "progress", Data: map[string]any{
				"batch": batch, "child": child, "tool": tool, "preview": a.Redactor.Redact(preview)}})
		}
	}
	env.Gate = gate
	if sess == nil {
		env.Session = tools.NewSessionState(a.todoLimits())
		return env
	}
	env.SessionID, env.SessionKey, env.Kind = sess.ID, sess.Key, sess.Kind
	env.Session = a.sessionState(sess.ID)
	return env
}

// sessionState returns the SessionState of a session. It makes the state when it is missing.
// The state is the same for a session across turns.
func (a *App) sessionState(sessionID string) *tools.SessionState {
	a.statesMu.Lock()
	defer a.statesMu.Unlock()
	s, ok := a.states[sessionID]
	if !ok {
		s = tools.NewSessionState(a.todoLimits())
		a.states[sessionID] = s
	}
	return s
}
