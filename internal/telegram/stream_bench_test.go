package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
)

// newStreamBenchServer returns a fake Bot API. It waits delay for each call. It closes in
// tb.Cleanup.
func newStreamBenchServer(tb testing.TB, delay time.Duration) *httptest.Server {
	tb.Helper()
	var mu sync.Mutex
	next := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ChatID    int64 `json:"chat_id"`
			MessageID int64 `json:"message_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		time.Sleep(delay)
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "sendMessage":
			mu.Lock()
			next++
			id := next
			mu.Unlock()
			fmt.Fprintf(w, `{"ok":true,"result":{"message_id":%d,"chat":{"id":%d}}}`, id, req.ChatID)
		case "editMessageText":
			fmt.Fprintf(w, `{"ok":true,"result":{"message_id":%d,"chat":{"id":%d}}}`, req.MessageID, req.ChatID)
		default:
			fmt.Fprint(w, `{"ok":true,"result":true}`)
		}
	}))
	tb.Cleanup(srv.Close)
	return srv
}

// newStreamBench returns a Streamer that edits one message in a group chat.
func newStreamBench(srv *httptest.Server) *Streamer {
	return &Streamer{
		C:         &Client{Token: "T", BaseURL: srv.URL, HC: srv.Client()},
		ChatID:    -100,
		Cfg:       config.Default().Telegram.Streaming,
		Log:       slog.New(slog.DiscardHandler),
		AfterFunc: func(time.Duration, func()) {},
	}
}

// streamBenchDeltas returns n deltas of 4 characters each, from a fixed text of words and
// spaces with a new line after each 60 characters.
func streamBenchDeltas(n int) []string {
	const words = "the quick brown fox jumps over a lazy dog while tether streams text "
	var sb strings.Builder
	col := 0
	for sb.Len() < n*4 {
		for _, c := range words {
			if col == 60 {
				sb.WriteByte('\n')
				col = 0
				continue
			}
			sb.WriteRune(c)
			col++
		}
	}
	text := sb.String()
	out := make([]string, n)
	for i := range out {
		out[i] = text[i*4 : i*4+4]
	}
	return out
}

func TestStreamBenchFixture(t *testing.T) {
	srv := newStreamBenchServer(t, 0)
	s := newStreamBench(srv)
	ctx := context.Background()
	for _, d := range streamBenchDeltas(50) {
		s.Delta(ctx, d)
	}
	if err := s.Finish(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(streamBenchDeltas(50), ""); len(got) != 200 {
		t.Fatalf("50 deltas of 4 characters give %d characters", len(got))
	}
}

// BenchmarkStreamDelta100KB streams one long answer into a Telegram chat. fast shows the
// copy cost of Delta in B/op. paced shows the longest Delta call when Telegram is slow.
func BenchmarkStreamDelta100KB(b *testing.B) {
	ctx := context.Background()
	b.Run("fast", func(b *testing.B) {
		deltas := streamBenchDeltas(100 << 10 / 4)
		for i := 0; i < b.N; i++ {
			b.StopTimer()
			srv := newStreamBenchServer(b, 0)
			s := newStreamBench(srv)
			b.StartTimer()
			for _, d := range deltas {
				s.Delta(ctx, d)
			}
			b.StopTimer()
			_ = s.Finish(ctx, "")
			srv.Close()
			b.StartTimer()
		}
	})
	b.Run("paced", func(b *testing.B) {
		deltas := streamBenchDeltas(2000)
		var longest time.Duration
		for i := 0; i < b.N; i++ {
			b.StopTimer()
			srv := newStreamBenchServer(b, 200*time.Millisecond)
			s := newStreamBench(srv)
			b.StartTimer()
			start := time.Now()
			for j, d := range deltas {
				time.Sleep(time.Until(start.Add(time.Duration(j) * 2 * time.Millisecond)))
				t0 := time.Now()
				s.Delta(ctx, d)
				longest = max(longest, time.Since(t0))
			}
			b.StopTimer()
			_ = s.Finish(ctx, "")
			srv.Close()
			b.StartTimer()
		}
		b.ReportMetric(float64(longest.Microseconds())/1000, "ms-max-blocked")
	})
}
