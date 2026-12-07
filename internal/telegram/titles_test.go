package telegram

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/dbtest"
)

// A getChat answer stays in the cache for the TTL. An older answer is fetched again.
func TestChatTitlesGetCache(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"id":-100,"type":"supergroup","title":"Family"}}`))
	}))
	t.Cleanup(srv.Close)
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	c := NewChatTitles(&Client{Token: "T", BaseURL: srv.URL}, nil)
	c.Now = func() time.Time { return now }
	for range 2 {
		if got, ok := c.Get(ctx, -100); !ok || got.Title != "Family" {
			t.Fatalf("%+v %v", got, ok)
		}
	}
	if n.Load() != 1 {
		t.Fatalf("%d getChat calls in 1 h, want 1", n.Load())
	}
	now = now.Add(61 * time.Minute)
	c.Get(ctx, -100)
	if n.Load() != 2 {
		t.Fatalf("an old title must be fetched again: %d calls", n.Load())
	}
}

func TestChatTitlesPut(t *testing.T) {
	now := time.Date(2026, 11, 24, 9, 0, 0, 0, time.UTC)
	c := NewChatTitles(nil, nil)
	c.Now = func() time.Time { return now }
	c.Put(Chat{ID: 7}, 0, "", true) // no name: skipped, and the nil map is safe
	if _, _, ok := c.Names(ctx, 7, 0); ok {
		t.Fatal("a chat with no name must not go into the cache")
	}
	c.Put(Chat{ID: -100, Type: "supergroup", Title: "Ops"}, 9, "Alerts", true)
	c.Put(Chat{ID: -100, Type: "supergroup", Title: "Ops"}, 9, "", true) // an icon-only rename keeps the name
	if chat, topic, ok := c.Names(ctx, -100, 9); !ok || chat != "Ops" || topic != "Alerts" {
		t.Fatalf("%q %q %v", chat, topic, ok)
	}
	if chat, topic, ok := c.Names(ctx, -100, 0); !ok || chat != "Ops" || topic != "" {
		t.Fatalf("no thread: %q %q %v", chat, topic, ok)
	}
	if _, _, ok := c.Names(ctx, 5, 0); ok {
		t.Fatal("an unknown chat")
	}
	// The map holds at most 1000 chats. A put into a full map removes the oldest entry.
	for i := int64(1); i <= 1000; i++ {
		now = now.Add(time.Second)
		c.Put(Chat{ID: 1000 + i, FirstName: "U"}, 0, "", true)
	}
	if len(c.m) != 1000 {
		t.Fatalf("%d chats, want 1000", len(c.m))
	}
	if _, _, ok := c.Names(ctx, -100, 0); ok {
		t.Fatal("the oldest chat must go")
	}
	if chat, _, ok := c.Names(ctx, 2000, 0); !ok || chat != "U" {
		t.Fatal("the newest chat must stay")
	}
}

func TestChatTitlesKV(t *testing.T) {
	d := dbtest.Open(t)
	kv := func(key string) string {
		t.Helper()
		v, _, err := d.KVGet(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	c := NewChatTitles(nil, d)
	c.Put(Chat{ID: -100, Title: "Ops"}, 9, "Alerts", true)
	if kv("tg.chat.-100") != "Ops" || kv("tg.topic.-100.9") != "Alerts" {
		t.Fatalf("%q %q", kv("tg.chat.-100"), kv("tg.topic.-100.9"))
	}
	// The same name makes no write.
	if err := d.KVDelete(ctx, "tg.chat.-100"); err != nil {
		t.Fatal(err)
	}
	c.Put(Chat{ID: -100, Title: "Ops"}, 0, "", true)
	if v := kv("tg.chat.-100"); v != "" {
		t.Fatalf("the same name wrote %q", v)
	}
	c.Put(Chat{ID: -100, Title: "Ops 2"}, 0, "", true)
	if v := kv("tg.chat.-100"); v != "Ops 2" {
		t.Fatalf("a new name must be written: %q", v)
	}
	// After a restart, a new cache with the same database reads the names.
	c2 := NewChatTitles(nil, d)
	if chat, topic, ok := c2.Names(ctx, -100, 9); !ok || chat != "Ops 2" || topic != "Alerts" {
		t.Fatalf("%q %q %v", chat, topic, ok)
	}
	if _, _, ok := c2.Names(ctx, -300, 0); ok {
		t.Fatal("an unknown chat")
	}
}

// A message in a topic replies to the service message that created the topic, so it holds the
// first topic name. That name fills a gap, but it must not undo a rename, also after a restart.
func TestChatTitlesReplyNameKeepsRename(t *testing.T) {
	d := dbtest.Open(t)
	ops := Chat{ID: -100, Type: "supergroup", Title: "Ops"}
	c := NewChatTitles(nil, d)
	c.Put(ops, 9, "Alerts", false) // no name yet: the reply name fills the gap
	if _, topic, _ := c.Names(ctx, -100, 9); topic != "Alerts" {
		t.Fatalf("gap: %q", topic)
	}
	c.Put(ops, 9, "Ops alerts", true) // the rename
	c.Put(ops, 9, "Alerts", false)    // the next message in the topic
	if _, topic, _ := c.Names(ctx, -100, 9); topic != "Ops alerts" {
		t.Fatalf("memory: %q", topic)
	}
	if v, _, _ := d.KVGet(ctx, "tg.topic.-100.9"); v != "Ops alerts" {
		t.Fatalf("kv: %q", v)
	}
	// After a restart, the memory is empty and the KV table holds the rename.
	c2 := NewChatTitles(nil, d)
	c2.Put(ops, 9, "Alerts", false)
	if _, topic, _ := c2.Names(ctx, -100, 9); topic != "Ops alerts" {
		t.Fatalf("restart memory: %q", topic)
	}
	if v, _, _ := d.KVGet(ctx, "tg.topic.-100.9"); v != "Ops alerts" {
		t.Fatalf("restart kv: %q", v)
	}
}

// A getChat answer fills the memory only. A later message with the same name must still write
// the name to the KV table, so the name stays after a restart.
func TestChatTitlesPutWritesNameFromGetChat(t *testing.T) {
	d := dbtest.Open(t)
	ops := Chat{ID: -100, Type: "supergroup", Title: "Ops"}
	c := NewChatTitles(nil, d)
	c.mu.Lock()
	c.storeChat(ops.ID, titleEntry{chat: ops, at: time.Now()}) // what get stores
	c.mu.Unlock()
	c.Put(ops, 0, "", true)
	if v, _, _ := d.KVGet(ctx, "tg.chat.-100"); v != "Ops" {
		t.Fatalf("kv: %q", v)
	}
}

// names keeps a miss for a short time, so a list of unknown chats makes no KV read for each
// row. A put clears the miss at once.
func TestChatTitlesNamesCachesMiss(t *testing.T) {
	d := dbtest.Open(t)
	now := time.Date(2026, 11, 24, 9, 0, 0, 0, time.UTC)
	c := &ChatTitles{TTL: time.Hour, DB: d, Now: func() time.Time { return now }}
	if _, _, ok := c.Names(ctx, -100, 0); ok {
		t.Fatal("unknown chat")
	}
	if err := d.KVSet(ctx, "tg.chat.-100", "Ops"); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := c.Names(ctx, -100, 0); ok {
		t.Fatal("a cached miss must skip the KV read")
	}
	now = now.Add(2 * time.Minute)
	if chat, _, ok := c.Names(ctx, -100, 0); !ok || chat != "Ops" {
		t.Fatalf("after the miss time: %q %v", chat, ok)
	}
	// A topic miss, then a put of the topic name.
	if _, topic, _ := c.Names(ctx, -100, 9); topic != "" {
		t.Fatalf("topic: %q", topic)
	}
	c.Put(Chat{ID: -100, Title: "Ops"}, 9, "Alerts", true)
	if _, topic, _ := c.Names(ctx, -100, 9); topic != "Alerts" {
		t.Fatalf("a put must clear the miss: %q", topic)
	}
	// A chat miss, then a put of the chat.
	if _, _, ok := c.Names(ctx, -300, 0); ok {
		t.Fatal("unknown chat")
	}
	c.Put(Chat{ID: -300, Title: "Dev"}, 0, "", true)
	if chat, _, ok := c.Names(ctx, -300, 0); !ok || chat != "Dev" {
		t.Fatalf("a put must clear the chat miss: %q %v", chat, ok)
	}
}

// A full map removes the oldest entry, for chats and for topics.
func TestChatTitlesEvictOldest(t *testing.T) {
	ct := NewChatTitles(nil, nil)
	base := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	n := 0
	ct.Now = func() time.Time { n++; return base.Add(time.Duration(n) * time.Second) }
	for i := range maxTitles + 1 {
		ct.Put(Chat{ID: int64(i + 1), Title: "c"}, 7, "t", true)
	}
	if _, _, ok := ct.Names(context.Background(), 1, 0); ok {
		t.Fatal("the oldest chat must go")
	}
	if _, _, ok := ct.Names(context.Background(), int64(maxTitles+1), 7); !ok {
		t.Fatal("the newest chat must stay")
	}
}
