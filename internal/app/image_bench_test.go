package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/dbtest"
	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/telegram"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// imageProv is a fake provider. It counts the requests and the images. It keeps no request.
type imageProv struct {
	requests, images atomic.Int64
}

func (p *imageProv) Name() string  { return "primary" }
func (p *imageProv) Model() string { return "bench-model" }

// Stream counts the request and answers "ok".
func (p *imageProv) Stream(_ context.Context, req provider.Request) (<-chan provider.Event, error) {
	p.requests.Add(1)
	var n int64
	for _, m := range req.Messages {
		n += int64(len(m.Images))
	}
	p.images.Add(n)
	ch := make(chan provider.Event, 2)
	ch <- provider.Event{Type: provider.EventText, Delta: "ok"}
	ch <- provider.Event{Type: provider.EventDone, FinishReason: "stop", Usage: &provider.Usage{}}
	close(ch)
	return ch, nil
}

// counts returns the number of requests and the number of images that the provider got.
func (p *imageProv) counts() (requests, images int64) {
	return p.requests.Load(), p.images.Load()
}

// imageBot is a fake Bot API. It keeps no image after the download of the image.
type imageBot struct {
	srv *httptest.Server

	mu      sync.Mutex
	updates []telegram.Update
	// lastID is the id of the last queued update. offset is the highest offset that the
	// poller asked for.
	lastID, offset int64
	fileData       map[string][]byte
	nextMsg        int
}

func newImageBot(tb testing.TB) *imageBot {
	b := &imageBot{fileData: map[string][]byte{}, nextMsg: 1000}
	b.srv = httptest.NewServer(http.HandlerFunc(b.serve))
	tb.Cleanup(b.srv.Close)
	return b
}

// URL returns the base URL of the fake Bot API.
func (b *imageBot) URL() string { return b.srv.URL }

// files returns the number of files that wait for a download.
func (b *imageBot) files() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.fileData)
}

// idle is true when no queued update waits and the poller asked for the offset after the
// last update.
func (b *imageBot) idle() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.offset > b.lastID
}

// push queues an update and the file of its photo.
func (b *imageBot) push(u telegram.Update, fileID string, data []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fileData[fileID] = data
	b.updates = append(b.updates, u)
	b.lastID = u.UpdateID
}

// imageReply writes the Bot API envelope with result.
func imageReply(w http.ResponseWriter, result any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": result})
}

func (b *imageBot) serve(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if strings.HasPrefix(path, "/file/bot") {
		b.download(w, path)
		return
	}
	method := path[strings.LastIndex(path, "/")+1:]
	body, _ := io.ReadAll(r.Body)
	var p struct {
		Offset int64  `json:"offset"`
		FileID string `json:"file_id"`
		ChatID int64  `json:"chat_id"`
		MsgID  int    `json:"message_id"`
	}
	_ = json.Unmarshal(body, &p)
	switch method {
	case "getMe":
		imageReply(w, map[string]any{"id": 99, "is_bot": true, "username": "tether_bot"})
	case "getUpdates":
		imageReply(w, b.waitUpdates(r.Context(), p.Offset))
	case "getFile":
		imageReply(w, map[string]any{"file_id": p.FileID, "file_unique_id": p.FileID,
			"file_path": "photos/" + p.FileID + ".jpg"})
	case "sendMessage":
		b.mu.Lock()
		b.nextMsg++
		id := b.nextMsg
		b.mu.Unlock()
		imageReply(w, map[string]any{"message_id": id, "chat": map[string]any{"id": p.ChatID}})
	case "editMessageText":
		imageReply(w, map[string]any{"message_id": p.MsgID, "chat": map[string]any{"id": p.ChatID}})
	default:
		imageReply(w, true)
	}
}

// download serves the bytes of a file and deletes the entry of the file.
func (b *imageBot) download(w http.ResponseWriter, path string) {
	name := path[strings.LastIndex(path, "/")+1:]
	id := strings.TrimSuffix(name, ".jpg")
	b.mu.Lock()
	data, ok := b.fileData[id]
	delete(b.fileData, id)
	b.mu.Unlock()
	if !ok {
		http.NotFound(w, nil)
		return
	}
	_, _ = w.Write(data)
}

// waitUpdates returns the queued updates from offset. With no update, it waits up to 100 ms.
func (b *imageBot) waitUpdates(ctx context.Context, offset int64) []telegram.Update {
	deadline := time.Now().Add(100 * time.Millisecond)
	for {
		b.mu.Lock()
		if offset > b.offset {
			b.offset = offset
		}
		var out []telegram.Update
		keep := b.updates[:0]
		for _, u := range b.updates {
			if u.UpdateID >= offset {
				out = append(out, u)
				keep = append(keep, u)
			}
		}
		b.updates = keep
		b.mu.Unlock()
		if len(out) > 0 {
			return out
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return []telegram.Update{}
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// imageHarness sends photos through the real Telegram channel, gateway, and agent.
type imageHarness struct {
	gw     *gateway.Gateway
	ch     *telegram.Channel
	bot    *imageBot
	prov   *imageProv
	topics map[string]int
	nextID int64
	cancel context.CancelFunc
	done   chan struct{}
}

// newImageHarness builds the parts by hand and starts the poller. It does not call app.New,
// because app.New opens state.db with db.Open.
func newImageHarness(tb testing.TB) *imageHarness {
	tb.Helper()
	d := dbtest.Open(tb)
	store := sessions.New(d)
	bot := newImageBot(tb)
	prov := &imageProv{}
	cfg := config.Default()
	cfg.Providers = map[string]config.Provider{"primary": {Format: "openai", Model: "bench-model", Vision: true}}
	cfg.Telegram.Enabled = true
	cfg.Telegram.BotToken = "T"
	cfg.Telegram.AllowedUsers = []string{"42"}
	raw := map[string]provider.Provider{"primary": prov}
	ag := &agent.Agent{Chains: provider.NewSet(&cfg, raw),
		Tools: tools.NewRegistry(), Store: store, DB: d, Cfg: &cfg,
		SpillDir: tb.TempDir(), MediaInbox: tb.TempDir()}
	log := slog.New(slog.DiscardHandler)
	deps := &gateway.Deps{Cfg: &cfg, Store: store, Agent: ag, Providers: raw, Log: log}
	gw := &gateway.Gateway{Deps: deps, Channels: map[string]gateway.Channel{}, Log: log}
	c := &telegram.Client{Token: "T", BaseURL: bot.URL(), Log: log, Pace: telegram.NewChatPace()}
	ch := &telegram.Channel{
		Cfg:   cfg.Telegram,
		C:     c,
		DB:    d,
		Pair:  &telegram.Pairing{DB: d},
		Inbox: &telegram.Inbox{C: c, MediaDir: ag.MediaInbox, Log: log},
		Out:   &telegram.Sender{C: c},
		Bot:   telegram.User{ID: 99, Username: "tether_bot"},
		Log:   log,
	}
	gw.Channels[ch.Name()] = ch
	runCtx, cancel := context.WithCancel(context.Background())
	h := &imageHarness{gw: gw, ch: ch, bot: bot, prov: prov, topics: map[string]int{},
		cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(h.done)
		_ = ch.Run(runCtx, gw)
	}()
	tb.Cleanup(func() {
		cancel()
		select {
		case <-h.done:
		case <-time.After(10 * time.Second):
			tb.Error("the Telegram channel did not stop")
		}
		gw.Wait(10 * time.Second)
	})
	return h
}

// Send queues one photo message in the topic that key names. The first Send of a key gives
// it the next thread id, so each key gets its own session key.
func (h *imageHarness) Send(tb testing.TB, key string, image []byte) {
	tb.Helper()
	thread, ok := h.topics[key]
	if !ok {
		thread = 101 + len(h.topics)
		h.topics[key] = thread
	}
	h.nextID++
	fileID := fmt.Sprintf("f%d", h.nextID)
	m := &telegram.Message{
		MessageID:       int(h.nextID),
		MessageThreadID: thread,
		IsTopicMessage:  true,
		From:            &telegram.User{ID: 42, FirstName: "Owner"},
		Chat:            telegram.Chat{ID: -1001, Type: "supergroup", IsForum: true},
		Date:            time.Now().Unix(),
		Caption:         "look",
		Photo: []telegram.PhotoSize{{FileID: fileID, FileUniqueID: fileID, Width: 1280, Height: 960,
			FileSize: int64(len(image))}},
	}
	h.bot.push(telegram.Update{UpdateID: h.nextID, Message: m}, fileID, image)
}

// WaitIdle waits until the poller has read each update and no turn runs.
func (h *imageHarness) WaitIdle(tb testing.TB) {
	tb.Helper()
	end := time.Now().Add(60 * time.Second)
	for !h.bot.idle() {
		if time.Now().After(end) {
			tb.Fatal("the poller did not read the updates in 60 s")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !h.gw.Wait(60 * time.Second) {
		tb.Fatal("the turns did not end in 60 s")
	}
}

// BenchmarkImageMemoryKept sends 8 photos of 2 MB to 8 topics and reports the heap that
// stays in use after the turns end.
func BenchmarkImageMemoryKept(b *testing.B) {
	h := newImageHarness(b)
	img := make([]byte, 2<<20)
	copy(img, "\xff\xd8\xff\xe0")
	before := heapInuse()
	for b.Loop() {
		for k := 1; k <= 8; k++ {
			h.Send(b, fmt.Sprintf("t%d", k), img)
		}
		h.WaitIdle(b)
	}
	kept := int64(heapInuse()) - int64(before)
	b.ReportMetric(float64(max(kept, 0)), "B-kept")
}

// heapInuse runs the garbage collector two times and returns HeapInuse.
func heapInuse() uint64 {
	runtime.GC()
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapInuse
}
