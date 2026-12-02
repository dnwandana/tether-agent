// Package telegram is the Telegram channel. It talks to the raw Bot API over
// net/http, with no Telegram library.
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultBaseURL is the Bot API root.
const DefaultBaseURL = "https://api.telegram.org"

const (
	// maxRetries429 is the number of retries after a rate-limit reply.
	maxRetries429 = 3
	// callTimeout limits a JSON call when the context has no deadline.
	callTimeout = 60 * time.Second
	// uploadTimeout limits an upload or a download when the context has no deadline.
	uploadTimeout = 5 * time.Minute
	// generalTopicID is the thread id of the forum General topic.
	generalTopicID = "1"
	// paceLogWait is the pace wait above which a blocking call logs at Info.
	paceLogWait = 5 * time.Second
	// defaultRetryAfter is the retry_after of a 429 with a body that is not
	// JSON. Telegram always sends JSON, so such a reply comes from a proxy
	// and gives no wait. The value is long, so the calls do not cause more
	// 429 replies.
	defaultRetryAfter = 15 * time.Second
)

// maxIdleConnsPerHost is the number of idle connections to the Bot API host that the
// shared client keeps. One turn sends stream edits, status edits, and chat actions at
// the same time, and other chats send too. The default of net/http is 2, so the other
// connections closed and each new call did a new TCP and TLS handshake.
const maxIdleConnsPerHost = 8

// defaultHC is the one shared HTTP client. It has no global timeout, because
// each request sets its own deadline (the long poll needs more than 60 s).
var defaultHC = &http.Client{Transport: newTransport()}

// newTransport returns a copy of http.DefaultTransport that keeps maxIdleConnsPerHost
// idle connections for each host. The copy keeps the proxy from the environment.
func newTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxIdleConnsPerHost = maxIdleConnsPerHost
	return t
}

// Client calls the Telegram Bot API.
type Client struct {
	Token   string
	BaseURL string
	HC      *http.Client
	Log     *slog.Logger
	// Pace keeps the call budget of each chat. All copies of the client
	// share it. Nil means no pacing.
	Pace *ChatPace
	// CallTimeout limits a JSON call, and UploadTimeout limits an upload or
	// a download. Each applies when the context has no deadline. A value of
	// 0 uses callTimeout or uploadTimeout.
	CallTimeout   time.Duration
	UploadTimeout time.Duration

	// sleep waits between rate-limit retries. Tests replace it.
	sleep func(ctx context.Context, d time.Duration) error
	// class is the pace class of the counted calls of this copy.
	// paceDefault selects the class from the method.
	class paceClass
	// noRetry makes do return the first 429 with no retry.
	noRetry bool
	// inlineWaited is set on a noWaitClient copy. Then a 429 waits inline
	// at most once, and only for maxInlineFloodWait or less. Else the call
	// fails at once with a *floodError. A pace wait is not part of this
	// rule, because no 429 came.
	inlineWaited *bool
}

// callLimit returns the time limit of a JSON call.
func (c *Client) callLimit() time.Duration {
	if c.CallTimeout > 0 {
		return c.CallTimeout
	}
	return callTimeout
}

// uploadLimit returns the time limit of an upload or a download.
func (c *Client) uploadLimit() time.Duration {
	if c.UploadTimeout > 0 {
		return c.UploadTimeout
	}
	return uploadTimeout
}

// APIError is an "ok": false reply from the Bot API.
type APIError struct {
	Code        int
	Description string
	RetryAfter  int
	// MigrateToChatID is the new chat id of a group that became a
	// supergroup. It is 0 for other errors.
	MigrateToChatID int64
}

func (e *APIError) Error() string {
	if e.MigrateToChatID != 0 {
		return fmt.Sprintf("telegram API error %d: the group chat moved to chat id %d. Put the new id in the config, then run /sethome in the new chat.", e.Code, e.MigrateToChatID)
	}
	return fmt.Sprintf("telegram API error %d: %s", e.Code, e.Description)
}

// Update is one item from getUpdates.
type Update struct {
	UpdateID int64    `json:"update_id"`
	Message  *Message `json:"message,omitempty"`
	// EditedMessage is the new version of a message that the user changed.
	// Poller.Run also puts it in Message, so the handler treats it as a new
	// message (Hermes).
	EditedMessage *Message       `json:"edited_message,omitempty"`
	CallbackQuery *CallbackQuery `json:"callback_query,omitempty"`
}

// UnmarshalJSON decodes an update. Then it records, for the message and for the edited
// message, the names of the fields that Message does not read. The second step cannot
// fail the decode, because the poller cannot go past an update that does not decode.
func (u *Update) UnmarshalJSON(b []byte) error {
	// plain has the fields of Update and no UnmarshalJSON method, so this call does not
	// call itself.
	type plain Update
	if err := json.Unmarshal(b, (*plain)(u)); err != nil {
		return err
	}
	var names struct {
		Message       map[string]json.RawMessage `json:"message"`
		EditedMessage map[string]json.RawMessage `json:"edited_message"`
	}
	_ = json.Unmarshal(b, &names)
	if u.Message != nil {
		u.Message.Unread = unreadFieldNames(names.Message)
	}
	if u.EditedMessage != nil {
		u.EditedMessage.Unread = unreadFieldNames(names.EditedMessage)
	}
	return nil
}

// ForumTopicCreated is the service field of a new forum topic.
type ForumTopicCreated struct {
	Name string `json:"name"`
}

// ForumTopicEdited is the service field of a renamed forum topic. Name is empty when only the
// icon changed.
type ForumTopicEdited struct {
	Name string `json:"name"`
}

// Message is a Telegram message, with only the fields that Tether Agent uses.
type Message struct {
	MessageID       int             `json:"message_id"`
	MessageThreadID int             `json:"message_thread_id,omitempty"`
	IsTopicMessage  bool            `json:"is_topic_message,omitempty"`
	From            *User           `json:"from,omitempty"`
	Chat            Chat            `json:"chat"`
	Date            int64           `json:"date,omitempty"`
	ReplyToMessage  *Message        `json:"reply_to_message,omitempty"`
	MediaGroupID    string          `json:"media_group_id,omitempty"`
	Text            string          `json:"text,omitempty"`
	Entities        []MessageEntity `json:"entities,omitempty"`
	Caption         string          `json:"caption,omitempty"`
	CaptionEntities []MessageEntity `json:"caption_entities,omitempty"`
	Photo           []PhotoSize     `json:"photo,omitempty"`
	Document        *Document       `json:"document,omitempty"`
	Voice           *Voice          `json:"voice,omitempty"`
	Video           *Video          `json:"video,omitempty"`
	Audio           *Audio          `json:"audio,omitempty"`
	Sticker         *Sticker        `json:"sticker,omitempty"`
	Location        *Location       `json:"location,omitempty"`
	Venue           *Venue          `json:"venue,omitempty"`
	// RichMessage is the raw rich_message field of the message. It stays raw
	// JSON, so a value with a wrong shape cannot fail the decode of an update
	// batch or of a send reply. richOf parses it.
	RichMessage json.RawMessage `json:"rich_message,omitempty"`
	// The service fields. A service message has no text and no media.
	NewChatMembers    []User `json:"new_chat_members,omitempty"`
	LeftChatMember    *User  `json:"left_chat_member,omitempty"`
	MigrateToChatID   int64  `json:"migrate_to_chat_id,omitempty"`
	MigrateFromChatID int64  `json:"migrate_from_chat_id,omitempty"`
	// ForumTopicCreated and ForumTopicEdited carry the topic name.
	ForumTopicCreated *ForumTopicCreated `json:"forum_topic_created,omitempty"`
	ForumTopicEdited  *ForumTopicEdited  `json:"forum_topic_edited,omitempty"`

	// Unread holds the sorted names of the top-level fields of the message that Message
	// does not read. Only the decoder of Update sets it. It is nil when no name is left.
	Unread []string `json:"-"`

	// rich is the cache of richOf. cacheRich sets it. The JSON decoder does
	// not read it.
	rich *richDoc
}

// knownMessageFields returns the JSON names that Message reads, and the three old names
// of the join and leave fields. It reads the struct tags one time.
var knownMessageFields = sync.OnceValue(func() map[string]bool {
	known := map[string]bool{
		"new_chat_participant":  true,
		"new_chat_member":       true,
		"left_chat_participant": true,
	}
	t := reflect.TypeFor[Message]()
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name != "" && name != "-" {
			known[name] = true
		}
	}
	return known
})

// unreadFieldNames returns the sorted names in fields that Message does not read. It
// returns nil when it finds no name.
func unreadFieldNames(fields map[string]json.RawMessage) []string {
	known := knownMessageFields()
	var out []string
	for name := range fields {
		if !known[name] {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// Chat is the chat of a message.
type Chat struct {
	ID        int64  `json:"id"`
	Type      string `json:"type,omitempty"`
	Title     string `json:"title,omitempty"`
	Username  string `json:"username,omitempty"`
	FirstName string `json:"first_name,omitempty"`
	IsForum   bool   `json:"is_forum,omitempty"`
}

// User is a Telegram user or bot.
type User struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot,omitempty"`
	FirstName string `json:"first_name,omitempty"`
	LastName  string `json:"last_name,omitempty"`
	Username  string `json:"username,omitempty"`
	// CanReadAllGroupMessages is false when BotFather privacy mode is on.
	// Only getMe fills it.
	CanReadAllGroupMessages bool `json:"can_read_all_group_messages,omitempty"`
}

// MessageEntity marks a part of the text, for example a mention or a command.
// Offset and Length count UTF-16 code units.
type MessageEntity struct {
	Type   string `json:"type"`
	Offset int    `json:"offset"`
	Length int    `json:"length"`
	URL    string `json:"url,omitempty"`
	User   *User  `json:"user,omitempty"`
}

// PhotoSize is one size of a photo.
type PhotoSize struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id,omitempty"`
	Width        int    `json:"width,omitempty"`
	Height       int    `json:"height,omitempty"`
	FileSize     int64  `json:"file_size,omitempty"`
}

// Document is a general file.
type Document struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id,omitempty"`
	FileName     string `json:"file_name,omitempty"`
	MimeType     string `json:"mime_type,omitempty"`
	FileSize     int64  `json:"file_size,omitempty"`
}

// Voice is a voice note.
type Voice struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id,omitempty"`
	Duration     int    `json:"duration,omitempty"`
	MimeType     string `json:"mime_type,omitempty"`
	FileSize     int64  `json:"file_size,omitempty"`
}

// Video is a video file.
type Video struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id"`
	FileName     string `json:"file_name,omitempty"`
	MimeType     string `json:"mime_type,omitempty"`
	FileSize     int64  `json:"file_size,omitempty"`
}

// Audio is a music or audio file, not a voice note.
type Audio struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id"`
	FileName     string `json:"file_name,omitempty"`
	MimeType     string `json:"mime_type,omitempty"`
	FileSize     int64  `json:"file_size,omitempty"`
}

// Sticker is a sticker. IsAnimated and IsVideo mark the sticker types that
// are not a static WEBP image.
type Sticker struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id"`
	Emoji        string `json:"emoji,omitempty"`
	SetName      string `json:"set_name,omitempty"`
	IsAnimated   bool   `json:"is_animated,omitempty"`
	IsVideo      bool   `json:"is_video,omitempty"`
	FileSize     int64  `json:"file_size,omitempty"`
}

// Location is a point on the map.
type Location struct {
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
}

// Venue is a named place. A venue message also has a Location field.
type Venue struct {
	Location Location `json:"location"`
	Title    string   `json:"title,omitempty"`
	Address  string   `json:"address,omitempty"`
}

// CallbackQuery is a press on an inline keyboard button.
type CallbackQuery struct {
	ID      string   `json:"id"`
	From    User     `json:"from"`
	Message *Message `json:"message,omitempty"`
	Data    string   `json:"data,omitempty"`
}

// InlineKeyboardMarkup is a keyboard under a message.
type InlineKeyboardMarkup struct {
	InlineKeyboard [][]InlineKeyboardButton `json:"inline_keyboard"`
}

// InlineKeyboardButton is one button of an inline keyboard.
type InlineKeyboardButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data,omitempty"`
}

// BotCommand is one entry of the bot command menu.
type BotCommand struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}

// File is the reply of getFile.
type File struct {
	FileID       string `json:"file_id"`
	FileUniqueID string `json:"file_unique_id,omitempty"`
	FileSize     int64  `json:"file_size,omitempty"`
	FilePath     string `json:"file_path,omitempty"`
}

// ReplyParameters makes a message a reply to another message.
type ReplyParameters struct {
	MessageID                int  `json:"message_id"`
	AllowSendingWithoutReply bool `json:"allow_sending_without_reply,omitempty"`
}

// SendMessageParams are the sendMessage parameters. A zero MessageThreadID is
// left out. Use ThreadParam to set it.
type SendMessageParams struct {
	ChatID             int64                 `json:"chat_id"`
	MessageThreadID    int                   `json:"message_thread_id,omitempty"`
	Text               string                `json:"text"`
	ParseMode          string                `json:"parse_mode,omitempty"`
	ReplyMarkup        *InlineKeyboardMarkup `json:"reply_markup,omitempty"`
	ReplyParameters    *ReplyParameters      `json:"reply_parameters,omitempty"`
	LinkPreviewOptions *LinkPreviewOptions   `json:"link_preview_options,omitempty"`
	// DisableNotification sends the message with no sound. The goal line of a turn in
	// "off" mode uses it.
	DisableNotification bool `json:"disable_notification,omitempty"`
}

// LinkPreviewOptions are the link preview options of a message.
type LinkPreviewOptions struct {
	IsDisabled bool `json:"is_disabled,omitempty"`
}

// noPreview turns off the link preview of a message.
var noPreview = &LinkPreviewOptions{IsDisabled: true}

// InputRichMessage is a rich message to send. Tether Agent uses only the
// Markdown form, which is GitHub Flavored Markdown.
type InputRichMessage struct {
	Markdown string `json:"markdown"`
}

// SendRichMessageParams are the sendRichMessage parameters. A zero
// MessageThreadID is left out. Use ThreadParam to set it.
type SendRichMessageParams struct {
	ChatID          int64                 `json:"chat_id"`
	MessageThreadID int                   `json:"message_thread_id,omitempty"`
	RichMessage     InputRichMessage      `json:"rich_message"`
	ReplyMarkup     *InlineKeyboardMarkup `json:"reply_markup,omitempty"`
}

// EditMessageTextParams are the editMessageText parameters. Set Text for a
// plain edit, or RichMessage for a rich edit. The empty one is left out.
type EditMessageTextParams struct {
	ChatID             int64                 `json:"chat_id"`
	MessageID          int                   `json:"message_id"`
	Text               string                `json:"text,omitempty"`
	ParseMode          string                `json:"parse_mode,omitempty"`
	RichMessage        *InputRichMessage     `json:"rich_message,omitempty"`
	ReplyMarkup        *InlineKeyboardMarkup `json:"reply_markup,omitempty"`
	LinkPreviewOptions *LinkPreviewOptions   `json:"link_preview_options,omitempty"`
}

// SendMessageDraftParams are the sendMessageDraft parameters. DraftID must not
// be zero. The same DraftID updates the same draft.
type SendMessageDraftParams struct {
	ChatID          int64  `json:"chat_id"`
	MessageThreadID int    `json:"message_thread_id,omitempty"`
	DraftID         int64  `json:"draft_id"`
	Text            string `json:"text"`
	ParseMode       string `json:"parse_mode,omitempty"`
}

// ThreadParam returns the message_thread_id to send for threadID, and false
// when the parameter must be left out. Sends reject the General topic id "1",
// but sendChatAction needs it to show the typing bubble in that topic (Hermes).
func ThreadParam(threadID string, forChatAction bool) (int, bool) {
	if threadID == "" || (threadID == generalTopicID && !forChatAction) {
		return 0, false
	}
	v, err := strconv.Atoi(threadID)
	if err != nil {
		return 0, false
	}
	return v, true
}

// envelope is the common reply shape of the Bot API.
type envelope struct {
	OK          bool             `json:"ok"`
	Result      json.RawMessage  `json:"result"`
	ErrorCode   int              `json:"error_code"`
	Description string           `json:"description"`
	Parameters  *replyParameters `json:"parameters"`
}

// replyParameters are the parameters of an error reply.
type replyParameters struct {
	RetryAfter      int   `json:"retry_after"`
	MigrateToChatID int64 `json:"migrate_to_chat_id"`
}

// Call sends params as a JSON POST to the method and decodes the result into
// out. It waits and retries on a rate-limit reply, at most 3 times.
func (c *Client) Call(ctx context.Context, method string, params any, out any) error {
	return c.call(ctx, method, 0, params, out, c.callLimit())
}

// call sends params as a JSON POST to the method. chatID is the chat of the
// call for the pace, or 0 when the call has no chat.
func (c *Client) call(ctx context.Context, method string, chatID int64, params any, out any, timeout time.Duration) error {
	body, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("telegram %s: encode parameters: %w", method, err)
	}
	return c.do(ctx, method, chatID, countedMethod(method), out, timeout, func() (io.Reader, string, func(), error) {
		return bytes.NewReader(body), "application/json", func() {}, nil
	})
}

// Upload sends one file and the text fields as a multipart POST to the method.
// The file goes in the form field fileField.
func (c *Client) Upload(ctx context.Context, method string, fields map[string]string, fileField, path string, out any) error {
	return c.do(ctx, method, uploadChatID(fields), true, out, c.uploadLimit(), func() (io.Reader, string, func(), error) {
		f, err := os.Open(path)
		if err != nil {
			return nil, "", nil, err
		}
		pr, pw := io.Pipe()
		mw := multipart.NewWriter(pw)
		go func() {
			err := writeMultipart(mw, fields, fileField, filepath.Base(path), f)
			_ = f.Close()
			pw.CloseWithError(err)
		}()
		// The cleanup stops the writer goroutine when the request ends early.
		return pr, mw.FormDataContentType(), func() { _ = pr.Close() }, nil
	})
}

// countedMethod reports whether a call of the method uses a place in the
// budget of the chat. Each upload method also uses a place.
func countedMethod(method string) bool {
	switch method {
	case "sendMessage", "sendRichMessage", "editMessageText":
		return true
	}
	return false
}

// uploadChatID returns the chat id of an upload, or 0 when the chat_id field
// is not an integer.
func uploadChatID(fields map[string]string) int64 {
	id, err := strconv.ParseInt(fields["chat_id"], 10, 64)
	if err != nil {
		return 0
	}
	return id
}

func writeMultipart(mw *multipart.Writer, fields map[string]string, fileField, name string, f io.Reader) error {
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			return err
		}
	}
	fw, err := mw.CreateFormFile(fileField, name)
	if err != nil {
		return err
	}
	if _, err := io.Copy(fw, f); err != nil {
		return err
	}
	return mw.Close()
}

// do runs one request with the rate-limit retry loop. newBody makes a fresh
// body for each attempt. chatID is the chat of the call, or 0. A counted call
// takes a place in the budget of the chat before each attempt. An attempt
// whose request did not go out gives its place back. An attempt that got a
// reply, or that failed in the HTTP client, keeps its place, because the
// request can be at Telegram.
func (c *Client) do(ctx context.Context, method string, chatID int64, counted bool, out any, timeout time.Duration,
	newBody func() (io.Reader, string, func(), error)) error {
	paced := c.Pace != nil && chatID != 0
	for attempt := 0; ; attempt++ {
		release := func() {}
		if paced && counted {
			var err error
			if release, err = c.pace(ctx, method, chatID); err != nil {
				return fmt.Errorf("telegram %s: %w", method, err)
			}
		}
		env, sent, err := c.once(ctx, method, timeout, newBody)
		if err != nil {
			if !sent {
				release()
			}
			c.logger().Warn("telegram request failed", "method", method, "err", err.Error())
			return err
		}
		if env.OK {
			if out == nil || len(env.Result) == 0 {
				return nil
			}
			if err := json.Unmarshal(env.Result, out); err != nil {
				return fmt.Errorf("telegram %s: decode result: %w", method, err)
			}
			return nil
		}
		apiErr := &APIError{Code: env.ErrorCode, Description: env.Description}
		if env.Parameters != nil {
			apiErr.RetryAfter = env.Parameters.RetryAfter
			apiErr.MigrateToChatID = env.Parameters.MigrateToChatID
		}
		wait := time.Duration(max(apiErr.RetryAfter, 1)) * time.Second
		// gate is the wait that the inline rule of a noWaitClient copy
		// compares with maxInlineFloodWait. It has no pad.
		gate := wait
		if apiErr.Code == http.StatusTooManyRequests && paced {
			// Record the flood end before the retry check, so that a call
			// with no retry also holds the next calls of the chat.
			c.Pace.NoteFlood(chatID, time.Duration(apiErr.RetryAfter)*time.Second)
			// The flood end can be later than this reply gives, because
			// an earlier 429 of the chat can set it. The retry waits for
			// the flood end with the pad. The gate uses the same end with
			// no pad.
			end := c.Pace.FloodEnd(chatID).Sub(c.paceNow())
			wait = max(wait, end)
			gate = max(gate, end-floodPad)
		}
		if apiErr.Code != http.StatusTooManyRequests || attempt >= maxRetries429 || c.noRetry {
			return fmt.Errorf("telegram %s: %w", method, apiErr)
		}
		if c.inlineWaited != nil {
			if *c.inlineWaited || gate > maxInlineFloodWait {
				// The wait of a paced call includes the pad of the pace.
				// The callers add their own pad, so give them the
				// retry_after of Telegram.
				fe := &floodError{RetryAfter: time.Duration(max(apiErr.RetryAfter, 1)) * time.Second}
				return fmt.Errorf("telegram %s: %w", method, fe)
			}
			*c.inlineWaited = true
		}
		c.logger().Info("telegram rate limit, wait and retry", "method", method, "retry_after_s", apiErr.RetryAfter, "attempt", attempt+1)
		if err := c.wait(ctx, wait); err != nil {
			return fmt.Errorf("telegram %s: %w", method, err)
		}
	}
}

// errNotJSON marks a reply that is not JSON. GetUpdatesN finds it with errors.Is.
var errNotJSON = errors.New("reply is not JSON")

// once sends one request and decodes the reply envelope. A reply that is not
// JSON gives an error with the HTTP status. sent is false when the request
// did not go out: the body or the request could not be made, or ctx ended
// before the send.
func (c *Client) once(ctx context.Context, method string, timeout time.Duration,
	newBody func() (io.Reader, string, func(), error)) (env envelope, sent bool, err error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	body, ctype, cleanup, err := newBody()
	if err != nil {
		return env, false, fmt.Errorf("telegram %s: %w", method, err)
	}
	defer cleanup()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.methodURL(method), body)
	if err != nil {
		return env, false, fmt.Errorf("telegram %s: make request: %w", method, c.clean(err))
	}
	req.Header.Set("Content-Type", ctype)
	if err := ctx.Err(); err != nil {
		return env, false, fmt.Errorf("telegram %s: %w", method, err)
	}
	resp, err := c.hc().Do(req)
	if err != nil {
		return env, true, fmt.Errorf("telegram %s: %w", method, c.clean(err))
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return env, true, fmt.Errorf("telegram %s: read reply: %w", method, c.clean(err))
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		if resp.StatusCode == http.StatusTooManyRequests {
			// A 429 with a body that is not JSON still gets the retry. It
			// has no retry_after, so it gets defaultRetryAfter.
			return envelope{ErrorCode: http.StatusTooManyRequests, Description: "Too Many Requests",
				Parameters: &replyParameters{RetryAfter: int(defaultRetryAfter / time.Second)}}, true, nil
		}
		return env, true, fmt.Errorf("telegram %s: HTTP %d: %w", method, resp.StatusCode, errNotJSON)
	}
	if !env.OK && env.ErrorCode == 0 {
		env.ErrorCode = resp.StatusCode
	}
	return env, true, nil
}

// GetMe returns the bot user.
func (c *Client) GetMe(ctx context.Context) (User, error) {
	var u User
	err := c.Call(ctx, "getMe", struct{}{}, &u)
	return u, err
}

// WebhookInfo is the part of the getWebhookInfo reply that tether reads.
type WebhookInfo struct {
	URL                string `json:"url"`
	PendingUpdateCount int    `json:"pending_update_count"`
}

// GetWebhookInfo returns the webhook state of the bot. PendingUpdateCount is the number of
// updates that wait in Telegram. The call sends nothing to a chat, so it uses no chat budget.
func (c *Client) GetWebhookInfo(ctx context.Context) (WebhookInfo, error) {
	var w WebhookInfo
	err := c.Call(ctx, "getWebhookInfo", struct{}{}, &w)
	return w, err
}

// GetUpdates long-polls for updates from offset. The request deadline is
// timeoutS + 10 seconds.
func (c *Client) GetUpdates(ctx context.Context, offset int64, timeoutS int) ([]Update, error) {
	return c.GetUpdatesN(ctx, offset, timeoutS, 0)
}

// UnreadableError is a getUpdates reply that the client cannot read: the reply is not
// JSON, or the result does not decode. A new call with the same offset gives the same
// error, so the poller must not only try again. HasID is true when the reply has exactly
// one update and its update_id could be read. UpdateID is then that id.
type UnreadableError struct {
	UpdateID int64
	HasID    bool
	Err      error
}

// Error returns the text of Err.
func (e *UnreadableError) Error() string {
	if e.Err == nil {
		return "telegram getUpdates: the reply cannot be read"
	}
	return e.Err.Error()
}

// Unwrap returns Err.
func (e *UnreadableError) Unwrap() error { return e.Err }

// GetUpdatesN is GetUpdates with a limit for the number of updates in the reply. A limit
// of 0 sends no limit, and Telegram then sends up to 100 updates. It returns an
// *UnreadableError when the reply is not JSON or the result does not decode.
func (c *Client) GetUpdatesN(ctx context.Context, offset int64, timeoutS, limit int) ([]Update, error) {
	params := map[string]any{
		"offset":          offset,
		"timeout":         timeoutS,
		"allowed_updates": []string{"message", "edited_message", "callback_query"},
	}
	if limit > 0 {
		params["limit"] = limit
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutS+10)*time.Second)
	defer cancel()
	var raw json.RawMessage
	if err := c.call(ctx, "getUpdates", 0, params, &raw, 0); err != nil {
		if errors.Is(err, errNotJSON) {
			return nil, &UnreadableError{Err: err}
		}
		return nil, err
	}
	if len(raw) == 0 {
		return nil, nil
	}
	var ups []Update
	err := json.Unmarshal(raw, &ups)
	if err == nil {
		return ups, nil
	}
	ue := &UnreadableError{Err: fmt.Errorf("telegram getUpdates: decode result: %w", err)}
	var ids []struct {
		UpdateID int64 `json:"update_id"`
	}
	if json.Unmarshal(raw, &ids) == nil && len(ids) == 1 && ids[0].UpdateID != 0 {
		ue.UpdateID, ue.HasID = ids[0].UpdateID, true
	}
	return nil, ue
}

// SendMessage sends a text message.
func (c *Client) SendMessage(ctx context.Context, p SendMessageParams) (Message, error) {
	var m Message
	err := c.call(ctx, "sendMessage", p.ChatID, p, &m, c.callLimit())
	return m, err
}

// SendForceReply sends a plain text that opens the reply field of the user. placeholder is
// the hint in the empty field. The message cannot be edited later.
func (c *Client) SendForceReply(ctx context.Context, chatID int64, text, placeholder string) (Message, error) {
	params := map[string]any{
		"chat_id": chatID,
		"text":    text,
		"reply_markup": map[string]any{
			"force_reply":             true,
			"selective":               true,
			"input_field_placeholder": placeholder,
		},
	}
	var m Message
	err := c.call(ctx, "sendMessage", chatID, params, &m, c.callLimit())
	return m, err
}

// SendRichMessage sends a rich message, for example a Markdown table.
func (c *Client) SendRichMessage(ctx context.Context, p SendRichMessageParams) (Message, error) {
	var m Message
	err := c.call(ctx, "sendRichMessage", p.ChatID, p, &m, c.callLimit())
	return m, err
}

// EditMessageText replaces the text of a message.
func (c *Client) EditMessageText(ctx context.Context, p EditMessageTextParams) (Message, error) {
	var m Message
	err := c.call(ctx, "editMessageText", p.ChatID, p, &m, c.callLimit())
	return m, err
}

// DeleteMessage deletes a message.
func (c *Client) DeleteMessage(ctx context.Context, chatID int64, messageID int) error {
	return c.call(ctx, "deleteMessage", chatID, map[string]any{"chat_id": chatID, "message_id": messageID}, nil, c.callLimit())
}

// SendChatAction shows a chat action, for example "typing". A zero threadID
// is left out. Get threadID from ThreadParam(id, true).
func (c *Client) SendChatAction(ctx context.Context, chatID int64, threadID int, action string) error {
	params := map[string]any{"chat_id": chatID, "action": action}
	if threadID != 0 {
		params["message_thread_id"] = threadID
	}
	return c.call(ctx, "sendChatAction", chatID, params, nil, c.callLimit())
}

// SendMessageDraft streams a draft of a message in a private chat.
func (c *Client) SendMessageDraft(ctx context.Context, p SendMessageDraftParams) error {
	return c.call(ctx, "sendMessageDraft", p.ChatID, p, nil, c.callLimit())
}

// AnswerCallbackQuery answers a button press. An empty text shows nothing.
func (c *Client) AnswerCallbackQuery(ctx context.Context, callbackID, text string, showAlert bool) error {
	params := map[string]any{"callback_query_id": callbackID}
	if text != "" {
		params["text"] = text
	}
	if showAlert {
		params["show_alert"] = true
	}
	return c.Call(ctx, "answerCallbackQuery", params, nil)
}

// SetMyCommands sets the bot command menu.
func (c *Client) SetMyCommands(ctx context.Context, cmds []BotCommand) error {
	return c.Call(ctx, "setMyCommands", map[string]any{"commands": cmds}, nil)
}

// GetFile returns the download path of a file.
func (c *Client) GetFile(ctx context.Context, fileID string) (File, error) {
	var f File
	err := c.Call(ctx, "getFile", map[string]any{"file_id": fileID}, &f)
	return f, err
}

// GetChat returns the type and the title of a chat. The call sends nothing to the chat, so it
// uses no chat budget.
func (c *Client) GetChat(ctx context.Context, chatID int64) (Chat, error) {
	var chat Chat
	err := c.Call(ctx, "getChat", map[string]any{"chat_id": chatID}, &chat)
	return chat, err
}

// DownloadFile saves the file at filePath (from GetFile) to dst. It writes a
// temporary file first and renames it, so dst is never partial.
func (c *Client) DownloadFile(ctx context.Context, filePath, dst string) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.uploadLimit())
		defer cancel()
	}
	u := strings.TrimRight(c.base(), "/") + "/file/bot" + c.Token + "/" + strings.TrimLeft(filePath, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return fmt.Errorf("telegram download: make request: %w", c.clean(err))
	}
	resp, err := c.hc().Do(req)
	if err != nil {
		err = c.clean(err)
		c.logger().Warn("telegram download failed", "err", err.Error())
		return fmt.Errorf("telegram download: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("telegram download: HTTP %d", resp.StatusCode)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return fmt.Errorf("telegram download: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".dl-*")
	if err != nil {
		return fmt.Errorf("telegram download: %w", err)
	}
	if _, err := io.Copy(tmp, resp.Body); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("telegram download: %w", c.clean(err))
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("telegram download: %w", err)
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("telegram download: %w", err)
	}
	return nil
}

func (c *Client) methodURL(method string) string {
	return strings.TrimRight(c.base(), "/") + "/bot" + c.Token + "/" + method
}

func (c *Client) base() string {
	if c.BaseURL == "" {
		return DefaultBaseURL
	}
	return c.BaseURL
}

func (c *Client) hc() *http.Client {
	if c.HC == nil {
		return defaultHC
	}
	return c.HC
}

func (c *Client) logger() *slog.Logger {
	if c.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return c.Log
}

func (c *Client) wait(ctx context.Context, d time.Duration) error {
	if c.sleep != nil {
		return c.sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// pace takes a place in the budget of the chat for one counted call. A
// holding class never waits: it returns a *paceHold. A blocking class waits
// for its place with ctx. The release function gives the place back, for
// a request that does not go out. On an error, pace takes no place.
func (c *Client) pace(ctx context.Context, method string, chatID int64) (release func(), err error) {
	class := c.classFor(method)
	if class == paceQueue || class == paceInterim {
		wait, release := c.Pace.TryReserve(chatID, class)
		if wait > 0 {
			c.logger().Debug("telegram pace hold", "method", method, "chat", chatID, "wait_s", wait.Seconds())
			return nil, &paceHold{Wait: wait}
		}
		return release, nil
	}
	for {
		if class == paceWait {
			// Wait with no record until the place is near. A far record
			// would also hold the reply class, because each call keeps the
			// slot after the last record.
			if place := c.Pace.Next(chatID, class); place > paceSlot {
				if err := c.paceSleep(ctx, method, chatID, place, place-paceSlot); err != nil {
					return nil, err
				}
				continue
			}
		}
		wait, release := c.Pace.Reserve(chatID, class)
		if wait == 0 {
			return release, nil
		}
		if err := c.paceSleep(ctx, method, chatID, wait, wait); err != nil {
			release()
			return nil, err
		}
		if !c.Pace.FloodEnd(chatID).After(c.paceNow()) {
			return release, nil
		}
		// A 429 during the wait moved the flood end. Take a new place after it.
		release()
	}
}

// paceSleep sleeps for d of a pace wait. place is the wait until the place
// of the call. It fails at once with a *paceHold when ctx ends before the
// place, because a sleep to the deadline gives the same failure later.
func (c *Client) paceSleep(ctx context.Context, method string, chatID int64, place, d time.Duration) error {
	if dl, ok := ctx.Deadline(); ok && time.Until(dl) < place {
		return &paceHold{Wait: place}
	}
	if place > paceLogWait {
		c.logger().Info("telegram pace wait", "method", method, "chat", chatID, "wait_s", place.Seconds())
	}
	return c.wait(ctx, d)
}

// paceNow returns the current time of the pace.
func (c *Client) paceNow() time.Time {
	if c.Pace != nil && c.Pace.Now != nil {
		return c.Pace.Now()
	}
	return time.Now()
}

// classFor returns the pace class of a counted call of the method. With
// paceDefault, an edit is a reply and every other call waits.
func (c *Client) classFor(method string) paceClass {
	if c.class != paceDefault {
		return c.class
	}
	if method == "editMessageText" {
		return paceReply
	}
	return paceWait
}

// withClass returns a copy of c whose counted calls use the class. The copy
// shares the pace and keeps the sleep function.
func withClass(c *Client, class paceClass) *Client {
	cc := *c
	cc.class = class
	return &cc
}

// replyClient returns a copy of c for a direct reply to the user. Its calls
// wait for the slot and the flood end, but not for the group window.
func replyClient(c *Client) *Client {
	return withClass(c, paceReply)
}

// queueClient returns a copy of c for a send that can wait in a queue. When
// the chat budget is full, a call fails at once with a *paceHold.
func queueClient(c *Client) *Client {
	return withClass(noWaitClient(c), paceQueue)
}

// interimClient returns a copy of c for a preview or status edit. It can use
// only a part of the group window, and it holds like queueClient.
func interimClient(c *Client) *Client {
	return withClass(noWaitClient(c), paceInterim)
}

// finalEditClient returns a copy of c for the final edit after a flood. It
// waits like replyClient, but it returns the first 429 with no retry.
func finalEditClient(c *Client) *Client {
	cc := withClass(c, paceReply)
	cc.noRetry = true
	return cc
}

// clean removes the request URL from err, because the URL holds the bot token.
// It keeps the error chain when the token is not in the remaining text.
func (c *Client) clean(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	if c.Token != "" && strings.Contains(err.Error(), c.Token) {
		return errors.New(strings.ReplaceAll(err.Error(), c.Token, "<token>"))
	}
	return err
}
