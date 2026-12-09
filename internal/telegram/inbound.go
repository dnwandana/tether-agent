package telegram

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// handleUpdate handles one update. The order is: the secret cards, the free-text answer hook, the gate, the
// authorization, and then the session key. So an unauthorized user never creates a session
// row. The gateway does not check the authorization again on the busy path, so this
// function must check it before gw.Submit. The secret cards and the converter of a rich message run first, before
// the answer hook and the gate.
func (ch *Channel) handleUpdate(ctx context.Context, gw *gateway.Gateway, u Update) {
	defer func() {
		if v := recover(); v != nil {
			ch.logger().Error("telegram: the update handler panicked", "update", u.UpdateID,
				"panic", fmt.Sprint(v), "stack", string(debug.Stack()))
		}
	}()
	if u.CallbackQuery != nil {
		cq := *u.CallbackQuery
		// The hooks of UI make the checks. NewChannel links them to callbackAuthorized and
		// callbackOwner. A nil UI gives nil hooks, so each tap is refused.
		var authFn, ownerFn func(context.Context, CallbackQuery) bool
		if ch.UI != nil {
			authFn, ownerFn = ch.UI.Authorized, ch.UI.Owner
		}
		t := newTap(ctx, ch.C, ch.logger(), gw, cq, authFn, ownerFn)
		if ch.ChatSeen != nil && cq.Message != nil && t.authorized() {
			name, exact := topicOf(*cq.Message)
			ch.ChatSeen(cq.Message.Chat, cq.Message.MessageThreadID, name, exact)
		}
		if route, ok := ch.callbackRoutes()[t.kind]; !ok || !route(ctx, t) {
			// An old or unknown button. Stop the spinner of the button.
			t.answer("")
		}
		return
	}
	if u.Message == nil {
		return
	}
	m := *u.Message
	if m.From != nil && m.From.IsBot {
		return
	}
	// A channel post gets no work, so this check comes before the converter.
	if m.Chat.Type == "channel" {
		return
	}
	// An edit of an older message is not a reply to a secret card. Take would delete that
	// message and save its text as the value.
	if ch.Secrets != nil && u.EditedMessage == nil && ch.Secrets.Take(ctx, m) {
		return
	}
	// An edit of a reply to a secret card can hold a value. It must not reach the agent.
	if u.EditedMessage != nil && isCardReply(m) {
		ch.dropCardReplyEdit(ctx, m)
		return
	}
	ch.loadRich(&m)
	n := Normalize(m)
	if n.Kind == KindChannel {
		return
	}
	s := ch.newSender(ctx, n)
	ch.logServiceEvent(ctx, m, n)
	// A live location sends an edit every few seconds. Each edit must not start a turn. The
	// first live location message is not an edit, so it gets one turn.
	if u.EditedMessage != nil && (m.Location != nil || m.Venue != nil) {
		ch.logger().Debug("telegram: message not accepted", "chat", n.ChatID, "reason", "live_location_update")
		return
	}
	// A free-text answer to the clarify tool. It comes before the gate, because the answer in a
	// group does not mention the bot. The user of the turn answers, or any owner when the turn has no user.
	if ch.UI != nil {
		if answer := ch.answerText(m); answer != "" &&
			s.auth() == AuthAllow &&
			ch.UI.TakeText(m.Chat.ID, n.ThreadID, n.UserID, s.owner(), answer) {
			return
		}
	}
	d := Gate(ch.Cfg, ch.Bot.Username, ch.Bot.ID, m, n)
	if d.Observe {
		ch.observe(ctx, gw, n, d.Text)
		return
	}
	if !d.Accept {
		// A topic service message has no content, so the gate drops it. An authorized one
		// still gives the topic name.
		if ch.ChatSeen != nil && (m.ForumTopicCreated != nil || m.ForumTopicEdited != nil) &&
			s.auth() == AuthAllow {
			name, exact := topicOf(m)
			ch.ChatSeen(m.Chat, m.MessageThreadID, name, exact)
		}
		ch.logNotAccepted(ctx, s, u, m, n, d.Reason)
		return
	}
	// This line comes before Authorize, so a debug run shows each gate decision.
	attrs := []any{"chat", n.ChatID}
	if n.ThreadID != "" {
		attrs = append(attrs, "thread", n.ThreadID)
	}
	attrs = append(attrs, "reason", d.Reason)
	ch.logger().Debug("telegram: message accepted", attrs...)
	switch s.auth() {
	case AuthIgnore:
		ch.logger().Info("telegram: message from an unauthorized user ignored", "chat", n.ChatID, "user", n.UserID)
		return
	case AuthPair:
		ch.pair(ctx, m, n)
		return
	}
	if ch.ChatSeen != nil {
		name, exact := topicOf(m)
		ch.ChatSeen(m.Chat, m.MessageThreadID, name, exact)
	}
	text := CanonicalCommand(d.Text)
	if ch.localCommand(ctx, s, m, n, text) {
		return
	}
	if m.MediaGroupID != "" {
		// An album part counts from now, also while it waits for the other parts. Each
		// part goes to exactly one flush.
		ch.inflight.Add(1)
		ch.albums.Add(m, func(msgs []Message) {
			defer ch.inflight.Add(-int64(len(msgs)))
			ch.dispatch(ctx, gw, s, n, msgs, text)
		})
		return
	}
	ch.dispatch(ctx, gw, s, n, []Message{m}, text)
}

// loadRich parses the rich content of m one time and keeps the document in m, so each later
// reader uses the same document. It runs each view here, so a converter failure shows before
// the gate. After a failure, m has no rich content.
func (ch *Channel) loadRich(m *Message) {
	m.cacheRich()
	d := richOf(*m)
	if d == nil {
		return
	}
	_ = d.Plain()
	_, _ = d.Addressing()
	_ = d.Lines(ch.Bot.Username)
	_ = d.MediaCount()
	types := d.Unknown()
	chat := strconv.FormatInt(m.Chat.ID, 10)
	switch {
	case d.Failed():
		ch.logger().Warn("telegram: the rich message cannot be read", "chat", chat)
		m.RichMessage, m.rich = nil, nil
	case len(types) > 0:
		ch.logger().Debug("telegram: the rich message has unknown types", "chat", chat, "types", strings.Join(types, ","))
	}
}

// answerText returns the text of m that can answer a free-text question of the clarify
// tool. It returns "" for a command, for a message with media, and for a message with no
// text.
func (ch *Channel) answerText(m Message) string {
	if m.Text != "" {
		if strings.HasPrefix(m.Text, "/") {
			return ""
		}
		return StripMention(m.Text, ch.Bot.Username)
	}
	if d := richOf(m); d != nil && d.HasText() && d.MediaCount() == 0 {
		t := strings.TrimSpace(d.Text(ch.Bot.Username))
		if strings.HasPrefix(t, "/") {
			return ""
		}
		return t
	}
	return ""
}

// logNotAccepted writes the line for a message that the gate did not accept. For the
// reason no_content, the line names the fields of the message that Tether Agent does not
// read. The line is at the info level only for an allowed sender, because the gate drops
// such a message before the authorization, and any person can send one.
func (ch *Channel) logNotAccepted(ctx context.Context, s *sender, u Update, m Message, n Normalized, reason string) {
	attrs := []any{"chat", n.ChatID, "reason", reason}
	level := slog.LevelDebug
	if reason == "no_content" {
		fields := slices.Clone(m.Unread)
		// m can have no rich_message after a converter failure. The update keeps it.
		if len(u.Message.RichMessage) > 0 {
			fields = append(fields, "rich_message")
			slices.Sort(fields)
		}
		if len(fields) > 0 {
			attrs = append(attrs, "fields", strings.Join(fields, ","))
			if s.auth() == AuthAllow {
				level = slog.LevelInfo
			}
		}
	}
	ch.logger().Log(ctx, level, "telegram: message not accepted", attrs...)
}

// dispatch builds the inbound message of msgs and gives it to the gateway. text is the
// gated text of the first message, without the bot mention. The message counts in
// Inflight until Submit returns. From then on, the gateway counts it.
func (ch *Channel) dispatch(ctx context.Context, gw *gateway.Gateway, s *sender, n Normalized, msgs []Message, text string) {
	ch.inflight.Add(1)
	defer ch.inflight.Add(-1)
	in := gateway.Inbound{
		Key:      ch.sessionKey(n),
		Source:   "telegram",
		ChatID:   n.ChatID,
		ThreadID: n.ThreadID,
		UserID:   n.UserID,
		SenderID: n.UserID,
		UserName: n.UserName,
		Text:     text,
		IsText:   true,
		Target:   gateway.Target{Source: "telegram", ChatID: n.ChatID, ThreadID: n.ThreadID},
	}
	in.Owner, in.Shared = ch.ownerShared(s, n)
	if ch.observeShared(n) {
		// The shared session of an observed chat holds the messages of all users. SenderID
		// keeps the sender, so a prompt of the turn binds to the sender.
		in.UserID = ""
	}
	media := hasMedia(msgs)
	_, _, isCmd := gateway.IsCommand(text)
	isCmd = isCmd && !media
	chatID := msgs[0].Chat.ID
	// The typing action shows from now until the turn of this message takes it over. It
	// also covers the download and the transcription of the media. A steer, a queued
	// message, or a command releases it when the gateway is done with the message. A built-in
	// command gets no typing action. A slash text that is not a built-in, for example a skill
	// command, becomes a turn, so it gets the typing action.
	release := func() {}
	if !isCmd || gateway.SlashCandidate(text) {
		release = ch.startTyping(ctx, chatID, n.ThreadID)
	}
	submitted := false
	defer func() {
		if !submitted {
			release()
		}
	}()
	if media {
		if ch.Inbox == nil {
			return
		}
		clean := make([]Message, len(msgs))
		for i, m := range msgs {
			m.Caption = StripMention(m.Caption, ch.Bot.Username)
			m.Text = StripMention(m.Text, ch.Bot.Username)
			clean[i] = m
		}
		t, images, files, err := ch.Inbox.BuildFor(ctx, clean, ch.Bot.Username)
		if err != nil {
			// BuildFor fails only when ctx ends, that is at a gateway stop.
			ch.dropAtStop(ctx, n, chatID, msgs[0].MessageID, err)
			return
		}
		in.Text, in.Images, in.Files, in.IsText = t, images, files, false
	}
	if ch.observeShared(n) {
		if isCmd {
			in.Text = attributedCommand(n, in.Text)
		} else {
			in.Text = attributed(n, in.Text)
		}
	}
	// The closures use copies of the route fields, so they do not keep the images and the
	// files of the message.
	key, chatTitle, userID := in.Key, msgs[0].Chat.Title, n.UserID
	threadID, isDM, msgID := n.ThreadID, n.Kind == KindDM, msgs[0].MessageID
	route := n
	route.Text = ""
	newRenderer := func() gateway.Renderer {
		r := ch.newRenderer(ctx, chatID, threadID, isDM)
		r.key, r.handoff, r.userID = key, release, userID
		r.chatTitle = chatTitle
		return r
	}
	// Submit returns when the gateway has taken the message, so the next update of the chat
	// keeps its order and does not wait for the turn.
	submitted = true
	gw.Submit(ctx, in, newRenderer, func(err error) {
		release()
		switch {
		case errors.Is(err, gateway.ErrStopping):
			ch.dropAtStop(ctx, route, chatID, msgID, err)
		case err != nil && ctx.Err() == nil:
			ch.logger().Warn("telegram: the message failed", "key", key, "err", err.Error())
		}
	})
}

// droppedAtStopText is the notice for a message that a gateway stop dropped before the
// agent got it.
const droppedAtStopText = "⚠️ Tether Agent stopped before it could read this message. Send it again."

// dropNoticeTimeout is the limit of the send of droppedAtStopText.
const dropNoticeTimeout = 3 * time.Second

// dropAtStop logs that a gateway stop dropped the message msgID, and it tells the user in
// a reply to that message. The poller saved the offset before the handler, so Telegram
// does not send the message again. ctx can be the cancelled work context, so the send has
// a context and a limit of its own.
func (ch *Channel) dropAtStop(ctx context.Context, n Normalized, chatID int64, msgID int, err error) {
	ch.logger().Warn("telegram: the gateway stops, so the message is dropped",
		"chat", n.ChatID, "message", msgID, "err", err.Error())
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dropNoticeTimeout)
	defer cancel()
	if _, err := ch.sendText(sctx, chatID, n.ThreadID, droppedAtStopText,
		sendOpts{replyTo: msgID, class: paceReply}); err != nil {
		ch.logger().Warn("telegram: cannot send the drop notice", "chat", n.ChatID, "err", err.Error())
	}
}

// observe saves an observed group message to the shared session of the chat or topic, with
// observed = 1. The agent does not answer it (gate step 10).
func (ch *Channel) observe(ctx context.Context, gw *gateway.Gateway, n Normalized, text string) {
	if strings.TrimSpace(n.Text) == "" || gw == nil || gw.Deps == nil || gw.Deps.Store == nil {
		return
	}
	st := gw.Deps.Store
	key := SessionKey(string(n.Kind), n.ChatID, n.ThreadID, "", false, false)
	sess, err := st.ActiveOrCreate(ctx, key, sessions.Session{
		Source: "telegram", ChatID: n.ChatID, ThreadID: n.ThreadID, Kind: "chat",
	})
	if err != nil {
		ch.logger().Warn("telegram: cannot save the observed message", "key", key, "err", err.Error())
		return
	}
	if _, err := st.Append(ctx, sess.ID, provider.Message{Role: provider.RoleUser, Content: text},
		sessions.MessageMeta{Observed: true}); err != nil {
		ch.logger().Warn("telegram: cannot save the observed message", "key", key, "err", err.Error())
	}
}

// pair sends the pairing code to an unknown DM user.
func (ch *Channel) pair(ctx context.Context, m Message, n Normalized) {
	if ch.Pair == nil {
		return
	}
	_, reply, err := ch.Pair.Request(ctx, "telegram", n.UserID, n.UserName)
	if err != nil && !errors.Is(err, ErrPairRateLimited) && !errors.Is(err, ErrTooManyPending) &&
		!errors.Is(err, ErrPairLockedOut) {
		ch.logger().Error("telegram: the pairing request failed", "user", n.UserID, "err", err.Error())
	}
	if reply == "" {
		return
	}
	if _, err := ch.sendText(ctx, m.Chat.ID, n.ThreadID, reply, sendOpts{class: paceReply}); err != nil {
		ch.logger().Warn("telegram: cannot send the pairing code", "user", n.UserID, "err", err.Error())
	}
}

// memberSetHomeReply refuses /sethome to a member, because the home channel gets the cron
// output.
const memberSetHomeReply = "⛔ Only the owner can use /sethome."

// localCommand runs the commands that only Telegram has: /start, /sethome, /approve, and
// /deny. /sethome, /approve, and /deny need an owner. It returns false for other text. These commands skip the gateway, so they also
// work while a run waits for an approval.
// localCommandNames are the names of the commands that localCommand runs.
var localCommandNames = map[string]bool{"start": true, "sethome": true, "approve": true, "deny": true}

func (ch *Channel) localCommand(ctx context.Context, s *sender, m Message, n Normalized, text string) bool {
	name, args, ok := gateway.IsCommand(text)
	if !ok {
		return false
	}
	send := func(s string, o sendOpts) {
		o.class = paceReply
		if _, err := ch.sendText(ctx, m.Chat.ID, n.ThreadID, s, o); err != nil {
			ch.logger().Warn("telegram: cannot send the command reply", "command", name, "err", err.Error())
		}
	}
	reply := func(s string) { send(s, sendOpts{}) }
	switch name {
	case "start":
		send(StartHelp, sendOpts{keyboard: cmdKeyboard(n.UserID, startButtons)})
	case "sethome":
		if !s.owner() {
			reply(memberSetHomeReply)
			return true
		}
		if err := SetHome(ctx, ch.DB, n.ChatID, n.ThreadID); err != nil {
			ch.logger().Error("telegram: cannot save the home channel", "err", err.Error())
			reply("⚠️ **Cannot save the home channel**\n" + gateway.EscapeMarkdown(err.Error()) + ". Try again later.")
			return true
		}
		title := m.Chat.Title
		if title == "" {
			title = n.UserName
		}
		if title == "" {
			title = n.ChatID
		}
		reply("🏠 **Home channel: " + gateway.EscapeMarkdown(title) + "**\n" +
			"Cron results and messages from other channels come to this chat.")
	case "approve", "deny":
		if !s.owner() {
			reply(notAuthorized)
			return true
		}
		reply(ch.resolveText(m.Chat.ID, n.ThreadID, name, args))
	default:
		return false
	}
	return true
}

// dropCardReplyEdit deletes an edit of a reply to a secret card. The edit is not a value for
// a card, and it never reaches the agent. The log line has no text of the message.
func (ch *Channel) dropCardReplyEdit(ctx context.Context, m Message) {
	if err := replyClient(ch.C).DeleteMessage(ctx, m.Chat.ID, m.MessageID); err != nil {
		ch.logger().Warn("telegram: cannot delete the edit of a reply to a secret card", "chat", m.Chat.ID, "err", err.Error())
		return
	}
	ch.logger().Info("telegram: an edit of a reply to a secret card was deleted", "chat", m.Chat.ID)
}

// resolveText runs the /approve or /deny text fallback for the pending approvals of the
// chat, and returns the reply (Hermes).
func (ch *Channel) resolveText(chatID int64, threadID, name, args string) string {
	fields := strings.Fields(strings.ToLower(args))
	all := false
	scope := security.ScopeOnce
	for _, f := range fields {
		switch f {
		case "all":
			all = true
		case "session", "ses":
			scope = security.ScopeSession
		case "always", "permanent", "permanently":
			scope = security.ScopeAlways
		}
	}
	if name == "deny" {
		scope = security.ScopeDeny
	}
	n, applied, waiting, taps := 0, scope, 0, 0
	if ch.UI != nil {
		n, applied, waiting, taps = ch.UI.resolveApprovals(chatID, threadID, scope, all)
	}
	return resolveReply(name, applied, n, waiting, taps)
}

// sessionKey returns the session key of a message. In a chat with observed
// context, all users share one session for the chat or the topic (Hermes).
func (ch *Channel) sessionKey(n Normalized) string {
	if ch.observeShared(n) {
		return SessionKey(string(n.Kind), n.ChatID, n.ThreadID, "", false, false)
	}
	return SessionKey(string(n.Kind), n.ChatID, n.ThreadID, n.UserID, ch.Cfg.GroupSessionsPerUser, ch.Cfg.ThreadSessionsPerUser)
}

// ownerShared computes the owner flag and the shared flag of an inbound message from n. Call it
// before the user ID of an observed chat is cleared, so an owner stays an owner there.
func (ch *Channel) ownerShared(s *sender, n Normalized) (owner, shared bool) {
	owner = s.owner()
	shared = ch.observeShared(n) ||
		IsSharedKey(string(n.Kind), n.ThreadID, n.UserID, ch.Cfg.GroupSessionsPerUser, ch.Cfg.ThreadSessionsPerUser)
	return owner, shared
}

// observeShared reports whether the group chat of n keeps observed context. Such a chat
// uses one shared session, so a later trigger from another user sees the context (Hermes
// _apply_telegram_group_observe_attribution).
func (ch *Channel) observeShared(n Normalized) bool {
	return ch.Cfg.ObserveUnmentionedGroupMessages && n.Kind == KindGroup && observeAllowed(ch.Cfg, n.ChatID)
}

// attributed returns text with the "[name|id]" line of the sender, like an observed message.
func attributed(n Normalized, text string) string {
	return attribution(n.UserName, n.UserID, text)
}

// attributedCommand returns the text of a command with the sender label and the escape on the
// args. The sender controls the args of /steer and of a skill command, so these args get the
// same label line and escape as an observed message. The command word stays first, so the
// gateway still parses the command. Other commands and a command with no args do not change.
func attributedCommand(n Normalized, text string) string {
	name, args, ok := gateway.IsCommand(text)
	if !ok || args == "" {
		return text
	}
	if name != "steer" && !gateway.SlashCandidate(text) {
		return text
	}
	return "/" + name + " " + attributed(n, args)
}

func (ch *Channel) pairApproved(ctx context.Context) func(string) bool {
	if ch.Pair == nil {
		return nil
	}
	return func(uid string) bool { return ch.Pair.IsApproved(ctx, "telegram", uid) }
}

// topicOf returns the topic name that the message m holds: the new name of a rename, the
// name of a new topic, or the name of the topic service message that m replies to. It returns
// "" when m holds no name. exact is true for a name from m itself. The service message that
// m replies to keeps the first name of the topic, also after a rename.
func topicOf(m Message) (name string, exact bool) {
	if m.ForumTopicEdited != nil && m.ForumTopicEdited.Name != "" {
		return m.ForumTopicEdited.Name, true
	}
	if m.ForumTopicCreated != nil && m.ForumTopicCreated.Name != "" {
		return m.ForumTopicCreated.Name, true
	}
	if r := m.ReplyToMessage; r != nil && r.ForumTopicCreated != nil {
		return r.ForumTopicCreated.Name, false
	}
	return "", false
}

func hasMedia(msgs []Message) bool {
	return slices.ContainsFunc(msgs, mediaPresent)
}
