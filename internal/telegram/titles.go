package telegram

import (
	"context"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/dnwandana/tether-agent/internal/db"
)

type titleEntry struct {
	chat Chat
	at   time.Time
	// kv is true when the KV table holds the name. A getChat answer is in memory only.
	kv bool
}

type topicEntry struct {
	name string
	at   time.Time
}

type topicKey struct {
	chat   int64
	thread int
}

// maxTitles is the limit of the chat map and of the topic map. A new entry in a full map
// removes the oldest entry.
const maxTitles = 1000

// missTTL is how long Names keeps a KV miss. A list of chats with no name then makes no KV
// read for each row. A put clears the miss at once.
const missTTL = time.Minute

// ChatTitles keeps the chat names and the topic names of Telegram. The getChat answers, the
// incoming updates, and the KV table fill it. It holds at most maxTitles chats and maxTitles topics.
type ChatTitles struct {
	C   *Client
	TTL time.Duration
	Now func() time.Time
	// DB keeps the names across a restart. Nil keeps them in memory only.
	DB *db.DB
	// Log gets the debug line of a KV error. Nil writes no log line.
	Log *slog.Logger

	mu     sync.Mutex
	m      map[int64]titleEntry
	topics map[topicKey]topicEntry
	// misses holds the time of each KV miss. The key {chat, 0} is a chat miss, and the key
	// {chat, thread} is a topic miss.
	misses   map[topicKey]time.Time
	kvLogged bool
}

// NewChatTitles returns a ChatTitles that calls getChat through c and keeps the names in d.
// A nil d keeps the names in memory only. The caller sets Log.
func NewChatTitles(c *Client, d *db.DB) *ChatTitles {
	return &ChatTitles{C: c, DB: d, TTL: time.Hour}
}

// missed reports whether Names had a KV miss for k less than missTTL ago. The caller holds c.mu.
func (c *ChatTitles) missed(k topicKey) bool {
	at, ok := c.misses[k]
	return ok && c.now().Sub(at) < missTTL
}

// addMiss keeps a KV miss for k. A full map starts again empty. The caller holds c.mu.
func (c *ChatTitles) addMiss(k topicKey) {
	if c.misses == nil || len(c.misses) >= maxTitles {
		c.misses = map[topicKey]time.Time{}
	}
	c.misses[k] = c.now()
}

func (c *ChatTitles) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// displayName returns the title, else the first name, else the username of chat.
func displayName(chat Chat) string {
	switch {
	case chat.Title != "":
		return chat.Title
	case chat.FirstName != "":
		return chat.FirstName
	}
	return chat.Username
}

// storeChat keeps e under id. It removes the oldest entry when the map is full and id is new.
// The caller holds c.mu.
func (c *ChatTitles) storeChat(id int64, e titleEntry) {
	if c.m == nil {
		c.m = map[int64]titleEntry{}
	}
	if _, ok := c.m[id]; !ok && len(c.m) >= maxTitles {
		evictOldest(c.m, func(v titleEntry) time.Time { return v.at })
	}
	c.m[id] = e
}

// storeTopic keeps e under k with the same limit as storeChat. The caller holds c.mu.
func (c *ChatTitles) storeTopic(k topicKey, e topicEntry) {
	if c.topics == nil {
		c.topics = map[topicKey]topicEntry{}
	}
	if _, ok := c.topics[k]; !ok && len(c.topics) >= maxTitles {
		evictOldest(c.topics, func(v topicEntry) time.Time { return v.at })
	}
	c.topics[k] = e
}

// evictOldest deletes the entry of m with the oldest time. The first entry in the map order
// wins a tie.
func evictOldest[K comparable, V any](m map[K]V, at func(V) time.Time) {
	var oldest K
	var oldestAt time.Time
	first := true
	for k, v := range m {
		if t := at(v); first || t.Before(oldestAt) {
			oldest, oldestAt, first = k, t, false
		}
	}
	if !first {
		delete(m, oldest)
	}
}

func chatKey(id int64) string { return "tg.chat." + strconv.FormatInt(id, 10) }

func topicKV(id int64, thread int) string {
	return "tg.topic." + strconv.FormatInt(id, 10) + "." + strconv.Itoa(thread)
}

// kvFailed writes one debug line for the first KV error.
func (c *ChatTitles) kvFailed() {
	c.mu.Lock()
	first := !c.kvLogged
	c.kvLogged = true
	c.mu.Unlock()
	if first && c.Log != nil {
		c.Log.Debug("telegram names: cannot write the KV table; the names stay in memory")
	}
}

// Put keeps the display name of chat and, for a thread id that is not 0, the topic name.
// It skips a chat with no title, no first name, and no username, and an empty topic name.
// It writes a KV key only when the name differs from the cached name. A topic name that is
// not exact can be the old name of a renamed topic, so it only fills a gap: it is kept only
// when neither the memory nor the KV table has a name for the topic.
func (c *ChatTitles) Put(chat Chat, threadID int, topic string, exact bool) {
	name := displayName(chat)
	if name == "" {
		return
	}
	ctx := context.Background()
	k := topicKey{chat.ID, threadID}
	fromKV := false
	if threadID != 0 && topic != "" && !exact {
		c.mu.Lock()
		_, cached := c.topics[k]
		c.mu.Unlock()
		if cached {
			topic = ""
		} else if c.DB != nil {
			v, hit, err := c.DB.KVGet(ctx, topicKV(chat.ID, threadID))
			if err == nil && hit && v != "" {
				topic, fromKV = v, true
			}
		}
	}
	now := c.now()
	c.mu.Lock()
	prev, had := c.m[chat.ID]
	writeChat := !had || !prev.kv || displayName(prev.chat) != name
	c.storeChat(chat.ID, titleEntry{chat: chat, at: now, kv: c.DB != nil})
	delete(c.misses, topicKey{chat.ID, 0})
	delete(c.misses, k)
	writeTopic := false
	if threadID != 0 && topic != "" {
		pt, ok := c.topics[k]
		writeTopic = !fromKV && (!ok || pt.name != topic)
		c.storeTopic(k, topicEntry{name: topic, at: now})
	}
	c.mu.Unlock()
	if c.DB == nil {
		return
	}
	if writeChat {
		if err := c.DB.KVSet(ctx, chatKey(chat.ID), name); err != nil {
			c.kvFailed()
		}
	}
	if writeTopic {
		if err := c.DB.KVSet(ctx, topicKV(chat.ID, threadID), topic); err != nil {
			c.kvFailed()
		}
	}
}

// Names returns the display name of the chat and, for a thread id that is not 0, the topic
// name. It reads the memory cache first, then the KV table, and puts a KV hit into memory.
// ok is false when the chat name is not known. It never calls getChat.
func (c *ChatTitles) Names(ctx context.Context, chatID int64, threadID int) (chat, topic string, ok bool) {
	ck := topicKey{chatID, 0}
	c.mu.Lock()
	e, found := c.m[chatID]
	skip := c.missed(ck)
	c.mu.Unlock()
	if found {
		chat = displayName(e.chat)
	}
	if chat == "" && c.DB != nil && !skip {
		v, hit, err := c.DB.KVGet(ctx, chatKey(chatID))
		c.mu.Lock()
		if err == nil && hit && v != "" {
			chat = v
			if _, again := c.m[chatID]; !again {
				c.storeChat(chatID, titleEntry{chat: Chat{ID: chatID, Title: v}, kv: true})
			}
		} else if err == nil {
			c.addMiss(ck)
		}
		c.mu.Unlock()
	}
	if chat == "" {
		return "", "", false
	}
	if threadID == 0 {
		return chat, "", true
	}
	k := topicKey{chatID, threadID}
	c.mu.Lock()
	te, found := c.topics[k]
	skip = c.missed(k)
	c.mu.Unlock()
	if found {
		return chat, te.name, true
	}
	if c.DB != nil && !skip {
		v, hit, err := c.DB.KVGet(ctx, topicKV(chatID, threadID))
		c.mu.Lock()
		defer c.mu.Unlock()
		if err == nil && hit && v != "" {
			c.storeTopic(k, topicEntry{name: v})
			return chat, v, true
		}
		if err == nil {
			c.addMiss(k)
		}
	}
	return chat, "", true
}

// Get returns the chat from the cache or from getChat. Only a successful answer goes into the cache.
func (c *ChatTitles) Get(ctx context.Context, id int64) (Chat, bool) {
	c.mu.Lock()
	e, ok := c.m[id]
	c.mu.Unlock()
	if ok && c.now().Sub(e.at) < c.TTL {
		return e.chat, true
	}
	chat, err := c.C.GetChat(ctx, id)
	if err != nil {
		return Chat{}, false
	}
	c.mu.Lock()
	c.storeChat(id, titleEntry{chat: chat, at: c.now()})
	c.mu.Unlock()
	return chat, true
}
