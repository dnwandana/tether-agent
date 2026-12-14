package telegram

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/media"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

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
	// SaveSecret saves a value that the owner gives to a secret card. NewChannel gives it to Secrets.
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
	// Held keeps the original of a masked answer for the "post the full answer" button. NewChannel
	// always sets a new store. Nil sends no owner note.
	Held *HeldOriginals
	// HeldCards posts the owner cards of held sends and handles their buttons. Nil makes
	// each tap on such a button answer that the card is resolved.
	HeldCards *HeldCards

	// ChatSeen gets the chat, the thread id, and the topic name of each authorized message and
	// of each authorized button press that has a message. topic is "" when the update holds no
	// name. exact is true when the message itself creates or renames the topic. A name from
	// the message that it replies to can be the old name of a renamed topic. Nil makes no call.
	ChatSeen func(chat Chat, threadID int, topic string, exact bool)

	// MoveModes moves the chat modes of a migrated chat. Nil moves nothing.
	MoveModes func(ctx context.Context, oldPrefix, newPrefix string) (int64, error)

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

// ChannelDeps holds the fields that NewChannel copies into a Channel.
type ChannelDeps struct {
	Cfg              config.TelegramConfig
	C                *Client
	DB               *db.DB
	Pair             *Pairing
	Inbox            *Inbox
	Out              *Sender
	Media            *media.Policy
	ToolPreviewChars int
	Bot              User
	Log              *slog.Logger
	UI               *Interactions
	CronChats        func(ctx context.Context) ([]string, error)
	Secrets          *SecretCards
	SaveSecret       func(name, value string) error
	Outbound         func(sessionID string, chatID int64, text string) (masked string, findings []security.Finding)
	PrivateChat      func(chatID int64) bool
	Partial          func(tail string) int
	Redact           func(string) string
	HeldCards        *HeldCards
	ChatSeen         func(chat Chat, threadID int, topic string, exact bool)
	// MoveModes moves the chat modes of a migrated chat. Nil moves nothing.
	MoveModes func(ctx context.Context, oldPrefix, newPrefix string) (int64, error)
}

// NewChannel builds a Channel from d and links the security hooks of the button prompts.
// It returns an error when C, DB, Pair, or UI is nil, because the button checks need them.
func NewChannel(d ChannelDeps) (*Channel, error) {
	for _, f := range []struct {
		name string
		nil  bool
	}{{"C", d.C == nil}, {"DB", d.DB == nil}, {"Pair", d.Pair == nil}, {"UI", d.UI == nil}} {
		if f.nil {
			return nil, fmt.Errorf("telegram: ChannelDeps.%s is required", f.name)
		}
	}
	ch := &Channel{Cfg: d.Cfg, C: d.C, DB: d.DB, Pair: d.Pair, Inbox: d.Inbox, Out: d.Out, Media: d.Media,
		ToolPreviewChars: d.ToolPreviewChars, Bot: d.Bot, Log: d.Log, UI: d.UI, CronChats: d.CronChats,
		Secrets: d.Secrets, SaveSecret: d.SaveSecret, Outbound: d.Outbound, PrivateChat: d.PrivateChat,
		Partial: d.Partial, Redact: d.Redact, HeldCards: d.HeldCards, ChatSeen: d.ChatSeen,
		MoveModes: d.MoveModes}
	if ch.UI.Authorized == nil {
		ch.UI.Authorized = ch.callbackAuthorized
	}
	if ch.UI.Mask == nil {
		ch.UI.Mask = func(sid string, chatID int64, text string) string {
			o := ch.scanner()
			return o.mask(sid, chatID, text)
		}
	}
	if ch.UI.Owner == nil {
		ch.UI.Owner = ch.callbackOwner
	}
	if ch.UI.Secrets == nil {
		ch.UI.Secrets = ch.Secrets
	}
	if ch.UI.OwnerChat == nil {
		ch.UI.OwnerChat = ch.OwnerChat
	}
	if ch.Secrets != nil && ch.Secrets.Save == nil {
		ch.Secrets.Save = ch.SaveSecret
	}
	// The store is in memory only, so each channel gets one. Without it, a masked answer
	// gives the owner no note and no button to post the full answer.
	ch.Held = &HeldOriginals{}
	return ch, nil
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

// ErrNoOwnerChat is the error of an owner send when no owner chat exists.
var ErrNoOwnerChat = errors.New("telegram: no owner chat for the card; set a home channel or allowed_users")

// SendOwnerReply sends r with its buttons to the home chat of the owner. The send has no
// turn, so it uses the default send class.
func (ch *Channel) SendOwnerReply(ctx context.Context, r gateway.Reply) error {
	chatID, ok := ch.HomeOwnerChat(ctx)
	if !ok {
		return ErrNoOwnerChat
	}
	kb := cmdKeyboard(strconv.FormatInt(chatID, 10), r.Buttons)
	_, err := ch.sendText(ctx, chatID, "", r.Text, sendOpts{keyboard: kb})
	return err
}

// SendOwnerDocument sends data as a document with the file name to the home chat of the
// owner. The send has no turn, so it uses the default send class.
func (ch *Channel) SendOwnerDocument(ctx context.Context, name string, data []byte, caption string) error {
	chatID, ok := ch.HomeOwnerChat(ctx)
	if !ok {
		return ErrNoOwnerChat
	}
	_, err := ch.C.SendDocumentBytes(ctx, chatID, 0, name, data, caption)
	return err
}

// SendPrivateReply sends r with its buttons to the private chat of the owner. userID is the
// user of the turn, or "". The send answers the owner, so it uses the reply class. A reply
// with Silent set goes out with no sound.
func (ch *Channel) SendPrivateReply(ctx context.Context, userID string, r gateway.Reply) error {
	chatID, ok := ch.OwnerChat(ctx, userID)
	if !ok {
		return ErrNoOwnerChat
	}
	// The buttons belong to the user of the private chat that gets the card. In a private chat
	// the user id is the chat id. When userID is not an owner, the card goes to the home owner
	// chat, and the owner of that chat must be able to press the buttons.
	user := strconv.FormatInt(chatID, 10)
	_, err := ch.sendText(ctx, chatID, "", r.Text, sendOpts{keyboard: cmdKeyboard(user, r.Buttons), class: paceReply, noSound: r.Silent})
	return err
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
	if o := ch.scanner(); !msg.Raw && o.active(chatID) {
		original := text
		p := o.plan("", chatID, original, original)
		found := p.findings
		text = p.text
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

// heldByScan splits files into the files to send and the files with a finding.
func (ch *Channel) heldByScan(sessionID string, chatID int64, files []media.OutFile) (send []media.OutFile, held []string) {
	o := ch.scanner()
	if !o.active(chatID) {
		return files, nil
	}
	paths := make([]string, len(files))
	for i, f := range files {
		paths[i] = f.Path
	}
	held = o.files(sessionID, chatID, paths)
	for _, f := range files {
		if !slices.Contains(held, f.Path) {
			send = append(send, f)
		}
	}
	return send, held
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
	client := func() *Client { return c }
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
		log := ch.logger()
		if threadID != "" {
			log = log.With("thread", threadID)
		}
		if len(parts) >= 2 {
			log = log.With("part", fmt.Sprintf("%d/%d", i+1, len(parts)))
		}
		m, _, err := sendMDV2(ctx, client, p, StripMarkdownV2(part), "send", log)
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

func (ch *Channel) logger() *slog.Logger {
	if ch.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return ch.Log
}
