package telegram

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/security"
)

var _ agent.TailSink = (*tgRenderer)(nil)
var _ agent.TimeSink = (*tgRenderer)(nil)

// tailChannel returns a channel over a fake Bot API whose redactor masks one value.
func tailChannel(t *testing.T) (*Channel, *fakeBot) {
	t.Helper()
	api := newFakeBot(t)
	ch := &Channel{C: api.client(), Cfg: config.TelegramConfig{ToolProgress: "all"},
		Redact: func(s string) string { return strings.ReplaceAll(s, "hunter2-secret-value", "***") }}
	return ch, api
}

func TestRendererTailSettings(t *testing.T) {
	ch, _ := tailChannel(t)
	dm := ch.newRenderer(ctx, 5, "", true)
	group := ch.newRenderer(ctx, -100, "9", false)
	if dm.status.TailEvery != 10*time.Second || group.status.TailEvery != 20*time.Second {
		t.Fatalf("tail every %v and %v, want 10 s in a private chat and 20 s in a group",
			dm.status.TailEvery, group.status.TailEvery)
	}
	if got := dm.status.TailLines([]byte("pw hunter2-secret-value\nok\n"), false); !slices.Equal(got, []string{"pw ***", "ok"}) {
		t.Fatalf("the redactor must run: %q", got)
	}

	// In a group, maskOut also runs on the block.
	ch.Outbound = func(_ string, _ int64, text string) (string, []security.Finding) {
		return strings.ReplaceAll(text, "4111", "[card]"), nil
	}
	ch.PrivateChat = func(id int64) bool { return id > 0 }
	group = ch.newRenderer(ctx, -100, "9", false)
	if got := group.status.TailLines([]byte("card 4111\nok\n"), false); !slices.Equal(got, []string{"card [card]", "ok"}) {
		t.Fatalf("maskOut must run in a group: %q", got)
	}
	if got := ch.newRenderer(ctx, 5, "", true).status.TailLines([]byte("card 4111\n"), false); !slices.Equal(got, []string{"card 4111"}) {
		t.Fatalf("maskOut changes nothing in a private chat: %q", got)
	}

	// With no redactor, the tail shows the time only.
	ch.Redact = nil
	if r := ch.newRenderer(ctx, 5, "", true); r.status.TailLines != nil {
		t.Fatal("a channel with no redactor must show no output lines")
	}
}

func TestRendererTailStartsAndStops(t *testing.T) {
	ch, _ := tailChannel(t)
	r := ch.newRenderer(ctx, 5, "", true)
	tailWaits(r.status)
	stop := r.Tail(func() ([]byte, bool) { return nil, false })
	r.status.mu.Lock()
	n := len(r.status.tails)
	r.status.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d tails, want 1", n)
	}
	stop()
	r.status.mu.Lock()
	n = len(r.status.tails)
	r.status.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d tails after stop, want 0", n)
	}
}

func TestChildTimeUsesTheActiveRenderer(t *testing.T) {
	ch, api := tailChannel(t)
	stop := ch.ChildTime("telegram:dm:5", 1, "1/2", "terminal")
	if stop == nil {
		t.Fatal("no running turn must give a stop function that does nothing")
	}
	stop()

	clk := newFakeClock()
	r := ch.newRenderer(ctx, 5, "", true)
	r.key = "telegram:dm:5"
	r.status.Now = clk.Now
	tailWaits(r.status)
	ch.setActive(r)
	defer ch.clearActive(r)
	r.status.Add(ctx, Source{Batch: 1, Child: "1/2"}, "terminal", "make", "")
	stop = ch.ChildTime("telegram:dm:5", 1, "1/2", "terminal")
	defer stop()
	clk.Advance(10 * time.Second)
	if !fireTail(r.status) {
		t.Fatal("no tail timer")
	}
	if got := lastEditOf(api, firstBubble); got != `🔀 [1/2] terminal "make" · 10s` {
		t.Fatal(got)
	}
}

// TestRendererToolTimeOnItsLine checks that a tool call of the main agent shows its time
// on the line of its tool, with no output lines.
func TestRendererToolTimeOnItsLine(t *testing.T) {
	ch, api := tailChannel(t)
	clk := newFakeClock()
	r := ch.newRenderer(ctx, 5, "", true)
	r.status.Now = clk.Now
	tailWaits(r.status)
	r.status.Add(ctx, Source{}, "execute_code", "import json", "")
	r.status.Add(ctx, Source{}, "web_search", "go 1.26", "")
	stop := r.ToolTime("execute_code")
	clk.Advance(10 * time.Second)
	if !fireTail(r.status) {
		t.Fatal("no tail timer")
	}
	want := "🐍 execute_code: \"import json\" · 10s\n🔍 web_search: \"go 1.26\""
	if got := lastEditOf(api, firstBubble); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	stop()
	r.status.mu.Lock()
	n := len(r.status.tails)
	r.status.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d tails after stop, want 0", n)
	}
}

// TestRendererToolTimeOffMode checks that tool_progress off shows no time.
func TestRendererToolTimeOffMode(t *testing.T) {
	ch, api := tailChannel(t)
	ch.Cfg.ToolProgress = "off"
	r := ch.newRenderer(ctx, 5, "", true)
	tailWaits(r.status)
	stop := r.ToolTime("execute_code")
	stop()
	if r.status.tailTimer != nil || len(api.all()) != 0 {
		t.Fatal("off mode must show nothing:", api.methods())
	}
}

// TestChildTimeOnTheLineOfItsTool checks that the time of a child call goes on the child
// line of its tool, not on the newest line of the child.
func TestChildTimeOnTheLineOfItsTool(t *testing.T) {
	ch, api := tailChannel(t)
	clk := newFakeClock()
	r := ch.newRenderer(ctx, 5, "", true)
	r.key = "telegram:dm:5"
	r.status.Now = clk.Now
	tailWaits(r.status)
	ch.setActive(r)
	defer ch.clearActive(r)
	child := Source{Batch: 1, Child: "1/2"}
	r.status.Add(ctx, child, "web_search", "go 1.26", "")
	r.status.Add(ctx, child, "read_file", "a.go", "")
	stop := ch.ChildTime("telegram:dm:5", 1, "1/2", "web_search")
	defer stop()
	clk.Advance(10 * time.Second)
	if !fireTail(r.status) {
		t.Fatal("no tail timer")
	}
	want := "🔀 [1/2] web_search \"go 1.26\" · 10s\n🔀 [1/2] read_file \"a.go\""
	if got := lastEditOf(api, firstBubble); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// TestRendererTailMasksBeforeTheCut: in a group, a value that crosses rune 80 is masked.
func TestRendererTailMasksBeforeTheCut(t *testing.T) {
	ch, _ := tailChannel(t)
	ch.Outbound = func(_ string, _ int64, text string) (string, []security.Finding) {
		return strings.ReplaceAll(text, "opensesame", "«NAME»"), nil
	}
	ch.PrivateChat = func(id int64) bool { return id > 0 }
	group := ch.newRenderer(ctx, -100, "9", false)
	raw := []byte(strings.Repeat("x", 70) + " opensesame\n")
	if got, want := group.status.TailLines(raw, false), []string{strings.Repeat("x", 70) + " «NAME»"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}
