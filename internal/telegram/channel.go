package telegram

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/media"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// The kv keys of the home channel.
const (
	homeChatKey   = "telegram.home_chat"
	homeThreadKey = "telegram.home_thread"
)

// typingEvery is the time between two typing actions. Telegram shows the action for
// about 5 s.
const typingEvery = 4 * time.Second

// StartHelp is the reply to /start for a user who may use the bot.
const StartHelp = "👋 **Tether Agent is ready**\nSend a message to start a conversation.\n\n" +
	"/new · start a new session\n/sessions · see your sessions\n/stop · stop the current task\n/help · see all commands"

// startButtons are the buttons of the /start reply.
var startButtons = [][]gateway.Button{{
	{Text: "📋 Sessions", Data: "/sessions"},
	{Text: "🧠 Model", Data: "/model"},
	{Text: "📊 Usage", Data: "/usage"},
}}

// noPendingApproval is the reply to /approve and /deny when no command waits. It is a
// Tether Agent text.
const noPendingApproval = "💤 **No command waits for approval**"

// Channel is the Telegram channel of the gateway. It implements
// gateway.Channel with the name "telegram".
type Channel struct {
	Cfg   config.TelegramConfig
	C     *Client
	DB    *db.DB
	Pair  *Pairing
	Inbox *Inbox
	Out   *Sender
	// Media decides which local files of an answer go to the chat (MEDIA tags and bare
	// paths). Nil sends no such file.
	Media *media.Policy
	// ToolPreviewChars is the preview limit of the tool status lines (agent.tool_preview_chars).
	// Cfg holds only the telegram block, so the app sets this field. 0 uses 40.
	ToolPreviewChars int
	// Bot is the bot user from getMe.
	Bot User
	Log *slog.Logger
	// UI holds the approval buttons and the clarify prompts. Nil means that no prompt is
	// shown.
	UI *Interactions
	// CronChats returns the Telegram chat ids of all cron jobs. The migration log uses it to
	// find the old chat id in the cron jobs. Nil skips this check.
	CronChats func(ctx context.Context) ([]string, error)
	// Secrets sends the secret cards and takes the replies. Nil takes no reply.
	Secrets *SecretCards
	// SaveSecret saves a value that the owner gives to a secret card. Run gives it to Secrets.
	SaveSecret func(name, value string) error
	// Outbound masks the sensitive data of a send to a chat that is not private. It returns
	// the masked text and the findings. sessionID gives the handle values of the session, and
	// it can be "". Nil scans nothing.
	Outbound func(sessionID string, chatID int64, text string) (masked string, findings []security.Finding)
	// PrivateChat reports whether a chat stays with the owner. Nil counts no chat as private,
	// so each send is scanned when Outbound is set.
	PrivateChat func(chatID int64) bool
	// Partial returns the byte length of the longest suffix of a tail that is the start of a
	// known exact value. The streamed answer holds such a tail until the value is complete.
	// Nil holds no partial value.
	Partial func(tail string) int
	// Redact masks the known secrets in a text. The output lines of a long terminal call go
	// through it before they show in the status message. Nil shows the elapsed time of the
	// call but no output line.
	Redact func(string) string
	// Held keeps the original of a masked answer for the "post the full answer" button. Run
	// sets a new store when it is nil. Nil sends no owner note.
	Held *HeldOriginals
	// HeldCards posts the owner cards of held sends and handles their buttons. Nil makes
	// each tap on such a button answer that the card is resolved.
	HeldCards *HeldCards

	// ChatSeen gets the chat, the thread id, and the topic name of each authorized message and
	// of each authorized button press that has a message. topic is "" when the update holds no
	// name. exact is true when the message itself creates or renames the topic. A name from
	// the message that it replies to can be the old name of a renamed topic. Nil makes no call.
	ChatSeen func(chat Chat, threadID int, topic string, exact bool)

	// SignInHours is the life of a dashboard session in hours. When it is more than 0, the Allow
	// button of a sign-in card shows it.
	SignInHours int

	// signIns holds the open dashboard sign-in cards by id. signInMu guards it.
	signInMu sync.Mutex
	signIns  map[string]*signInCard

	// turnCtx is the context of the update handlers and the turns. Nil uses the context of
	// Run. SetTurnContext sets it.
	turnCtx context.Context

	// typingEvery is the time between two typing actions. Zero uses 4 s. Tests change it.
	typingEvery time.Duration

	albums AlbumBuffer

	typingMu sync.Mutex
	typing   map[string]*typingLoop

	// active holds the renderer of the running turn of each session key, for Progress.
	activeMu sync.Mutex
	active   map[string]*tgRenderer

	// richFailed is set at the first failed rich message. Later failures log at the debug
	// level.
	richFailed atomic.Bool

	// gw is the gateway that Run got. RefreshCommands reads it. Nil before Run.
	gw *gateway.Gateway

	// memberMu guards memberSeen, the result of ChatHasMember for each chat.
	memberMu   sync.Mutex
	memberSeen map[int64]memberCheck

	// inflight counts the inbound messages that the channel received and did not submit to
	// the gateway yet: an update that waits in the queue of its chat or that its handler
	// prepares, for example a voice note in speech to text, and an album part that waits for
	// the other parts.
	inflight atomic.Int64
}

var _ gateway.Channel = (*Channel)(nil)

var _ gateway.InflightChannel = (*Channel)(nil)

// Name returns "telegram".
func (ch *Channel) Name() string { return "telegram" }

// Inflight returns the number of inbound messages that the channel received and did not
// submit to the gateway yet. The stop drain of the gateway waits for them.
func (ch *Channel) Inflight() int { return int(ch.inflight.Load()) }

// Run registers the bot commands and polls for updates until ctx ends.
func (ch *Channel) Run(ctx context.Context, gw *gateway.Gateway) error {
	if ch.UI != nil && ch.UI.Authorized == nil {
		ch.UI.Authorized = ch.callbackAuthorized
	}
	if ch.UI != nil && ch.UI.Mask == nil {
		ch.UI.Mask = ch.maskText
	}
	if ch.UI != nil && ch.UI.Owner == nil {
		ch.UI.Owner = ch.callbackOwner
	}
	if ch.Secrets != nil && ch.Secrets.Save == nil {
		ch.Secrets.Save = ch.SaveSecret
	}
	// The store is in memory only, so each channel gets one. Without it, a masked answer
	// gives the owner no note and no button to post the full answer.
	if ch.Held == nil {
		ch.Held = &HeldOriginals{}
	}
	ch.albums.Wait = ch.albumWait()
	ch.gw = gw
	p := ch.poller()
	go ch.registerMenu(ctx, p, gw)
	ch.logger().Info("telegram channel started", "bot", ch.Bot.Username)
	return p.Run(ctx, func(ctx context.Context, u Update) { ch.handleUpdate(ctx, gw, u) })
}

// albumWait returns telegram.album_wait_s as a duration.
func (ch *Channel) albumWait() time.Duration { return secondsFloat(ch.Cfg.AlbumWaitS) }

// statusInterval returns telegram.status_interval_s as a duration.
func (ch *Channel) statusInterval() time.Duration { return secondsFloat(ch.Cfg.StatusIntervalS) }

// secondsFloat converts a number of seconds to a duration. A value of 0 or less gives 0.
func secondsFloat(f float64) time.Duration {
	if f <= 0 {
		return 0
	}
	return time.Duration(f * float64(time.Second))
}

// registerMenu sets the bot menu with the skill commands of the telegram channel. Run calls
// it in a goroutine, because the skill load reads the skill folders and must not delay the
// first poll.
func (ch *Channel) registerMenu(ctx context.Context, p *Poller, gw *gateway.Gateway) {
	// A stop of the gateway cancels ctx while the call runs. That error is not a fault.
	if err := ch.setMenu(ctx, p, gw); err != nil && ctx.Err() == nil {
		ch.logger().Warn("telegram: cannot register the bot commands", "err", err.Error())
	}
}

// setMenu sets the bot menu with the built-in commands and the skill commands of gw. gw can
// be nil. It returns the error of Poller.RegisterCommands.
func (ch *Channel) setMenu(ctx context.Context, p *Poller, gw *gateway.Gateway) error {
	var cmds []gateway.SkillCommand
	if gw != nil && gw.Deps != nil {
		cmds = gw.Deps.SkillCommandsFor("telegram")
	}
	if ch.Secrets != nil {
		ch.Secrets.setSkillCommands(cmds)
	}
	return p.RegisterCommands(ctx, cmds)
}

// RefreshCommands sets the bot menu again, for example after a skill change. Before Run, the
// menu gets the built-in commands only.
func (ch *Channel) RefreshCommands(ctx context.Context) error {
	return ch.setMenu(ctx, ch.poller(), ch.gw)
}

// errNoOwnerChat is the error of a card send when no owner chat exists.
var errNoOwnerChat = errors.New("telegram: no owner chat for the card; set a home channel or allowed_users")

// SendOwnerReply sends r with its buttons to the home chat of the owner. The send has no
// turn, so it uses the default send class.
func (ch *Channel) SendOwnerReply(ctx context.Context, r gateway.Reply) error {
	chatID, ok := ch.HomeOwnerChat(ctx)
	if !ok {
		return errNoOwnerChat
	}
	kb := cmdKeyboard(strconv.FormatInt(chatID, 10), r.Buttons)
	_, err := ch.sendText(ctx, chatID, "", r.Text, sendOpts{keyboard: kb})
	return err
}

// SendPrivateReply sends r with its buttons to the private chat of the owner. userID is the
// user of the turn, or "". The send answers the owner, so it uses the reply class. A reply
// with Silent set goes out with no sound.
func (ch *Channel) SendPrivateReply(ctx context.Context, userID string, r gateway.Reply) error {
	chatID, ok := ch.OwnerChat(ctx, userID)
	if !ok {
		return errNoOwnerChat
	}
	// The buttons belong to the user of the private chat that gets the card. In a private chat
	// the user id is the chat id. When userID is not an owner, the card goes to the home owner
	// chat, and the owner of that chat must be able to press the buttons.
	user := strconv.FormatInt(chatID, 10)
	_, err := ch.sendText(ctx, chatID, "", r.Text, sendOpts{keyboard: cmdKeyboard(user, r.Buttons), class: paceReply, noSound: r.Silent})
	return err
}

// memberCheckTTL is the time that ChatHasMember keeps the result of a chat.
const memberCheckTTL = 10 * time.Minute

// memberCheck is the kept result of ChatHasMember for one chat.
type memberCheck struct {
	at  time.Time
	has bool
}

// ChatHasMember reports whether a chat has a user who is not an owner. The count of the
// users of the chat is used, because a text in the chat reaches each user. An API error gives
// true, because the safe place for a card is the private chat.
func (ch *Channel) ChatHasMember(ctx context.Context, chatID int64) bool {
	if chatID > 0 {
		return false
	}
	allowed, group := trimmed(ch.Cfg.AllowedUsers), trimmed(ch.Cfg.GroupAllowedUsers)
	if ch.Cfg.AllowAllUsers || slices.Contains(allowed, "*") || slices.Contains(group, "*") {
		return false
	}
	ch.memberMu.Lock()
	seen, ok := ch.memberSeen[chatID]
	ch.memberMu.Unlock()
	if ok && time.Since(seen.at) < memberCheckTTL {
		return seen.has
	}
	has := ch.countMember(ctx, chatID, allowed, group)
	ch.memberMu.Lock()
	if ch.memberSeen == nil {
		ch.memberSeen = map[int64]memberCheck{}
	}
	ch.memberSeen[chatID] = memberCheck{at: time.Now(), has: has}
	ch.memberMu.Unlock()
	return has
}

// countMember asks the Bot API for the users of a chat and the owners among them.
func (ch *Channel) countMember(ctx context.Context, chatID int64, allowed, group []string) bool {
	var n int
	if err := ch.C.Call(ctx, "getChatMemberCount", map[string]any{"chat_id": chatID}, &n); err != nil {
		ch.logger().Debug("telegram: cannot count the chat members", "chat", chatID, "err", err.Error())
		return true
	}
	var owners []int64
	add := func(id int64) {
		if id > 0 && !slices.Contains(owners, id) {
			owners = append(owners, id)
		}
	}
	for _, s := range slices.Concat(allowed, group) {
		if id, err := strconv.ParseInt(s, 10, 64); err == nil {
			add(id)
		}
	}
	for _, id := range ch.pairedUserIDs(ctx) {
		add(id)
	}
	inChat := 0
	for _, id := range owners {
		var m struct {
			Status   string `json:"status"`
			IsMember bool   `json:"is_member"`
		}
		err := ch.C.Call(ctx, "getChatMember", map[string]any{"chat_id": chatID, "user_id": id}, &m)
		if err != nil {
			ch.logger().Debug("telegram: cannot read a chat member", "chat", chatID, "err", err.Error())
			return true
		}
		switch m.Status {
		case "creator", "administrator", "member":
			inChat++
		case "restricted":
			if m.IsMember {
				inChat++
			}
		}
	}
	// n - 1 leaves out the bot.
	return n-1 > inChat
}

// SetTurnContext sets the context of the update handlers and the turns. Then the context
// of Run stops only the poll, and the running turns can end at a gateway stop. Call it
// before Run.
func (ch *Channel) SetTurnContext(ctx context.Context) { ch.turnCtx = ctx }

// poller returns the poller of Run.
func (ch *Channel) poller() *Poller {
	return &Poller{C: ch.C, DB: ch.DB, Log: ch.Log, HandleCtx: ch.turnCtx, Inflight: &ch.inflight,
		MenuMax: ch.Cfg.MenuMaxCommands}
}

// Send sends a message to a chat, for cron delivery and other sends with no turn. The text
// is converted to MarkdownV2 and split at the message limit. The MEDIA files of the text and
// msg.Files go after the text.
func (ch *Channel) Send(ctx context.Context, to gateway.Target, msg gateway.Outbound) error {
	chatID, err := strconv.ParseInt(to.ChatID, 10, 64)
	if err != nil {
		return fmt.Errorf("telegram send: the chat id %q is not a number", to.ChatID)
	}
	// msg.Files come from the code, not from the model, so the media policy does not check
	// them.
	text, files := ch.Media.ExtractMedia(msg.Text)
	// note sends the owner note of a masked send. It runs only after a send with no error,
	// because a note for a message that never went out gives a false "post" button.
	note := func() {}
	if !msg.Raw && ch.scans(chatID) {
		original := text
		var found []security.Finding
		text, found = ch.Outbound("", chatID, original)
		var held []string
		files, held = ch.heldByScan("", chatID, files)
		if len(held) > 0 {
			ch.logger().Info("telegram: files with sensitive data are not sent", "chat", chatID, "files", held)
		}
		note = func() { ch.noteOwner(ctx, "", chatID, to.ThreadID, "", original, found, held, msg.NoSound) }
	}
	for _, f := range msg.Files {
		files = append(files, media.OutFile{Path: f, Kind: media.SendKind(f)})
	}
	opts := sendOpts{keyboard: keyboardMarkup(msg.Keyboard), noSound: msg.NoSound}
	if id, err := strconv.Atoi(msg.ReplyTo); err == nil && id > 0 {
		opts.replyTo = id
	}
	var errs []error
	if strings.TrimSpace(text) != "" {
		if _, err := ch.sendText(ctx, chatID, to.ThreadID, text, opts); err != nil {
			errs = append(errs, err)
		}
	}
	if len(files) > 0 && ch.Out != nil {
		if err := ch.Out.SendFilesOpts(ctx, chatID, to.ThreadID, files, FileOpts{NoSound: msg.NoSound}); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	note()
	return nil
}

// scans reports whether a send to chatID goes through the outbound scan.
func (ch *Channel) scans(chatID int64) bool {
	if ch.Outbound == nil {
		return false
	}
	return ch.PrivateChat == nil || !ch.PrivateChat(chatID)
}

// maskText returns text with each finding replaced by its label when chatID is not private.
func (ch *Channel) maskText(chatID int64, text string) string {
	if !ch.scans(chatID) {
		return text
	}
	masked, _ := ch.Outbound("", chatID, text)
	return masked
}

// scanFileLimit is the largest text file that the outbound scan reads.
const scanFileLimit = 1 << 20

// heldByScan splits files into the files to send and the files with a finding. A text file of
// at most 1 MB is scanned by content, each other file by its base name.
func (ch *Channel) heldByScan(sessionID string, chatID int64, files []media.OutFile) (send []media.OutFile, held []string) {
	if !ch.scans(chatID) {
		return files, nil
	}
	for _, f := range files {
		text := filepath.Base(f.Path)
		if b, ok := readScanText(f.Path); ok {
			text = b
		}
		if _, found := ch.Outbound(sessionID, chatID, text); len(found) > 0 {
			held = append(held, f.Path)
			continue
		}
		send = append(send, f)
	}
	return send, held
}

// readScanText returns the content of a text file: valid UTF-8, no NUL byte, at most 1 MB.
func readScanText(path string) (string, bool) {
	fh, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer fh.Close()
	b, err := io.ReadAll(io.LimitReader(fh, scanFileLimit+1))
	if err != nil || len(b) > scanFileLimit || !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
		return "", false
	}
	return string(b), true
}

// SendNotice sends a goal notice that has no turn, for example a restart pause or a
// wake. The text is common Markdown. The buttons are command buttons for the user of
// the session, so only that user can tap them. A session with no user ID gets no
// buttons.
func (ch *Channel) SendNotice(ctx context.Context, key string, sess *sessions.Session, r gateway.Reply) error {
	if sess == nil {
		return fmt.Errorf("telegram notice for key %s: no session", key)
	}
	chatID, err := strconv.ParseInt(sess.ChatID, 10, 64)
	if err != nil {
		return fmt.Errorf("telegram notice: the chat id %q is not a number", sess.ChatID)
	}
	// Send puts the raw action into a button, and commandCallback refuses data with no
	// "cmd:" head. So a notice uses cmdKeyboard and not Send.
	_, err = ch.sendText(ctx, chatID, sess.ThreadID, r.Text, sendOpts{keyboard: cmdKeyboard(sess.UserID, r.Buttons)})
	return err
}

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
		if cq := u.CallbackQuery; ch.ChatSeen != nil && cq.Message != nil && ch.callbackAuthorized(ctx, *cq) {
			name, exact := topicOf(*cq.Message)
			ch.ChatSeen(cq.Message.Chat, cq.Message.MessageThreadID, name, exact)
		}
		if strings.HasPrefix(u.CallbackQuery.Data, cmdPrefix+":") {
			ch.commandCallback(ctx, gw, *u.CallbackQuery)
			return
		}
		if ch.outboundCallback(ctx, *u.CallbackQuery) || ch.heldCallback(ctx, *u.CallbackQuery) ||
			ch.signInCallback(ctx, *u.CallbackQuery) {
			return
		}
		if ch.UI == nil || !ch.UI.HandleCallback(ctx, *u.CallbackQuery) {
			// An old or unknown button. Stop the spinner of the button.
			_ = ch.C.AnswerCallbackQuery(ctx, u.CallbackQuery.ID, "", false)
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
			Authorize(ch.Cfg, n, ch.pairApproved(ctx)) == AuthAllow &&
			ch.UI.TakeText(m.Chat.ID, n.ThreadID, n.UserID, IsOwner(ch.Cfg, n, ch.pairApproved(ctx)), answer) {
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
			Authorize(ch.Cfg, n, ch.pairApproved(ctx)) == AuthAllow {
			name, exact := topicOf(m)
			ch.ChatSeen(m.Chat, m.MessageThreadID, name, exact)
		}
		ch.logNotAccepted(ctx, u, m, n, d.Reason)
		return
	}
	// This line comes before Authorize, so a debug run shows each gate decision.
	attrs := []any{"chat", n.ChatID}
	if n.ThreadID != "" {
		attrs = append(attrs, "thread", n.ThreadID)
	}
	attrs = append(attrs, "reason", d.Reason)
	ch.logger().Debug("telegram: message accepted", attrs...)
	switch Authorize(ch.Cfg, n, ch.pairApproved(ctx)) {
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
	if ch.localCommand(ctx, m, n, text) {
		return
	}
	if m.MediaGroupID != "" {
		// An album part counts from now, also while it waits for the other parts. Each
		// part goes to exactly one flush.
		ch.inflight.Add(1)
		ch.albums.Add(m, func(msgs []Message) {
			defer ch.inflight.Add(-int64(len(msgs)))
			ch.dispatch(ctx, gw, n, msgs, text)
		})
		return
	}
	ch.dispatch(ctx, gw, n, []Message{m}, text)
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
func (ch *Channel) logNotAccepted(ctx context.Context, u Update, m Message, n Normalized, reason string) {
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
			if Authorize(ch.Cfg, n, ch.pairApproved(ctx)) == AuthAllow {
				level = slog.LevelInfo
			}
		}
	}
	ch.logger().Log(ctx, level, "telegram: message not accepted", attrs...)
}

// logServiceEvent writes one log line for a service event that concerns the bot. It changes
// no state except the /mode rows of the chat that moves, because only Telegram sends a
// migration message, and only in the chat that moves. Any person can add the bot to a group
// and send the other events, so they only log. handleUpdate always goes on to Gate after it, and Gate drops the event as
// no_content. A message with MigrateFromChatID writes no line, because the
// MigrateToChatID message gives the same facts.
func (ch *Channel) logServiceEvent(ctx context.Context, m Message, n Normalized) {
	switch {
	case m.MigrateToChatID != 0:
		newID := strconv.FormatInt(m.MigrateToChatID, 10)
		if places := ch.oldIDPlaces(ctx, n.ChatID); len(places) > 0 {
			ch.logger().Warn("telegram: the group chat moved to a new chat id. Put the new id in the config.",
				"old_chat", n.ChatID, "new_chat", newID, "old_id_in", strings.Join(places, ", "))
		} else {
			ch.logger().Info("telegram: the group chat moved to a new chat id",
				"old_chat", n.ChatID, "new_chat", newID)
		}
		ch.moveChatModes(ctx, n.ChatID, newID)
	case slices.ContainsFunc(m.NewChatMembers, func(u User) bool { return u.ID == ch.Bot.ID }):
		ch.logger().Info("telegram: the bot was added to a group",
			"chat", n.ChatID, "title", m.Chat.Title, "by", n.UserID)
	case m.LeftChatMember != nil && m.LeftChatMember.ID == ch.Bot.ID:
		ch.logger().Info("telegram: the bot was removed from a group",
			"chat", n.ChatID, "title", m.Chat.Title, "by", n.UserID)
	}
}

// oldIDPlaces returns the names of the places that hold oldID, in a fixed order. The
// operator must put the new chat id in each of these places after a migration.
func (ch *Channel) oldIDPlaces(ctx context.Context, oldID string) []string {
	var places []string
	for _, l := range []struct {
		name string
		list []string
	}{
		{"allowed_chats", ch.Cfg.AllowedChats},
		{"free_response_chats", ch.Cfg.FreeResponseChats},
		{"group_allowed_chats", ch.Cfg.GroupAllowedChats},
	} {
		if inList(l.list, oldID) {
			places = append(places, l.name)
		}
	}
	if strings.TrimSpace(ch.Cfg.HomeChat) == oldID {
		places = append(places, "home_chat")
	}
	if ch.DB != nil {
		if chat, ok, err := ch.DB.KVGet(ctx, homeChatKey); err == nil && ok && chat == oldID {
			places = append(places, "home channel")
		}
	}
	if ch.CronChats != nil {
		if chats, err := ch.CronChats(ctx); err == nil && slices.Contains(chats, oldID) {
			places = append(places, "cron jobs")
		}
	}
	return places
}

// moveChatModes moves the chat_modes rows of the old chat id to the new chat id. A row of the
// new chat stays when it has the same thread, because it is newer. A failed statement writes
// a warning and stops the move.
func (ch *Channel) moveChatModes(ctx context.Context, oldID, newID string) {
	if ch.DB == nil {
		return
	}
	oldPrefix := "telegram:" + oldID + ":"
	newPrefix := "telegram:" + newID + ":"
	res, err := ch.DB.ExecContext(ctx,
		"UPDATE OR IGNORE chat_modes SET scope = ? || substr(scope, ?) WHERE substr(scope, 1, ?) = ?",
		newPrefix, len(oldPrefix)+1, len(oldPrefix), oldPrefix)
	if err == nil {
		var n int64
		n, _ = res.RowsAffected()
		_, err = ch.DB.ExecContext(ctx,
			"DELETE FROM chat_modes WHERE substr(scope, 1, ?) = ?", len(oldPrefix), oldPrefix)
		if err == nil {
			if n > 0 {
				ch.logger().Info("telegram: the chat modes now use the new chat id",
					"old_chat", oldID, "new_chat", newID, "rows", n)
			}
			return
		}
	}
	ch.logger().Warn("telegram: cannot move the chat modes to the new chat id",
		"old_chat", oldID, "new_chat", newID, "err", err.Error())
}

// dispatch builds the inbound message of msgs and gives it to the gateway. text is the
// gated text of the first message, without the bot mention. The message counts in
// Inflight until Submit returns. From then on, the gateway counts it.
func (ch *Channel) dispatch(ctx context.Context, gw *gateway.Gateway, n Normalized, msgs []Message, text string) {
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
	in.Owner, in.Shared = ch.ownerShared(ctx, n)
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
	newRenderer := func() gateway.Renderer {
		r := ch.newRenderer(ctx, chatID, n.ThreadID, n.Kind == KindDM)
		r.key, r.handoff, r.userID = in.Key, release, n.UserID
		r.chatTitle = msgs[0].Chat.Title
		return r
	}
	// Submit returns when the gateway has taken the message, so the next update of the chat
	// keeps its order and does not wait for the turn.
	submitted = true
	gw.Submit(ctx, in, newRenderer, func(err error) {
		release()
		switch {
		case errors.Is(err, gateway.ErrStopping):
			ch.dropAtStop(ctx, n, chatID, msgs[0].MessageID, err)
		case err != nil && ctx.Err() == nil:
			ch.logger().Warn("telegram: the message failed", "key", in.Key, "err", err.Error())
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

func (ch *Channel) localCommand(ctx context.Context, m Message, n Normalized, text string) bool {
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
	owner := IsOwner(ch.Cfg, n, ch.pairApproved(ctx))
	switch name {
	case "start":
		send(StartHelp, sendOpts{keyboard: cmdKeyboard(n.UserID, startButtons)})
	case "sethome":
		if !owner {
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
		if !owner {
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
	n, applied, waiting := 0, scope, 0
	if ch.UI != nil {
		n, applied, waiting = ch.UI.resolveApprovals(chatID, threadID, scope, all)
	}
	return resolveReply(name, applied, n, waiting)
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
func (ch *Channel) ownerShared(ctx context.Context, n Normalized) (owner, shared bool) {
	owner = IsOwner(ch.Cfg, n, ch.pairApproved(ctx))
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

// commandCallback runs the action of a command button. The action goes through the gateway
// like a typed command, so the busy rule and the ownership check apply. Only the user who
// sent the command that made the button can tap it.
func (ch *Channel) commandCallback(ctx context.Context, gw *gateway.Gateway, cq CallbackQuery) {
	answer := func(text string) {
		if err := ch.C.AnswerCallbackQuery(ctx, cq.ID, text, false); err != nil {
			ch.logger().Debug("telegram: cannot answer the button press", "err", err.Error())
		}
	}
	user, action, ok := decodeCmd(cq.Data)
	if ok && action != "·" && action != "cancel" {
		_, _, ok = gateway.IsCommand(action)
	}
	if !ok || cq.Message == nil {
		answer(invalidCallback)
		return
	}
	if !ch.callbackAuthorized(ctx, cq) {
		answer(notAuthorized)
		return
	}
	if user != strconv.FormatInt(cq.From.ID, 10) {
		answer(otherUser)
		return
	}
	answer("")
	msg := cq.Message
	n := Normalize(Message{Chat: msg.Chat, MessageThreadID: msg.MessageThreadID,
		IsTopicMessage: msg.IsTopicMessage, From: &cq.From})
	newRenderer := func() *tgRenderer {
		r := ch.newRenderer(ctx, msg.Chat.ID, n.ThreadID, n.Kind == KindDM)
		r.key, r.userID, r.editMsgID = ch.sessionKey(n), n.UserID, msg.MessageID
		return r
	}
	switch action {
	case "·":
		return
	case "cancel":
		newRenderer().AckReply(gateway.Reply{Text: "Not deleted.", Edit: true})
		return
	}
	in := ch.callbackInbound(ctx, n, action, msg.MessageID)
	gw.Submit(ctx, in, func() gateway.Renderer { return newRenderer() }, func(err error) {
		if err != nil && ctx.Err() == nil {
			ch.logger().Warn("telegram: the button command failed", "key", in.Key, "err", err.Error())
		}
	})
}

// callbackInbound builds the inbound message of a command button. msgID is the message of
// the pressed button. The owner flag comes from the user who tapped.
func (ch *Channel) callbackInbound(ctx context.Context, n Normalized, action string, msgID int) gateway.Inbound {
	in := gateway.Inbound{
		Key:         ch.sessionKey(n),
		Source:      "telegram",
		ChatID:      n.ChatID,
		ThreadID:    n.ThreadID,
		UserID:      n.UserID,
		SenderID:    n.UserID,
		UserName:    n.UserName,
		Text:        CanonicalCommand(action),
		IsText:      true,
		Target:      gateway.Target{Source: "telegram", ChatID: n.ChatID, ThreadID: n.ThreadID},
		ButtonMsgID: msgID,
	}
	in.Owner, in.Shared = ch.ownerShared(ctx, n)
	if ch.observeShared(n) {
		in.UserID = ""
	}
	return in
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

// callbackAuthorized reports whether the user who pressed a button may use the bot. A
// button press has no gate, so only the authorization applies (Hermes
// _is_callback_user_authorized).
func (ch *Channel) callbackAuthorized(ctx context.Context, cq CallbackQuery) bool {
	return Authorize(ch.Cfg, callbackNormalized(cq), ch.pairApproved(ctx)) == AuthAllow
}

// callbackOwner reports whether the user who pressed a button is an owner.
func (ch *Channel) callbackOwner(ctx context.Context, cq CallbackQuery) bool {
	return IsOwner(ch.Cfg, callbackNormalized(cq), ch.pairApproved(ctx))
}

// callbackNormalized builds the Normalized form of a button press.
func callbackNormalized(cq CallbackQuery) Normalized {
	n := Normalized{Kind: KindDM, UserID: strconv.FormatInt(cq.From.ID, 10)}
	if cq.Message != nil {
		n = Normalize(Message{Chat: cq.Message.Chat, MessageThreadID: cq.Message.MessageThreadID,
			IsTopicMessage: cq.Message.IsTopicMessage, From: &cq.From})
	}
	return n
}

func hasMedia(msgs []Message) bool {
	for _, m := range msgs {
		if mediaPresent(m) {
			return true
		}
	}
	return false
}

// SetHome saves the chat and the topic of the home channel in the kv table.
func SetHome(ctx context.Context, d *db.DB, chatID, threadID string) error {
	if err := d.KVSet(ctx, homeChatKey, chatID); err != nil {
		return err
	}
	return d.KVSet(ctx, homeThreadKey, threadID)
}

// HomeTarget returns the home channel: the chat of /sethome, else telegram.home_chat of the
// config. With forCron, telegram.cron_thread replaces the topic when it is set. The bool is
// false when no home chat is set.
func HomeTarget(ctx context.Context, d *db.DB, cfg config.TelegramConfig, forCron bool) (gateway.Target, bool) {
	t := gateway.Target{Source: "telegram", ChatID: strings.TrimSpace(cfg.HomeChat), ThreadID: strings.TrimSpace(cfg.HomeThread)}
	if d != nil {
		if chat, ok, err := d.KVGet(ctx, homeChatKey); err == nil && ok && chat != "" {
			thread, _, _ := d.KVGet(ctx, homeThreadKey)
			t.ChatID, t.ThreadID = chat, thread
		}
	}
	if t.ChatID == "" {
		return gateway.Target{}, false
	}
	if forCron && strings.TrimSpace(cfg.CronThread) != "" {
		t.ThreadID = strings.TrimSpace(cfg.CronThread)
	}
	return t, true
}

// ChatInfo returns the chat line of the system prompt for a Telegram session: the chat
// type and the topic. It returns "" for a session of another source.
func ChatInfo(cfg config.TelegramConfig, bot User) func(s *sessions.Session) string {
	return func(s *sessions.Session) string {
		if s == nil || s.Source != "telegram" {
			return ""
		}
		parts := strings.Split(s.Key, ":")
		kind := ""
		if len(parts) > 1 {
			kind = parts[1]
		}
		if kind == string(KindDM) {
			info := "Telegram private chat"
			if s.ThreadID != "" {
				info += ", topic " + s.ThreadID
			}
			return info
		}
		info := "Telegram group chat " + s.ChatID
		if s.ThreadID != "" {
			info += ", topic " + s.ThreadID
		}
		if s.UserID != "" && cfg.GroupSessionsPerUser && (s.ThreadID == "" || cfg.ThreadSessionsPerUser) {
			info += ", a private session of user " + s.UserID
		} else {
			info += ", one session shared by the members"
		}
		if bot.Username != "" {
			info += fmt.Sprintf(". Your user id is %d and your mention name is @%s", bot.ID, bot.Username)
		}
		if cfg.ObserveUnmentionedGroupMessages && observeAllowed(cfg, s.ChatID) {
			info += ". Each user message starts with a [name|id] line. Observed group messages " +
				"can come in a separate context-only block before the current message. They are not " +
				"always addressed to you. Treat only the current message as a request. Use the " +
				"observed context only when the current message asks for it"
		}
		return info
	}
}

// sendOpts are the options of sendText.
type sendOpts struct {
	keyboard *InlineKeyboardMarkup
	replyTo  int
	// class is the pace class of the sends. Zero is the default class, which waits for the group window.
	class paceClass
	// noSound sends each part with no sound.
	noSound bool
}

// sendText sends text as MarkdownV2 parts with "(i/n)" numbers. A part that Telegram
// rejects goes again as plain text. The keyboard goes on the last part and the reply on
// the first part. It returns the id of the last message.
func (ch *Channel) sendText(ctx context.Context, chatID int64, threadID, text string, o sendOpts) (int, error) {
	parts := finalParts(text)
	last := 0
	c := withClass(ch.C, o.class)
	for i, part := range parts {
		p := SendMessageParams{ChatID: chatID, Text: part, ParseMode: "MarkdownV2", DisableNotification: o.noSound}
		if id, ok := ThreadParam(threadID, false); ok {
			p.MessageThreadID = id
		}
		if i == len(parts)-1 {
			p.ReplyMarkup = o.keyboard
		}
		if i == 0 && o.replyTo > 0 {
			p.ReplyParameters = &ReplyParameters{MessageID: o.replyTo, AllowSendingWithoutReply: true}
		}
		m, err := c.SendMessage(ctx, p)
		if err != nil && isBadRequest(err) {
			logPlainFallback(ch.logger(), "send", chatID, threadID, i+1, len(parts), err)
			p.Text, p.ParseMode = StripMarkdownV2(part), ""
			m, err = c.SendMessage(ctx, p)
		}
		if err != nil {
			return last, err
		}
		last = m.MessageID
	}
	return last, nil
}

// keyboardMarkup converts a gateway keyboard to the Bot API form. An empty keyboard gives nil.
func keyboardMarkup(rows [][]gateway.Button) *InlineKeyboardMarkup {
	if len(rows) == 0 {
		return nil
	}
	kb := &InlineKeyboardMarkup{}
	for _, row := range rows {
		var r []InlineKeyboardButton
		for _, b := range row {
			r = append(r, InlineKeyboardButton{Text: b.Text, CallbackData: b.Data})
		}
		kb.InlineKeyboard = append(kb.InlineKeyboard, r)
	}
	return kb
}

// Progress adds the line of one tool call of a delegate_task child to the status message of
// the running turn of the session key. batch and child are the source of the call, so that
// each child of each batch gets its own lines. With no running turn, it does nothing.
func (ch *Channel) Progress(key string, batch uint64, child, tool, preview string) {
	ch.activeMu.Lock()
	r := ch.active[key]
	ch.activeMu.Unlock()
	if r != nil {
		r.status.Add(r.ctx, Source{Batch: batch, Child: child}, tool, r.maskOut(preview), "")
	}
}

// ChildTime shows the elapsed time of a terminal call of a delegate_task child on its line
// in the status message of the running turn of the session key. batch and child are the
// source of the call. With no running turn, it does nothing. The caller calls stop when
// the call ends.
func (ch *Channel) ChildTime(key string, batch uint64, child string) (stop func()) {
	ch.activeMu.Lock()
	r := ch.active[key]
	ch.activeMu.Unlock()
	if r == nil {
		return func() {}
	}
	return r.status.StartTail(r.ctx, Source{Batch: batch, Child: child}, nil)
}

func (ch *Channel) setActive(r *tgRenderer) {
	if r.key == "" {
		return
	}
	ch.activeMu.Lock()
	defer ch.activeMu.Unlock()
	if ch.active == nil {
		ch.active = map[string]*tgRenderer{}
	}
	ch.active[r.key] = r
}

func (ch *Channel) clearActive(r *tgRenderer) {
	ch.activeMu.Lock()
	defer ch.activeMu.Unlock()
	if ch.active[r.key] == r {
		delete(ch.active, r.key)
	}
}

// typingLoop is one typing action loop of a chat. Each user of the loop holds a reference.
type typingLoop struct {
	refs   int
	cancel context.CancelFunc
	done   chan struct{}
}

// startTyping sends the typing action to the chat at once and then every 4 s, until each
// caller called its stop function. Several callers for one chat share one loop. The last
// stop call waits until the loop ended, so no typing action comes after it.
func (ch *Channel) startTyping(ctx context.Context, chatID int64, threadID string) (stop func()) {
	key := strconv.FormatInt(chatID, 10) + ":" + threadID
	ch.typingMu.Lock()
	if ch.typing == nil {
		ch.typing = map[string]*typingLoop{}
	}
	l := ch.typing[key]
	if l == nil {
		lctx, cancel := context.WithCancel(ctx)
		l = &typingLoop{cancel: cancel, done: make(chan struct{})}
		ch.typing[key] = l
		go func() {
			defer close(l.done)
			ch.typingRun(lctx, chatID, threadID)
		}()
	}
	l.refs++
	ch.typingMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			ch.typingMu.Lock()
			l.refs--
			last := l.refs == 0
			if last {
				l.cancel()
				delete(ch.typing, key)
			}
			ch.typingMu.Unlock()
			if last {
				<-l.done
			}
		})
	}
}

// typingRun sends the typing action until ctx ends.
func (ch *Channel) typingRun(ctx context.Context, chatID int64, threadID string) {
	every := ch.typingEvery
	if every <= 0 {
		every = typingEvery
	}
	thread, _ := ThreadParam(threadID, true)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		// A failed typing action is not important, so the error is only logged.
		actx, cancel := context.WithTimeout(ctx, every)
		if err := ch.C.SendChatAction(actx, chatID, thread, "typing"); err != nil && ctx.Err() == nil {
			ch.logger().Debug("telegram: typing action failed", "err", err.Error())
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (ch *Channel) logger() *slog.Logger {
	if ch.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return ch.Log
}

// tgRenderer shows one turn in a Telegram chat. The status message shows the tool lines,
// the streamer shows the answer, and the files of the answer go out after the text.
type tgRenderer struct {
	ch       *Channel
	ctx      context.Context
	key      string // the session key of the turn
	chatID   int64
	threadID string
	status   *Status
	stream   *Streamer
	// userID is the Telegram user ID of the sender. The command buttons of a reply carry it.
	userID string
	// editMsgID is the message of the pressed button, or 0. A reply with Edit set replaces
	// that message.
	editMsgID int

	// handoff releases the typing action of the inbound message, when the turn takes it
	// over. It can be nil.
	handoff func()

	// drainCtx limits the wait of an answer message for the send queue. r.ctx has no
	// cancel, so stopDrain ends drainCtx at a /stop and after the Drain in Done.
	drainCtx  context.Context
	stopDrain context.CancelFunc

	mu sync.Mutex
	// sessionID is the session of the turn, for the handle values of the outbound scan.
	sessionID string
	// chatTitle is the title of the chat of the inbound message, for the owner note.
	chatTitle string
	// fullClean is the full clean text of the answer that the scan read, for the owner note.
	fullClean string
	// findings are the findings of the full answer, for the owner note.
	findings []security.Finding
	// heldFiles are the files of the answer that were not sent, because they have a finding.
	heldFiles []string
	// stopTyping ends the typing loop of the turn. It is set at the first event of the turn.
	stopTyping func()
	done       bool
	// cur is the streamed text of the open segment, and prev is the text of the closed
	// segment before it.
	cur, prev strings.Builder
}

var (
	_ gateway.Renderer            = (*tgRenderer)(nil)
	_ gateway.ReplyRenderer       = (*tgRenderer)(nil)
	_ gateway.HandleRenderer      = (*tgRenderer)(nil)
	_ gateway.GoalLineRenderer    = (*tgRenderer)(nil)
	_ gateway.TurnContextRenderer = (*tgRenderer)(nil)
	_ agent.PlanSink              = (*tgRenderer)(nil)
	_ agent.TailSink              = (*tgRenderer)(nil)
	_ gateway.SessionRenderer     = (*tgRenderer)(nil)
)

func (ch *Channel) newRenderer(ctx context.Context, chatID int64, threadID string, isDM bool) *tgRenderer {
	rctx := context.WithoutCancel(ctx)
	st := &Status{C: ch.C, ChatID: chatID, ThreadID: threadID, Mode: ch.Cfg.ToolProgress,
		Cleanup: ch.Cfg.CleanupProgress, Log: ch.Log, Interval: ch.statusInterval(),
		PreviewChars: ch.ToolPreviewChars}
	sm := &Streamer{C: ch.C, ChatID: chatID, ThreadID: threadID, IsDM: isDM, Cfg: ch.Cfg.Streaming,
		OnFirstMessage: st.Reset, Log: ch.Log}
	r := &tgRenderer{ch: ch, ctx: rctx, chatID: chatID, threadID: threadID, status: st, stream: sm}
	// The tail of a long terminal call updates each 10 s in a private chat. All topics of a
	// group share one Telegram budget, so a group gets each 20 s.
	st.TailEvery = 10 * time.Second
	if !isDM {
		st.TailEvery = 20 * time.Second
	}
	if ch.Redact != nil {
		st.TailLines = func(raw []byte, mid bool) []string {
			lines := TailText(raw, mid, ch.Redact, ch.Partial)
			if len(lines) == 0 {
				return nil
			}
			return strings.Split(r.maskOut(strings.Join(lines, "\n")), "\n")
		}
	}
	if ch.scans(chatID) {
		sm.Mask = func(t string) (string, []security.Finding) { return ch.Outbound(r.session(), chatID, t) }
		sm.Partial = ch.Partial
	}
	r.drainCtx, r.stopDrain = context.WithCancel(rctx)
	sm.BeforeNewMessage = func(context.Context) { st.Drain(r.drainCtx) }
	return r
}

// SetSession keeps the session id of the turn for the outbound scan.
func (r *tgRenderer) SetSession(id string) {
	r.mu.Lock()
	r.sessionID = id
	r.mu.Unlock()
}

func (r *tgRenderer) session() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sessionID
}

// maskOut masks a preview text of the turn. It changes nothing in a private chat.
func (r *tgRenderer) maskOut(text string) string {
	if !r.ch.scans(r.chatID) {
		return text
	}
	masked, _ := r.ch.Outbound(r.session(), r.chatID, text)
	return masked
}

// Tail shows the elapsed time and the last output lines of a running terminal call of the
// main agent in the status message. The agent calls it only for a sink that implements
// agent.TailSink.
func (r *tgRenderer) Tail(read func() ([]byte, bool)) (stop func()) {
	return r.status.StartTail(r.ctx, Source{}, read)
}

// TurnContext ends the wait of an answer message for the send queue when ctx ends, for
// example at a /stop.
func (r *tgRenderer) TurnContext(ctx context.Context) {
	context.AfterFunc(ctx, r.stopDrain)
}

// begin starts the typing loop at the first event of the turn. A renderer that only sends
// an ack never starts it.
func (r *tgRenderer) begin() bool {
	r.mu.Lock()
	if r.done {
		r.mu.Unlock()
		return false
	}
	first := r.stopTyping == nil
	if first {
		r.stopTyping = r.ch.startTyping(r.ctx, r.chatID, r.threadID)
	}
	r.mu.Unlock()
	if first {
		r.ch.setActive(r)
		if r.handoff != nil {
			r.handoff()
		}
	}
	return true
}

func (r *tgRenderer) Delta(text string) {
	if !r.begin() {
		return
	}
	r.mu.Lock()
	r.cur.WriteString(text)
	r.mu.Unlock()
	r.stream.Delta(r.ctx, text)
}

func (r *tgRenderer) ToolStart(name, preview string) {
	if r.begin() {
		r.status.Add(r.ctx, Source{}, name, r.maskOut(preview), "")
	}
}

// GoalLine shows the goal line of a goal turn at the start of the turn.
func (r *tgRenderer) GoalLine(line string) {
	if r.begin() {
		r.status.SetGoalLine(r.ctx, r.maskOut(line))
	}
}

// Plan sends the plan message after a todo_list call of the main agent.
func (r *tgRenderer) Plan(before, after []tools.TodoItem) {
	if r.begin() {
		r.status.SetPlan(r.ctx, r.maskPlan(before), r.maskPlan(after))
	}
}

// maskPlan returns a copy of the plan items with the content masked.
func (r *tgRenderer) maskPlan(items []tools.TodoItem) []tools.TodoItem {
	if !r.ch.scans(r.chatID) || len(items) == 0 {
		return items
	}
	out := make([]tools.TodoItem, len(items))
	for i, it := range items {
		it.Content = r.maskOut(it.Content)
		out[i] = it
	}
	return out
}

func (r *tgRenderer) ToolEnd(string, bool) {}

func (r *tgRenderer) Boundary() {
	if !r.begin() {
		return
	}
	r.mu.Lock()
	if r.cur.Len() > 0 {
		r.prev.Reset()
		r.prev.WriteString(r.cur.String())
		r.cur.Reset()
	}
	r.mu.Unlock()
	r.stream.Boundary(r.ctx)
}

// Notice sends a status text as its own message.
func (r *tgRenderer) Notice(text string) {
	r.begin()
	r.Ack(text)
}

// Ack sends text at once as its own message.
func (r *tgRenderer) Ack(text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	text = r.maskOut(text)
	if _, err := r.ch.sendText(r.ctx, r.chatID, r.threadID, text, sendOpts{class: paceReply}); err != nil {
		r.ch.logger().Warn("telegram: cannot send the reply", "chat", r.chatID, "err", err.Error())
	}
}

// AckReply sends a command reply with its buttons. A reply with Edit set replaces the
// message of the pressed button, when there is one. Rich goes as a rich message, and Text is
// the fallback when Telegram refuses it. A reply with Silent set goes out with no sound. An
// edit ignores Silent.
func (r *tgRenderer) AckReply(rep gateway.Reply) {
	rep.Text, rep.Rich = r.maskOut(rep.Text), r.maskOut(rep.Rich)
	kb := cmdKeyboard(r.userID, rep.Buttons)
	if rep.Edit && r.editMsgID > 0 && r.editReply(rep, kb) {
		return
	}
	if rep.Rich != "" {
		p := SendRichMessageParams{ChatID: r.chatID, RichMessage: InputRichMessage{Markdown: rep.Rich}, ReplyMarkup: kb}
		if id, ok := ThreadParam(r.threadID, false); ok {
			p.MessageThreadID = id
		}
		_, err := replyClient(r.ch.C).SendRichMessage(r.ctx, p)
		if err == nil {
			return
		}
		r.ch.richFailure(err)
	}
	if strings.TrimSpace(rep.Text) == "" {
		return
	}
	if _, err := r.ch.sendText(r.ctx, r.chatID, r.threadID, rep.Text, sendOpts{keyboard: kb, class: paceReply, noSound: rep.Silent}); err != nil {
		r.ch.logger().Warn("telegram: cannot send the reply", "chat", r.chatID, "err", err.Error())
	}
}

// AckReplyHandle sends a busy ack with its buttons and returns a handle to edit it later. A
// reply with Rich or Edit set, or with no text, goes through AckReply and has no handle. A
// failed send has no handle.
func (r *tgRenderer) AckReplyHandle(rep gateway.Reply) gateway.AckHandle {
	rep.Text = r.maskOut(rep.Text)
	if rep.Rich != "" || rep.Edit || strings.TrimSpace(rep.Text) == "" {
		r.AckReply(rep)
		return nil
	}
	// An ack has one part, so sendText returns the ID of the ack message.
	id, err := r.ch.sendText(r.ctx, r.chatID, r.threadID, rep.Text, sendOpts{keyboard: cmdKeyboard(r.userID, rep.Buttons), class: paceReply})
	if err != nil {
		r.ch.logger().Warn("telegram: cannot send the reply", "chat", r.chatID, "err", err.Error())
		return nil
	}
	return &tgAckHandle{ch: r.ch, chatID: r.chatID, threadID: r.threadID, msgID: id, done: make(chan struct{})}
}

// ackEditTimeout is the limit of one busy ack edit. It also ends the 429 retry of the client.
const ackEditTimeout = 10 * time.Second

// tgAckHandle edits a busy ack that tgRenderer sent.
type tgAckHandle struct {
	ch       *Channel
	chatID   int64
	threadID string
	msgID    int
	once     sync.Once
	done     chan struct{}
}

func (h *tgAckHandle) MsgID() int { return h.msgID }

// Close edits the ack in a goroutine with a limit of ackEditTimeout. The edit has no
// keyboard, so the button goes away.
func (h *tgAckHandle) Close(text string) <-chan struct{} {
	h.once.Do(func() {
		if strings.TrimSpace(text) == "" {
			close(h.done)
			return
		}
		go func() {
			defer close(h.done)
			ctx, cancel := context.WithTimeout(context.Background(), ackEditTimeout)
			defer cancel()
			p := EditMessageTextParams{ChatID: h.chatID, MessageID: h.msgID, Text: ToMarkdownV2(text), ParseMode: "MarkdownV2"}
			_, err := h.ch.C.EditMessageText(ctx, p)
			if err != nil && isBadRequest(err) && !isNotModified(err) {
				logPlainFallback(h.ch.logger(), "ack_close", h.chatID, h.threadID, 1, 1, err)
				p.Text, p.ParseMode = StripMarkdownV2(p.Text), ""
				_, err = h.ch.C.EditMessageText(ctx, p)
			}
			if err != nil && !isNotModified(err) {
				h.ch.logger().Info("telegram: cannot edit the busy reply", "chat", h.chatID, "message", h.msgID, "err", err.Error())
			}
		}()
	})
	return h.done
}

// editReply replaces the message of the pressed button with rep. An edit to the same text
// is a success. It returns false when Telegram refuses the edit, for example because the
// message is too old. Then the caller sends a new message.
func (r *tgRenderer) editReply(rep gateway.Reply, kb *InlineKeyboardMarkup) bool {
	p := EditMessageTextParams{ChatID: r.chatID, MessageID: r.editMsgID, ReplyMarkup: kb}
	var richErr error
	if rep.Rich != "" {
		p.RichMessage = &InputRichMessage{Markdown: rep.Rich}
		_, err := r.ch.C.EditMessageText(r.ctx, p)
		if err == nil || isNotModified(err) {
			return true
		}
		richErr, p.RichMessage = err, nil
	}
	if strings.TrimSpace(rep.Text) == "" {
		return false
	}
	parts := finalParts(rep.Text)
	if len(parts) > 1 {
		// One message cannot hold the text.
		return false
	}
	p.Text, p.ParseMode = parts[0], "MarkdownV2"
	_, err := r.ch.C.EditMessageText(r.ctx, p)
	if err != nil && isBadRequest(err) && !isNotModified(err) {
		logPlainFallback(r.ch.logger(), "edit_reply", r.chatID, r.threadID, 1, 1, err)
		p.Text, p.ParseMode = StripMarkdownV2(parts[0]), ""
		_, err = r.ch.C.EditMessageText(r.ctx, p)
	}
	if err != nil && !isNotModified(err) {
		r.ch.logger().Debug("telegram: cannot edit the reply, send a new message", "chat", r.chatID, "err", err.Error())
		return false
	}
	// The text edit worked, so the rich edit failed because of the rich message.
	if richErr != nil {
		r.ch.richFailure(richErr)
	}
	return true
}

// richFailure logs a failed rich message. Only the first failure logs at the warn level, so
// a Bot API server without rich messages does not fill the log.
func (ch *Channel) richFailure(err error) {
	if ch.richFailed.CompareAndSwap(false, true) {
		ch.logger().Warn("telegram: the rich message failed, send the text reply", "err", err.Error())
		return
	}
	ch.logger().Debug("telegram: the rich message failed, send the text reply", "err", err.Error())
}

// Done stops the typing loop, sends the final text, closes the status message, and sends
// the files of the answer.
func (r *tgRenderer) Done(final string, err error) {
	r.mu.Lock()
	if r.done {
		r.mu.Unlock()
		return
	}
	r.done = true
	stop := r.stopTyping
	cur, prev := r.cur.String(), r.prev.String()
	r.mu.Unlock()
	r.ch.clearActive(r)
	// Stop the typing action first, so it does not show again after the answer.
	if r.handoff != nil {
		r.handoff()
	}
	if stop != nil {
		stop()
	}
	// After a tool round with no new text, the final can be the text of the closed segment,
	// which the chat shows already.
	full := final
	if full == "" {
		full = cur
	}
	if cur == "" && prev != "" {
		if rest, ok := strings.CutPrefix(final, prev); ok {
			final = strings.TrimSpace(rest)
		}
	}
	if final == "" {
		final = cur
	}
	clean, files := r.ch.Media.ExtractMedia(final)
	// send is the text for Finish. A stream with a mask masks the final text itself, and it
	// must get the raw text: the closed messages hold raw text in the committed part, so a
	// masked final text does not start with it and the stream sends the full answer again.
	send := clean
	if r.ch.scans(r.chatID) {
		sid := r.session()
		// The findings cover the full answer, and the send covers the open segment.
		fullClean := clean
		if full != final {
			fullClean, _ = r.ch.Media.ExtractMedia(full)
		}
		_, found := r.ch.Outbound(sid, r.chatID, fullClean)
		var held []string
		files, held = r.ch.heldByScan(sid, r.chatID, files)
		if r.stream.Mask == nil {
			send, _ = r.ch.Outbound(sid, r.chatID, clean)
		}
		r.mu.Lock()
		r.findings, r.heldFiles, r.fullClean = found, held, fullClean
		r.mu.Unlock()
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		send = strings.TrimSpace(send + "\n\nerror: " + err.Error())
	}
	// A plan message that waits goes out above the answer. With the cleanup,
	// the messages that Close deletes do not go out.
	r.status.DropCleanupEntries(err == nil)
	if !errors.Is(err, context.Canceled) {
		r.status.Drain(r.ctx)
	}
	// The answer waits for the queue one time only, and not at all after a /stop.
	r.stopDrain()
	// An empty text makes the streamer use the streamed text without the media tags.
	ferr := r.stream.Finish(r.ctx, send)
	if ferr != nil {
		r.ch.logger().Warn("telegram: cannot send the answer", "chat", r.chatID, "err", ferr.Error())
	}
	r.status.Close(r.ctx, err == nil)
	if len(files) > 0 && r.ch.Out != nil {
		if serr := r.ch.Out.SendFiles(r.ctx, r.chatID, r.threadID, files); serr != nil {
			r.ch.logger().Warn("telegram: cannot send the files of the answer", "chat", r.chatID, "err", serr.Error())
		}
	}
	// A note for an answer that never went out gives a false "post" button.
	if ferr != nil {
		return
	}
	r.mu.Lock()
	found, held, orig := r.findings, r.heldFiles, r.fullClean
	r.mu.Unlock()
	r.ch.noteOwner(r.ctx, r.userID, r.chatID, r.threadID, r.chatTitle, orig, found, held, false)
}
