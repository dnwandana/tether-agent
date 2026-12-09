package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var ctx = context.Background()

// tgServer starts a fake Bot API. The handler gets the method name and the
// decoded JSON body, and returns the "result" value of an ok reply.
func tgServer(t *testing.T, h func(method string, body map[string]any) any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method %s, want POST", r.Method)
		}
		parts := strings.Split(r.URL.Path, "/")
		method := parts[len(parts)-1]
		body := map[string]any{}
		if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode body: %v", err)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": h(method, body)})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCallPathAndJSON(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("content type %q", ct)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["chat_id"].(float64) != 42 || body["text"] != "hi" {
			t.Errorf("body %v", body)
		}
		if _, ok := body["message_thread_id"]; ok {
			t.Errorf("zero thread id must be left out: %v", body)
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":7,"chat":{"id":42}}}`)
	}))
	defer srv.Close()
	m, err := (&Client{Token: "T", BaseURL: srv.URL, HC: srv.Client()}).SendMessage(ctx, SendMessageParams{ChatID: 42, Text: "hi"})
	if err != nil || m.MessageID != 7 || m.Chat.ID != 42 {
		t.Fatal(m, err)
	}
	if path != "/botT/sendMessage" {
		t.Fatalf("path %q", path)
	}
}

func TestGetWebhookInfo(t *testing.T) {
	srv := tgServer(t, func(method string, _ map[string]any) any {
		if method != "getWebhookInfo" {
			t.Errorf("method %q", method)
		}
		return map[string]any{"url": "", "has_custom_certificate": false, "pending_update_count": 7}
	})
	c := &Client{Token: "T", BaseURL: srv.URL, HC: srv.Client()}
	info, err := c.GetWebhookInfo(ctx)
	if err != nil || info.PendingUpdateCount != 7 || info.URL != "" {
		t.Fatal(info, err)
	}
}

func TestTypedHelpers(t *testing.T) {
	var seen []string
	srv := tgServer(t, func(method string, body map[string]any) any {
		seen = append(seen, method)
		switch method {
		case "getMe":
			return map[string]any{"id": 99, "is_bot": true, "username": "tether_bot"}
		case "getUpdates":
			if body["offset"].(float64) != 5 || body["timeout"].(float64) != 0 {
				t.Errorf("getUpdates body %v", body)
			}
			return []any{map[string]any{"update_id": 5, "message": map[string]any{
				"message_id": 1, "message_thread_id": 17585, "is_topic_message": true,
				"chat": map[string]any{"id": -100, "type": "supergroup", "is_forum": true},
				"from": map[string]any{"id": 7, "first_name": "Ana"},
				"text": "@tether_bot hi", "entities": []any{map[string]any{"type": "mention", "offset": 0, "length": 11}},
				"reply_to_message": map[string]any{"message_id": 0, "chat": map[string]any{"id": -100}},
			}}}
		case "sendChatAction":
			if body["message_thread_id"].(float64) != 1 || body["action"] != "typing" {
				t.Errorf("sendChatAction body %v", body)
			}
			return true
		case "getFile":
			return map[string]any{"file_id": "F", "file_path": "photos/a.jpg"}
		case "editMessageText":
			return map[string]any{"message_id": 2, "chat": map[string]any{"id": 1}}
		}
		return true
	})
	c := &Client{Token: "T", BaseURL: srv.URL, HC: srv.Client()}
	me, err := c.GetMe(ctx)
	if err != nil || me.Username != "tether_bot" || me.ID != 99 {
		t.Fatal(me, err)
	}
	ups, err := c.GetUpdates(ctx, 5, 0)
	if err != nil || len(ups) != 1 {
		t.Fatal(ups, err)
	}
	m := ups[0].Message
	if m.MessageThreadID != 17585 || !m.IsTopicMessage || !m.Chat.IsForum || m.ReplyToMessage == nil || m.Entities[0].Type != "mention" || m.From.FirstName != "Ana" {
		t.Fatalf("%+v", m)
	}
	if err := c.SendChatAction(ctx, -100, 1, "typing"); err != nil {
		t.Fatal(err)
	}
	f, err := c.GetFile(ctx, "F")
	if err != nil || f.FilePath != "photos/a.jpg" {
		t.Fatal(f, err)
	}
	if err := c.SetMyCommands(ctx, []BotCommand{{Command: "new", Description: "Start a new session."}}); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteMessage(ctx, 1, 2); err != nil {
		t.Fatal(err)
	}
	if err := c.AnswerCallbackQuery(ctx, "cb", "ok", false); err != nil {
		t.Fatal(err)
	}
	if err := c.SendMessageDraft(ctx, SendMessageDraftParams{ChatID: 1, DraftID: 3, Text: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.EditMessageText(ctx, EditMessageTextParams{ChatID: 1, MessageID: 2, Text: "y"}); err != nil {
		t.Fatal(err)
	}
	want := "getMe getUpdates sendChatAction getFile setMyCommands deleteMessage answerCallbackQuery sendMessageDraft editMessageText"
	if strings.Join(seen, " ") != want {
		t.Fatal(seen)
	}
}

func TestRetryAfter429(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 1","parameters":{"retry_after":1}}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":8,"chat":{"id":1}}}`)
	}))
	defer srv.Close()
	start := time.Now()
	m, err := (&Client{Token: "T", BaseURL: srv.URL, HC: srv.Client()}).SendMessage(ctx, SendMessageParams{ChatID: 1, Text: "x"})
	if err != nil || m.MessageID != 8 {
		t.Fatal(m, err)
	}
	if time.Since(start) < time.Second {
		t.Fatal("did not wait retry_after")
	}
	if n.Load() != 2 {
		t.Fatal("calls", n.Load())
	}
}

// TestNonJSON429UsesDefaultRetryAfter checks that a 429 with a body that is
// not JSON goes through the flood path with defaultRetryAfter.
func TestNonJSON429UsesDefaultRetryAfter(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, "<html>429 Too Many Requests</html>")
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":8,"chat":{"id":42}}}`)
	}))
	defer srv.Close()
	clk := newFakeClock()
	c := &Client{Token: "T", BaseURL: srv.URL, HC: srv.Client(), Pace: NewChatPace()}
	c.Pace.Now = clk.Now
	c.sleep = func(_ context.Context, d time.Duration) error {
		clk.Advance(d)
		return nil
	}
	start := clk.Now()
	if _, err := c.SendMessage(ctx, SendMessageParams{ChatID: 42, Text: "x"}); err != nil {
		t.Fatal(err)
	}
	if got := clk.Now().Sub(start); got != defaultRetryAfter+floodPad {
		t.Fatal("retry wait", got)
	}
	if got := c.Pace.FloodEnd(42).Sub(start); got != defaultRetryAfter+floodPad {
		t.Fatal("flood end", got)
	}
	// A status call does not wait so long inline.
	n.Store(0)
	clk.Advance(time.Minute)
	_, err := noWaitClient(c).EditMessageText(ctx, EditMessageTextParams{ChatID: 42, MessageID: 8, Text: "y"})
	if d, ok := floodWait(err); !ok || d != defaultRetryAfter {
		t.Fatal(err)
	}
	if n.Load() != 1 {
		t.Fatal("calls", n.Load())
	}
}

func TestRetryAfterGivesUpAfterThree(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		_, _ = io.WriteString(w, `{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":0}}`)
	}))
	defer srv.Close()
	c := &Client{Token: "T", BaseURL: srv.URL, HC: srv.Client()}
	c.sleep = func(context.Context, time.Duration) error { return nil }
	err := c.Call(ctx, "sendMessage", map[string]any{"chat_id": 1}, nil)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != 429 {
		t.Fatal(err)
	}
	if n.Load() != 4 {
		t.Fatal("want 1 call + 3 retries, got", n.Load())
	}
}

func TestAPIErrorDescription(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"Bad Request: can't parse entities"}`)
	}))
	defer srv.Close()
	_, err := (&Client{Token: "T", BaseURL: srv.URL, HC: srv.Client()}).SendMessage(ctx, SendMessageParams{ChatID: 1, Text: "*"})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != 400 || ae.Description != "Bad Request: can't parse entities" {
		t.Fatal(err)
	}
	if !strings.Contains(err.Error(), "sendMessage") {
		t.Fatal("error must name the method:", err)
	}
}

func TestThreadParamGeneralTopic(t *testing.T) {
	if _, ok := ThreadParam("1", false); ok {
		t.Fatal("omit for sends")
	}
	if v, ok := ThreadParam("1", true); !ok || v != 1 {
		t.Fatal("keep for chat action")
	}
	if v, ok := ThreadParam("17585", false); !ok || v != 17585 {
		t.Fatal(v, ok)
	}
	if _, ok := ThreadParam("", true); ok {
		t.Fatal("empty thread id")
	}
	if _, ok := ThreadParam("abc", false); ok {
		t.Fatal("bad thread id")
	}
}

func TestTokenNeverLogged(t *testing.T) {
	const token = "123:T0KEN"
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	// The transport fails every request. net/http then wraps the error in a
	// *url.Error that holds the full URL with the token.
	hc := &http.Client{Transport: failTransport{}}
	c := &Client{Token: token, BaseURL: "http://127.0.0.1:1", HC: hc, Log: log}
	_, err := c.GetMe(ctx)
	if err == nil {
		t.Fatal("want an error")
	}
	if strings.Contains(err.Error(), "T0KEN") {
		t.Fatal("token in error:", err)
	}
	if !strings.Contains(err.Error(), "getMe") {
		t.Fatal("error must name the method:", err)
	}
	if buf.Len() == 0 {
		t.Fatal("want a log line for the request error")
	}
	if strings.Contains(buf.String(), "T0KEN") {
		t.Fatal("token in log:", buf.String())
	}
	err = c.DownloadFile(ctx, "a/b.jpg", filepath.Join(t.TempDir(), "x"))
	if err == nil || strings.Contains(err.Error(), "T0KEN") {
		t.Fatal("download error:", err)
	}
}

type failTransport struct{}

func (failTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("connection refused")
}

func TestUploadMultipart(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "pic.png")
	if err := os.WriteFile(p, []byte("PNGDATA"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/sendPhoto") {
			t.Errorf("path %s", r.URL.Path)
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("parse: %v", err)
		}
		if r.FormValue("chat_id") != "42" || r.FormValue("caption") != "c" {
			t.Errorf("fields %v", r.MultipartForm.Value)
		}
		f, fh, err := r.FormFile("photo")
		if err != nil {
			t.Errorf("file: %v", err)
		} else {
			b, _ := io.ReadAll(f)
			if string(b) != "PNGDATA" || fh.Filename != "pic.png" {
				t.Errorf("file %q %q", b, fh.Filename)
			}
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":9,"chat":{"id":42}}}`)
	}))
	defer srv.Close()
	var m Message
	err := (&Client{Token: "T", BaseURL: srv.URL, HC: srv.Client()}).Upload(ctx, "sendPhoto", map[string]string{"chat_id": "42", "caption": "c"}, "photo", p, &m)
	if err != nil || m.MessageID != 9 {
		t.Fatal(m, err)
	}
}

func TestDownloadFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/file/botT/photos/a.jpg" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, "JPEG")
	}))
	defer srv.Close()
	c := &Client{Token: "T", BaseURL: srv.URL, HC: srv.Client()}
	dst := filepath.Join(t.TempDir(), "sub", "a.jpg")
	if err := c.DownloadFile(ctx, "photos/a.jpg", dst); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(dst)
	if err != nil || string(b) != "JPEG" {
		t.Fatal(string(b), err)
	}
	if err := c.DownloadFile(ctx, "missing", filepath.Join(t.TempDir(), "m")); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatal(err)
	}
}

func TestGetUpdatesAsksForEditedMessages(t *testing.T) {
	var allowed []any
	srv := tgServer(t, func(method string, body map[string]any) any {
		allowed, _ = body["allowed_updates"].([]any)
		return []any{map[string]any{
			"update_id": 9,
			"edited_message": map[string]any{
				"message_id": 4, "chat": map[string]any{"id": 6, "type": "private"}, "text": "fixed text",
			},
		}}
	})
	c := &Client{Token: "T", BaseURL: srv.URL, HC: srv.Client()}
	ups, err := c.GetUpdates(ctx, 9, 0)
	if err != nil || len(ups) != 1 {
		t.Fatal(ups, err)
	}
	if !reflect.DeepEqual(allowed, []any{"message", "edited_message", "callback_query"}) {
		t.Fatal(allowed)
	}
	if e := ups[0].EditedMessage; e == nil || e.MessageID != 4 || e.Text != "fixed text" || ups[0].Message != nil {
		t.Fatalf("%+v", ups[0])
	}
}

func TestSendRichMessageBody(t *testing.T) {
	var gotMethod string
	var got map[string]any
	srv := tgServer(t, func(method string, body map[string]any) any {
		gotMethod, got = method, body
		return map[string]any{"message_id": 5, "chat": map[string]any{"id": 42}}
	})
	c := &Client{Token: "T", BaseURL: srv.URL, HC: srv.Client()}
	kb := &InlineKeyboardMarkup{InlineKeyboard: [][]InlineKeyboardButton{{{Text: "Today", CallbackData: "cmd:1:usage today"}}}}
	m, err := c.SendRichMessage(ctx, SendRichMessageParams{
		ChatID: 42, MessageThreadID: 7,
		RichMessage: InputRichMessage{Markdown: "| a |\n|--|\n| 1 |"},
		ReplyMarkup: kb,
	})
	if err != nil || m.MessageID != 5 {
		t.Fatal(m, err)
	}
	if gotMethod != "sendRichMessage" {
		t.Fatalf("method %q", gotMethod)
	}
	if got["chat_id"] != float64(42) || got["message_thread_id"] != float64(7) {
		t.Fatalf("body %v", got)
	}
	if !reflect.DeepEqual(got["rich_message"], map[string]any{"markdown": "| a |\n|--|\n| 1 |"}) {
		t.Fatalf("rich_message %v", got["rich_message"])
	}
	if _, ok := got["reply_markup"]; !ok {
		t.Fatalf("no reply_markup: %v", got)
	}
}

func TestEditMessageTextRich(t *testing.T) {
	var gotMethod string
	var got map[string]any
	srv := tgServer(t, func(method string, body map[string]any) any {
		gotMethod, got = method, body
		return map[string]any{"message_id": 9, "chat": map[string]any{"id": 42}}
	})
	c := &Client{Token: "T", BaseURL: srv.URL, HC: srv.Client()}
	if _, err := c.EditMessageText(ctx, EditMessageTextParams{ChatID: 42, MessageID: 9, RichMessage: &InputRichMessage{Markdown: "x"}}); err != nil {
		t.Fatal(err)
	}
	if gotMethod != "editMessageText" {
		t.Fatalf("method %q", gotMethod)
	}
	if !reflect.DeepEqual(got["rich_message"], map[string]any{"markdown": "x"}) {
		t.Fatalf("rich_message %v", got["rich_message"])
	}
	if _, ok := got["text"]; ok {
		t.Fatalf("rich edit must leave out text: %v", got)
	}
}

func TestEditMessageTextPlainUnchanged(t *testing.T) {
	var got map[string]any
	srv := tgServer(t, func(method string, body map[string]any) any {
		got = body
		return map[string]any{"message_id": 9, "chat": map[string]any{"id": 42}}
	})
	c := &Client{Token: "T", BaseURL: srv.URL, HC: srv.Client()}
	if _, err := c.EditMessageText(ctx, EditMessageTextParams{ChatID: 42, MessageID: 9, Text: "hi", ParseMode: "MarkdownV2"}); err != nil {
		t.Fatal(err)
	}
	if got["text"] != "hi" || got["parse_mode"] != "MarkdownV2" {
		t.Fatalf("body %v", got)
	}
	if _, ok := got["rich_message"]; ok {
		t.Fatalf("plain edit must leave out rich_message: %v", got)
	}
}

func TestDecodeMediaFields(t *testing.T) {
	raw := `{"message_id":1,"chat":{"id":1,"type":"private"},
	 "video":{"file_id":"v1","file_unique_id":"uv","file_name":"clip.mp4","mime_type":"video/mp4","file_size":10},
	 "audio":{"file_id":"a1","file_unique_id":"ua","file_name":"meeting.mp3","mime_type":"audio/mpeg","file_size":20},
	 "sticker":{"file_id":"s1","file_unique_id":"us","emoji":"😂","set_name":"DuckPack","is_animated":true,"is_video":false,"file_size":30},
	 "location":{"latitude":-6.2088,"longitude":106.8456},
	 "venue":{"location":{"latitude":1.5,"longitude":2.5},"title":"Cafe","address":"Main St 1"}}`
	var m Message
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	if m.Video == nil || m.Video.FileName != "clip.mp4" || m.Video.MimeType != "video/mp4" || m.Video.FileSize != 10 {
		t.Fatalf("video %+v", m.Video)
	}
	if m.Audio == nil || m.Audio.FileUniqueID != "ua" || m.Audio.FileName != "meeting.mp3" {
		t.Fatalf("audio %+v", m.Audio)
	}
	if s := m.Sticker; s == nil || s.Emoji != "😂" || s.SetName != "DuckPack" || !s.IsAnimated || s.IsVideo {
		t.Fatalf("sticker %+v", s)
	}
	if m.Location == nil || m.Location.Latitude != -6.2088 || m.Location.Longitude != 106.8456 {
		t.Fatalf("location %+v", m.Location)
	}
	if v := m.Venue; v == nil || v.Title != "Cafe" || v.Address != "Main St 1" || v.Location.Latitude != 1.5 {
		t.Fatalf("venue %+v", v)
	}
}

func TestAPIErrorMigratedChat(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"Bad Request: group chat was upgraded to a supergroup chat","parameters":{"migrate_to_chat_id":-1001234567890}}`)
	}))
	defer srv.Close()
	_, err := (&Client{Token: "T", BaseURL: srv.URL, HC: srv.Client()}).SendMessage(ctx, SendMessageParams{ChatID: -1234567890, Text: "hi"})
	var ae *APIError
	if !errors.As(err, &ae) || ae.MigrateToChatID != -1001234567890 || ae.Code != 400 {
		t.Fatal(err)
	}
	want := "telegram sendMessage: telegram API error 400: the group chat moved to chat id -1001234567890. " +
		"Put the new id in the config, then run /sethome in the new chat."
	if err.Error() != want {
		t.Fatalf("%q", err.Error())
	}
}

func TestDefaultClientKeepsMoreIdleConnections(t *testing.T) {
	tr, ok := defaultHC.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport %T", defaultHC.Transport)
	}
	if tr.MaxIdleConnsPerHost != maxIdleConnsPerHost || tr.Proxy == nil {
		t.Fatal(tr.MaxIdleConnsPerHost, tr.Proxy == nil)
	}
}

// decodeUpdate decodes raw as an Update.
func decodeUpdate(t *testing.T, raw string) Update {
	t.Helper()
	var u Update
	if err := json.Unmarshal([]byte(raw), &u); err != nil {
		t.Fatal(err)
	}
	return u
}

func TestUnreadFieldNames(t *testing.T) {
	const head = `"message_id":1,"from":{"id":5,"first_name":"U"},"chat":{"id":5,"type":"private"},"date":1`
	cases := []struct {
		name, fields string
		want         []string
	}{
		{"video note", `,"video_note":{"file_id":"v","length":240,"duration":3}`, []string{"video_note"}},
		{"poll and dice", `,"poll":{"id":"1"},"dice":{"emoji":"🎲","value":3}`, []string{"dice", "poll"}},
		{"plain text", `,"text":"hi","entities":[{"type":"bold","offset":0,"length":2}]`, nil},
		{"join with the old names", `,"new_chat_members":[{"id":7}],"new_chat_participant":{"id":7},"new_chat_member":{"id":7}`, nil},
		{"leave with the old name", `,"left_chat_member":{"id":7},"left_chat_participant":{"id":7}`, nil},
		{"rich message", `,"rich_message":{"blocks":[{"type":"divider"}]}`, nil},
		{"rich message and pin", `,"rich_message":{"blocks":[]},"pinned_message":{"message_id":2,"chat":{"id":5}}`, []string{"pinned_message"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			u := decodeUpdate(t, `{"update_id":3,"message":{`+head+c.fields+`}}`)
			if u.UpdateID != 3 || u.Message == nil || u.Message.MessageID != 1 || u.Message.Chat.ID != 5 {
				t.Fatalf("%+v", u)
			}
			if !reflect.DeepEqual(u.Message.Unread, c.want) {
				t.Fatalf("unread %#v, want %#v", u.Message.Unread, c.want)
			}
		})
	}
}

func TestUnreadFieldNamesOfAnEdit(t *testing.T) {
	u := decodeUpdate(t, `{"update_id":4,"edited_message":{"message_id":1,"chat":{"id":5,"type":"private"},"date":1,"edit_date":2,"video_note":{"file_id":"v"}}}`)
	if u.Message != nil || u.EditedMessage == nil {
		t.Fatalf("%+v", u)
	}
	if want := []string{"edit_date", "video_note"}; !reflect.DeepEqual(u.EditedMessage.Unread, want) {
		t.Fatalf("unread %#v, want %#v", u.EditedMessage.Unread, want)
	}
}

func TestUnreadFieldNamesInABatch(t *testing.T) {
	var ups []Update
	raw := `[{"update_id":1,"message":{"message_id":1,"chat":{"id":5},"text":"a"}},
	 {"update_id":2,"message":{"message_id":2,"chat":{"id":5},"contact":{"phone_number":"1"}}}]`
	if err := json.Unmarshal([]byte(raw), &ups); err != nil || len(ups) != 2 {
		t.Fatal(ups, err)
	}
	if ups[0].Message.Unread != nil || !reflect.DeepEqual(ups[1].Message.Unread, []string{"contact"}) {
		t.Fatalf("%#v %#v", ups[0].Message.Unread, ups[1].Message.Unread)
	}
}

// Only the decoder of Update reads the field names, and only for message and edited_message.
func TestUnreadIsNotSetInOtherPlaces(t *testing.T) {
	u := decodeUpdate(t, `{"update_id":5,"message":{"message_id":2,"chat":{"id":5},"text":"x",
	 "reply_to_message":{"message_id":1,"chat":{"id":5},"poll":{"id":"1"}}}}`)
	if u.Message.Unread != nil || u.Message.ReplyToMessage == nil || u.Message.ReplyToMessage.Unread != nil {
		t.Fatalf("%+v", u.Message)
	}
	// A callback update with a wrong rich_message decodes with no error.
	u = decodeUpdate(t, `{"update_id":6,"callback_query":{"id":"q","from":{"id":5},"data":"d",
	 "message":{"message_id":1,"chat":{"id":5},"rich_message":5,"poll":{"id":"1"}}}}`)
	if u.UpdateID != 6 || u.CallbackQuery == nil || u.CallbackQuery.Message == nil || u.CallbackQuery.Message.Unread != nil {
		t.Fatalf("%+v", u)
	}
	// The reply of a send call is a Message. It decodes with no error and gets no names.
	var m Message
	err := json.Unmarshal([]byte(`{"message_id":9,"chat":{"id":5},"rich_message":5,"video_note":{"file_id":"v"}}`), &m)
	if err != nil || m.MessageID != 9 || m.Unread != nil {
		t.Fatal(m, err)
	}
}

func TestUpdateRoundTrip(t *testing.T) {
	in := Update{
		UpdateID: 9,
		Message: &Message{MessageID: 4, From: &User{ID: 5, FirstName: "U"}, Chat: Chat{ID: 6, Type: "private"}, Date: 1,
			Text: "hi @bot", Entities: []MessageEntity{{Type: "mention", Offset: 3, Length: 4}},
			ReplyToMessage: &Message{MessageID: 3, Chat: Chat{ID: 6}},
			RichMessage:    json.RawMessage(`{"blocks":[]}`)},
		EditedMessage: &Message{MessageID: 4, Chat: Chat{ID: 6}, Caption: "c", Photo: []PhotoSize{{FileID: "p"}}},
		CallbackQuery: &CallbackQuery{ID: "q", From: User{ID: 5}, Data: "d", Message: &Message{MessageID: 1, Chat: Chat{ID: 6}}},
	}
	raw, err := json.Marshal([]Update{in, {UpdateID: 10}})
	if err != nil {
		t.Fatal(err)
	}
	var out []Update
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if want := []Update{in, {UpdateID: 10}}; !reflect.DeepEqual(out, want) {
		t.Fatalf("got  %+v\nwant %+v", out, want)
	}
}

// The decoder returns the error of the plain decode, and update_id is set, as before.
func TestUpdateDecodeErrorDoesNotChange(t *testing.T) {
	for _, raw := range []string{`{"update_id":7,"message":5}`, `{"message":5,"update_id":7}`} {
		var u Update
		err := json.Unmarshal([]byte(raw), &u)
		var te *json.UnmarshalTypeError
		if !errors.As(err, &te) || te.Value != "number" || !strings.HasSuffix(te.Field, "message") {
			t.Fatalf("%s: err %v", raw, err)
		}
		if u.UpdateID != 7 {
			t.Fatalf("%s: update id %d, want 7", raw, u.UpdateID)
		}
	}
}

// updatesReply returns a client for a fake Bot API that answers each call with the status
// and the body. Rate-limit waits take no time.
func updatesReply(t *testing.T, status int, body string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	c := &Client{Token: "T", BaseURL: srv.URL, HC: srv.Client()}
	c.sleep = func(context.Context, time.Duration) error { return nil }
	return c
}

func TestGetUpdatesNLimit(t *testing.T) {
	var bodies []map[string]any
	srv := tgServer(t, func(method string, body map[string]any) any {
		if method != "getUpdates" {
			t.Errorf("method %q", method)
		}
		bodies = append(bodies, body)
		return []any{}
	})
	c := &Client{Token: "T", BaseURL: srv.URL, HC: srv.Client()}
	for _, limit := range []int{0, 1} {
		if ups, err := c.GetUpdatesN(ctx, 5, 0, limit); err != nil || len(ups) != 0 {
			t.Fatal(ups, err)
		}
	}
	if ups, err := c.GetUpdates(ctx, 5, 0); err != nil || len(ups) != 0 {
		t.Fatal(ups, err)
	}
	if len(bodies) != 3 {
		t.Fatal(bodies)
	}
	if _, ok := bodies[0]["limit"]; ok {
		t.Fatalf("limit 0 must send no limit: %v", bodies[0])
	}
	if bodies[1]["limit"] != float64(1) {
		t.Fatalf("limit 1 must send limit 1: %v", bodies[1])
	}
	if _, ok := bodies[2]["limit"]; ok {
		t.Fatalf("GetUpdates must send no limit: %v", bodies[2])
	}
	for _, b := range bodies {
		if b["offset"] != float64(5) || b["timeout"] != float64(0) ||
			!reflect.DeepEqual(b["allowed_updates"], []any{"message", "edited_message", "callback_query"}) {
			t.Fatalf("body %v", b)
		}
	}
}

func TestGetUpdatesNUnreadable(t *testing.T) {
	cases := []struct {
		name, body string
		id         int64
		hasID      bool
	}{
		{"the reply is not JSON", `not json`, 0, false},
		{"the reply is cut", `{"ok":true,"result":[{"update_id":7,"mess`, 0, false},
		{"one update does not decode", `{"ok":true,"result":[{"update_id":7,"message":5}]}`, 7, true},
		{"one of two updates does not decode", `{"ok":true,"result":[{"update_id":7,"message":5},{"update_id":8}]}`, 0, false},
		{"one update with no id", `{"ok":true,"result":[{"message":5}]}`, 0, false},
		{"the result is not an array", `{"ok":true,"result":{"update_id":7}}`, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ups, err := updatesReply(t, http.StatusOK, c.body).GetUpdatesN(ctx, 0, 0, 1)
			var ue *UnreadableError
			if !errors.As(err, &ue) {
				t.Fatalf("err %v, want an UnreadableError", err)
			}
			if ue.UpdateID != c.id || ue.HasID != c.hasID || ue.Unwrap() == nil || ue.Error() == "" || len(ups) != 0 {
				t.Fatalf("%+v, updates %v", ue, ups)
			}
		})
	}
	// GetUpdates gives the same error.
	_, err := updatesReply(t, http.StatusOK, `not json`).GetUpdates(ctx, 0, 0)
	var ue *UnreadableError
	if !errors.As(err, &ue) || ue.HasID {
		t.Fatal(err)
	}
}

func TestGetUpdatesNOtherErrors(t *testing.T) {
	unreadable := func(err error) bool {
		var ue *UnreadableError
		return errors.As(err, &ue)
	}
	// A 409: another process polls.
	_, err := updatesReply(t, http.StatusConflict,
		`{"ok":false,"error_code":409,"description":"Conflict: terminated by other getUpdates request"}`).GetUpdatesN(ctx, 0, 0, 0)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != 409 || unreadable(err) {
		t.Fatal(err)
	}
	// A 429 with a body that is not JSON.
	_, err = updatesReply(t, http.StatusTooManyRequests, "<html>429</html>").GetUpdatesN(ctx, 0, 0, 0)
	ae = nil
	if !errors.As(err, &ae) || ae.Code != 429 || unreadable(err) {
		t.Fatal(err)
	}
	// A network error.
	c := &Client{Token: "T", BaseURL: "http://127.0.0.1:1", HC: &http.Client{Transport: failTransport{}}}
	if _, err = c.GetUpdatesN(ctx, 0, 0, 0); err == nil || unreadable(err) {
		t.Fatal(err)
	}
	// A context that ended.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = updatesReply(t, http.StatusOK, `{"ok":true,"result":[]}`).GetUpdatesN(cctx, 0, 0, 0); err == nil || unreadable(err) {
		t.Fatal(err)
	}
}

func TestGetUpdatesNGoodBatch(t *testing.T) {
	const body = `{"ok":true,"result":[
	 {"update_id":7,"message":{"message_id":1,"chat":{"id":6,"type":"private"},"text":"a"}},
	 {"update_id":8,"edited_message":{"message_id":1,"chat":{"id":6,"type":"private"},"text":"b"}}]}`
	c := updatesReply(t, http.StatusOK, body)
	viaN, err := c.GetUpdatesN(ctx, 7, 0, 0)
	if err != nil || len(viaN) != 2 || viaN[0].UpdateID != 7 || viaN[0].Message.Text != "a" ||
		viaN[1].UpdateID != 8 || viaN[1].EditedMessage.Text != "b" {
		t.Fatal(viaN, err)
	}
	via, err := c.GetUpdates(ctx, 7, 0)
	if err != nil || !reflect.DeepEqual(via, viaN) {
		t.Fatal(via, err)
	}
	// An ok reply with no result gives no update and no error.
	ups, err := updatesReply(t, http.StatusOK, `{"ok":true}`).GetUpdatesN(ctx, 0, 0, 0)
	if err != nil || len(ups) != 0 {
		t.Fatal(ups, err)
	}
}

func TestClientTimeoutFields(t *testing.T) {
	var zero Client
	if zero.callLimit() != 60*time.Second || zero.uploadLimit() != 5*time.Minute {
		t.Fatal(zero.callLimit(), zero.uploadLimit())
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	t.Cleanup(srv.Close)
	c := &Client{Token: "T", BaseURL: srv.URL, HC: srv.Client(), Log: slog.New(slog.DiscardHandler),
		CallTimeout: 100 * time.Millisecond, UploadTimeout: 150 * time.Millisecond}
	if c.callLimit() != 100*time.Millisecond || c.uploadLimit() != 150*time.Millisecond {
		t.Fatal(c.callLimit(), c.uploadLimit())
	}
	start := time.Now()
	if _, err := c.SendMessage(ctx, SendMessageParams{ChatID: 1, Text: "x"}); err == nil || time.Since(start) > 2*time.Second {
		t.Fatal("a call must stop at CallTimeout:", err, time.Since(start))
	}
	file := filepath.Join(t.TempDir(), "a.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	if err := c.Upload(ctx, "sendDocument", map[string]string{"chat_id": "1"}, "document", file, nil); err == nil || time.Since(start) > 2*time.Second {
		t.Fatal("an upload must stop at UploadTimeout:", err, time.Since(start))
	}
	start = time.Now()
	if err := c.DownloadFile(ctx, "documents/a.txt", filepath.Join(t.TempDir(), "b.txt")); err == nil || time.Since(start) > 2*time.Second {
		t.Fatal("a download must stop at UploadTimeout:", err, time.Since(start))
	}
}

func TestGetChat(t *testing.T) {
	srv := tgServer(t, func(method string, body map[string]any) any {
		if method != "getChat" || body["chat_id"].(float64) != -100 {
			t.Errorf("%s %v", method, body)
		}
		return map[string]any{"id": -100, "type": "supergroup", "title": "Pricing team", "is_forum": true}
	})
	c := &Client{Token: "T", BaseURL: srv.URL}
	got, err := c.GetChat(ctx, -100)
	if err != nil || got.ID != -100 || got.Type != "supergroup" || got.Title != "Pricing team" || !got.IsForum {
		t.Fatal(got, err)
	}
}

func TestForumTopicFields(t *testing.T) {
	u := decodeUpdate(t, `{"update_id":4,"message":{"message_id":9,"message_thread_id":17585,"is_topic_message":true,
		"from":{"id":5,"first_name":"U"},"chat":{"id":-100,"type":"supergroup","title":"G","is_forum":true},"text":"hi",
		"reply_to_message":{"message_id":17585,"chat":{"id":-100},"forum_topic_created":{"name":"Alerts","icon_color":7322096}}}}`)
	if r := u.Message.ReplyToMessage; r == nil || r.ForumTopicCreated == nil || r.ForumTopicCreated.Name != "Alerts" {
		t.Fatalf("%+v", u.Message.ReplyToMessage)
	}
	if u.Message.Unread != nil {
		t.Fatalf("unread %v", u.Message.Unread)
	}
	u = decodeUpdate(t, `{"update_id":5,"message":{"message_id":10,"message_thread_id":17585,
		"chat":{"id":-100,"type":"supergroup","is_forum":true},"forum_topic_edited":{"name":"Ops alerts"}}}`)
	if e := u.Message.ForumTopicEdited; e == nil || e.Name != "Ops alerts" || u.Message.Unread != nil {
		t.Fatalf("%+v %v", e, u.Message.Unread)
	}
}

// botClient returns a client of a fake Bot API. The first fails calls of getMe answer with
// the status code, and the next calls answer with the bot user.
func botClient(t *testing.T, fails int, code int) *Client {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if int(n.Add(1)) <= fails {
			w.WriteHeader(code)
			_, _ = fmt.Fprintf(w, `{"ok":false,"error_code":%d,"description":"fail"}`, code)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"id":99,"is_bot":true,"username":"tether_bot"}}`)
	}))
	t.Cleanup(srv.Close)
	return &Client{Token: "T", BaseURL: srv.URL, HC: srv.Client()}
}

func TestGetMeBackoff(t *testing.T) {
	want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second,
		32 * time.Second, 60 * time.Second, 60 * time.Second}
	for i, w := range want {
		if got := getMeBackoff(i + 1); got != w {
			t.Fatalf("try %d: got %v, want %v", i+1, got, w)
		}
	}
	if got := getMeBackoff(500); got != 60*time.Second {
		t.Fatalf("a long outage must stay at 60 s: %v", got)
	}
}

// Two 502 answers, then a good answer: two waits of 2 s and 4 s.
func TestGetMeRetryAfterServerErrors(t *testing.T) {
	c := botClient(t, 2, 502)
	var waits []time.Duration
	me, err := c.GetMeRetry(ctx, func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil })
	if err != nil || me.Username == "" || !slices.Equal(waits, []time.Duration{2 * time.Second, 4 * time.Second}) {
		t.Fatal(me, err, waits)
	}
}

// A 401 is a bad token: no retry.
func TestGetMeRetryBadToken(t *testing.T) {
	c := botClient(t, 100, 401)
	_, err := c.GetMeRetry(ctx, func(context.Context, time.Duration) error { t.Fatal("no wait"); return nil })
	if err == nil {
		t.Fatal("a bad token must fail")
	}
}

// An error of the wait stops the retry and keeps the last getMe error in the text.
func TestGetMeRetryStopsOnWaitError(t *testing.T) {
	c := botClient(t, 100, 502)
	_, err := c.GetMeRetry(ctx, func(context.Context, time.Duration) error { return context.Canceled })
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "the last getMe error") {
		t.Fatal(err)
	}
}

func TestSendDocumentBytes(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/sendDocument") {
			t.Errorf("path %s", r.URL.Path)
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("parse: %v", err)
			return
		}
		if r.FormValue("chat_id") != "42" {
			t.Errorf("fields %v", r.MultipartForm.Value)
		}
		_, hasThread := r.MultipartForm.Value["message_thread_id"]
		_, hasCaption := r.MultipartForm.Value["caption"]
		mu.Lock()
		calls = append(calls, fmt.Sprintf("%s|%v|%s|%v", r.FormValue("message_thread_id"), hasThread, r.FormValue("caption"), hasCaption))
		mu.Unlock()
		f, fh, err := r.FormFile("document")
		if err != nil {
			t.Errorf("file: %v", err)
		} else {
			b, _ := io.ReadAll(f)
			if string(b) != "echo one\necho two\n" || fh.Filename != "script.txt" {
				t.Errorf("file %q %q", b, fh.Filename)
			}
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":9,"chat":{"id":42}}}`)
	}))
	defer srv.Close()
	c := &Client{Token: "T", BaseURL: srv.URL, HC: srv.Client()}
	data := []byte("echo one\necho two\n")
	m, err := c.SendDocumentBytes(ctx, 42, 7, "script.txt", data, "The full script of the next request.")
	if err != nil || m.MessageID != 9 {
		t.Fatal(m, err)
	}
	// A zero thread and an empty caption are left out.
	if _, err := c.SendDocumentBytes(ctx, 42, 0, "script.txt", data, ""); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"7|true|The full script of the next request.|true", "|false||false"}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("got %q, want %q", calls, want)
	}
}

// A caller must be able to find the answer of Telegram, for example a 403.
func TestSendDocumentBytesKeepsTheAPIError(t *testing.T) {
	api := newFakeBot(t)
	api.setReply(func(string, map[string]any) *APIError {
		return &APIError{Code: 403, Description: "Forbidden: bot was blocked by the user"}
	})
	_, err := api.client().SendDocumentBytes(ctx, 42, 0, "command.txt", []byte("ls\n"), "")
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != 403 {
		t.Fatal(err)
	}
}
