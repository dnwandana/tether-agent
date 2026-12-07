package telegram

import (
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
)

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
