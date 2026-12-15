package telegram

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/tools"
)

// fireTail runs the pending tail timer now. It returns false when no tail timer waits.
func fireTail(s *Status) bool {
	s.mu.Lock()
	stop, gen := s.tailTimer, s.tailGen
	s.mu.Unlock()
	if stop == nil || !stop() {
		return false
	}
	s.onTail(gen)
	return true
}

// tailWaits makes the tail timer of s record its waits. The timer never fires by itself, so
// the test runs it with fireTail.
func tailWaits(s *Status) *[]time.Duration {
	waits := &[]time.Duration{}
	s.tailAfter = func(d time.Duration, _ func()) func() bool {
		*waits = append(*waits, d)
		return func() bool { return true }
	}
	return waits
}

// rawLines is a TailLines function that gives the raw lines with no change.
func rawLines(raw []byte, _ bool) []string {
	if len(raw) == 0 {
		return nil
	}
	return strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
}

// readText returns a read function that gives text.
func readText(text string) func() ([]byte, bool) {
	return func() ([]byte, bool) { return []byte(text), false }
}

func TestTailShowsTimeAndLines(t *testing.T) {
	s, api, clk := statusWithFakeAPI(t, "all")
	waits := tailWaits(s)
	s.TailLines = rawLines
	s.Add(ctx, Source{}, "terminal", "go test ./...", "{}")
	stop := s.StartTail(ctx, Source{}, "terminal", readText("ok   internal/gateway  48.9s\n=== RUN TestStartupUnder100ms\n"))
	if api.count("editMessageText") != 0 {
		t.Fatal("the tail must wait 10 s:", api.methods())
	}
	clk.Advance(10 * time.Second)
	if !fireTail(s) {
		t.Fatal("no tail timer")
	}
	want := "💻 terminal: \"go test ./...\" · 10s\n  ok   internal/gateway  48.9s\n  === RUN TestStartupUnder100ms"
	if got := lastEditOf(api, firstBubble); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	clk.Advance(4 * time.Minute)
	fireTail(s)
	if got := lastEditOf(api, firstBubble); !strings.HasPrefix(got, "💻 terminal: \"go test ./...\" · 4m10s\n  ok   internal/gateway") {
		t.Fatal(got)
	}
	if !slices.Equal(*waits, []time.Duration{10 * time.Second, 10 * time.Second, 10 * time.Second}) {
		t.Fatalf("waits %v", *waits)
	}
	stop()
	if !fireTimerAfter(s, clk) {
		t.Fatal("the end of the call must flush the plain line")
	}
	if got := lastEditOf(api, firstBubble); got != `💻 terminal: "go test ./..."` {
		t.Fatal(got)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tailTimer != nil || len(s.tails) != 0 {
		t.Fatal("the last stop must stop the tail timer")
	}
}

// TestTailVerboseTimeOnTheToolLine checks that the elapsed time of a "verbose" line goes on
// the tool line, before the JSON arguments, and not after the JSON line.
func TestTailVerboseTimeOnTheToolLine(t *testing.T) {
	s, api, clk := statusWithFakeAPI(t, "verbose")
	tailWaits(s)
	s.TailLines = rawLines
	s.Add(ctx, Source{}, "terminal", "go test ./...", `{"command":"go test ./..."}`)
	stop := s.StartTail(ctx, Source{}, "terminal", readText("ok   internal/gateway\n"))
	defer stop()
	clk.Advance(10 * time.Second)
	if !fireTail(s) {
		t.Fatal("no tail timer")
	}
	want := "💻 terminal(command) · 10s\n{\"command\":\"go test ./...\"}\n  ok   internal/gateway"
	if got := lastEditOf(api, firstBubble); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestTailEvery20sInGroup(t *testing.T) {
	s, _, clk := statusWithFakeAPI(t, "all")
	waits := tailWaits(s)
	s.TailEvery = 20 * time.Second
	s.Add(ctx, Source{}, "terminal", "make", "{}")
	stop := s.StartTail(ctx, Source{}, "terminal", readText("x\n"))
	defer stop()
	clk.Advance(10 * time.Second)
	fireTail(s)
	if !slices.Equal(*waits, []time.Duration{10 * time.Second, 20 * time.Second}) {
		t.Fatalf("waits %v, want the first update after 10 s and then each 20 s", *waits)
	}
}

// TestTailNoOutputShowsTimeOnly checks a long call that prints nothing: the time still
// updates, and no empty block line shows.
func TestTailNoOutputShowsTimeOnly(t *testing.T) {
	s, api, clk := statusWithFakeAPI(t, "all")
	tailWaits(s)
	s.TailLines = func(raw []byte, mid bool) []string { return TailText(raw, mid, nil, nil, nil) }
	s.Add(ctx, Source{}, "terminal", "sleep 600", "{}")
	stop := s.StartTail(ctx, Source{}, "terminal", func() ([]byte, bool) { return nil, false })
	defer stop()
	for i, want := range []string{"10s", "20s", "30s"} {
		clk.Advance(10 * time.Second)
		fireTail(s)
		if got := lastEditOf(api, firstBubble); got != `💻 terminal: "sleep 600" · `+want {
			t.Fatalf("update %d: %q", i+1, got)
		}
	}
	s.TailLines = func([]byte, bool) []string { return []string{"", "   "} }
	clk.Advance(10 * time.Second)
	fireTail(s)
	if got := lastEditOf(api, firstBubble); got != `💻 terminal: "sleep 600" · 40s` {
		t.Fatalf("a blank block line must not show: %q", got)
	}
}

// TestTailPaceHoldSendsNewestText checks that a held update sends nothing, and that the
// next flush sends the newest text one time.
func TestTailPaceHoldSendsNewestText(t *testing.T) {
	s, api, clk, ft, _ := pacedStatus(t, 42)
	tailWaits(s)
	s.TailLines = rawLines
	s.Add(ctx, Source{}, "terminal", "make", "{}") // the first send goes out at once
	out := "step 1\n"
	stop := s.StartTail(ctx, Source{}, "terminal", func() ([]byte, bool) { return []byte(out), false })
	defer stop()
	clk.Advance(10 * time.Second)
	takeSlot(t, s)
	fireTail(s) // the edit gets a pace hold
	if api.count("editMessageText") != 0 {
		t.Fatal("a held edit must send nothing:", api.methods())
	}
	out = "step 2\n"
	clk.Advance(10 * time.Second)
	fireTail(s)
	ft.run()
	want := "💻 terminal: \"make\" · 20s\n  step 2"
	if edits := api.textsOf("editMessageText"); len(edits) != 1 || edits[0] != want {
		t.Fatalf("edits %q, want one edit %q", edits, want)
	}
}

func TestTailNewModeShowsUnderTheFirstLine(t *testing.T) {
	s, api, clk := statusWithFakeAPI(t, "new")
	tailWaits(s)
	s.TailLines = rawLines
	s.Add(ctx, Source{}, "terminal", "a", "{}")
	s.Add(ctx, Source{}, "terminal", "b", "{}") // no line of its own in "new" mode
	stop := s.StartTail(ctx, Source{}, "terminal", readText("x\n"))
	defer stop()
	clk.Advance(10 * time.Second)
	fireTail(s)
	if got := lastEditOf(api, firstBubble); got != "💻 terminal: \"a\" · 10s\n  x" {
		t.Fatal(got)
	}
}

func TestTailOffAndNoEdit(t *testing.T) {
	s, api, _ := statusWithFakeAPI(t, "off")
	tailWaits(s)
	stop := s.StartTail(ctx, Source{}, "terminal", readText("x\n"))
	stop()
	if s.tailTimer != nil || len(api.all()) != 0 {
		t.Fatal("off mode must show nothing:", api.methods())
	}

	s2, api2, clk2 := statusWithFakeAPI(t, "all")
	tailWaits(s2)
	s2.TailLines = rawLines
	s2.Add(ctx, Source{}, "terminal", "make", "{}")
	s2.mu.Lock()
	s2.noEdit = true
	s2.mu.Unlock()
	stop2 := s2.StartTail(ctx, Source{}, "terminal", readText("x\n"))
	defer stop2()
	clk2.Advance(10 * time.Second)
	if fireTail(s2) {
		t.Fatal("a message that cannot be edited must get no tail timer")
	}
	if api2.count("editMessageText") != 0 || api2.count("sendMessage") != 1 {
		t.Fatal(api2.methods())
	}
}

// TestTailSplitMovesTheSlot checks that a tail that does not fit closes the bubble with the
// plain line, and that the line with its tail moves into the new bubble.
func TestTailSplitMovesTheSlot(t *testing.T) {
	s, api, clk := statusWithFakeAPI(t, "all")
	tailWaits(s)
	a80, b80 := strings.Repeat("a", 80), strings.Repeat("b", 80)
	s.TailLines = func([]byte, bool) []string { return []string{a80, b80} }
	for i := 0; ; i++ {
		s.mu.Lock()
		n := UTF16Len(s.textOf(s.lines))
		s.mu.Unlock()
		if n > statusTextLimit-150 {
			break
		}
		s.Add(ctx, Source{}, fmt.Sprintf("t%d", i), strings.Repeat("p", 30), "{}")
	}
	s.Add(ctx, Source{}, "terminal", "make", "{}")
	stop := s.StartTail(ctx, Source{}, "terminal", readText("x\n"))
	clk.Advance(10 * time.Second)
	fireTail(s)
	sends := api.textsOf("sendMessage")
	want := "💻 terminal: \"make\" · 10s\n  " + a80 + "\n  " + b80
	if len(sends) != 2 || sends[1] != want {
		t.Fatalf("sends %q", sends)
	}
	if got := lastEditOf(api, firstBubble); !strings.HasSuffix(got, "\n💻 terminal: \"make\"") {
		t.Fatalf("the closed bubble must keep the plain line: %q", got)
	}
	stop()
	fireTimerAfter(s, clk)
	if got := lastEditOf(api, firstBubble+1); got != `💻 terminal: "make"` {
		t.Fatal(got)
	}
}

func TestTailChildTimeOnly(t *testing.T) {
	s, api, clk := statusWithFakeAPI(t, "all")
	tailWaits(s)
	s.TailLines = rawLines
	child := Source{Batch: 1, Child: "1/2"}
	s.Add(ctx, child, "terminal", "make", "")
	stop := s.StartTail(ctx, child, "terminal", nil)
	defer stop()
	clk.Advance(10 * time.Second)
	fireTail(s)
	if got := lastEditOf(api, firstBubble); got != `🔀 [1/2] terminal "make" · 10s` {
		t.Fatal(got)
	}
}

func TestTailCloseStopsTheTimer(t *testing.T) {
	s, api, _ := statusWithFakeAPI(t, "all")
	tailWaits(s)
	s.Add(ctx, Source{}, "terminal", "make", "{}")
	stop := s.StartTail(ctx, Source{}, "terminal", readText("x\n"))
	s.Close(ctx, false)
	s.mu.Lock()
	timer, n := s.tailTimer, len(s.tails)
	s.mu.Unlock()
	if timer != nil || n != 0 {
		t.Fatal("Close must stop the tail timer and drop the tails")
	}
	calls := len(api.all())
	stop()
	if len(api.all()) != calls {
		t.Fatal("a stop after Close must send nothing:", api.methods())
	}
}

// padBubble adds one "pad" line, so that the open bubble has room free UTF-16 units.
func padBubble(t *testing.T, s *Status, room int) {
	t.Helper()
	s.mu.Lock()
	n := UTF16Len(s.textOf(s.lines))
	s.mu.Unlock()
	base := UTF16Len(tools.ToolLine("all", "pad", "x", "{}", 0)) - 1 // the line with no preview characters
	k := statusTextLimit - room - n - 1 - base                       // 1 for the newline
	if k < 1 {
		t.Fatalf("setup: no room for the pad line: %d", k)
	}
	old := s.PreviewChars
	s.PreviewChars = k
	s.Add(ctx, Source{}, "pad", strings.Repeat("p", k), "{}")
	s.PreviewChars = old
}

// TestTailOnTheLineOfItsTool checks that the tail goes on the line of its tool, also when
// a newer line of the same source exists.
func TestTailOnTheLineOfItsTool(t *testing.T) {
	s, api, clk := statusWithFakeAPI(t, "all")
	tailWaits(s)
	s.TailLines = rawLines
	s.Add(ctx, Source{}, "terminal", "make", "{}")
	s.Add(ctx, Source{}, "read_file", "a.go", "{}")
	stop := s.StartTail(ctx, Source{}, "terminal", readText("x\n"))
	defer stop()
	clk.Advance(10 * time.Second)
	if !fireTail(s) {
		t.Fatal("no tail timer")
	}
	want := "💻 terminal: \"make\" · 10s\n  x\n📖 read_file: \"a.go\""
	if got := lastEditOf(api, firstBubble); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// TestTailNoTimeWithoutItsToolLine checks that an entry shows no time while the open bubble
// has no line of its tool, and that it shows the time when such a line comes.
func TestTailNoTimeWithoutItsToolLine(t *testing.T) {
	s, api, clk := statusWithFakeAPI(t, "all")
	tailWaits(s)
	s.Add(ctx, Source{}, "read_file", "a.go", "{}")
	stop := s.StartTail(ctx, Source{}, "execute_code", nil)
	defer stop()
	clk.Advance(10 * time.Second)
	fireTail(s)
	for _, txt := range append(api.textsOf("sendMessage"), api.textsOf("editMessageText")...) {
		if strings.Contains(txt, tailSep) {
			t.Fatalf("no line of execute_code, so no time: %q", txt)
		}
	}
	s.Add(ctx, Source{}, "execute_code", "x", "{}")
	clk.Advance(10 * time.Second)
	fireTail(s)
	want := "📖 read_file: \"a.go\"\n🐍 execute_code: \"x\" · 20s"
	if got := lastEditOf(api, firstBubble); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// TestTailTwoEntriesShowTheOldest checks that one (×2) line shows the time of its oldest
// running call, and the time of the other call after the oldest ends.
func TestTailTwoEntriesShowTheOldest(t *testing.T) {
	s, api, clk := statusWithFakeAPI(t, "all")
	tailWaits(s)
	s.Add(ctx, Source{}, "execute_code", "a", "{}")
	stopA := s.StartTail(ctx, Source{}, "execute_code", nil)
	clk.Advance(5 * time.Second)
	s.Add(ctx, Source{}, "execute_code", "b", "{}")
	stopB := s.StartTail(ctx, Source{}, "execute_code", nil)
	defer stopB()
	for range 3 { // t = 10 s, 15 s, 20 s
		clk.Advance(5 * time.Second)
		fireTail(s)
	}
	if got := lastEditOf(api, firstBubble); got != `🐍 execute_code: "b" (×2) · 20s` {
		t.Fatal("the line must show the time of the oldest call:", got)
	}
	stopA()
	fireTimerAfter(s, clk)
	if got := lastEditOf(api, firstBubble); got != `🐍 execute_code: "b" (×2) · 10s` {
		t.Fatal("after the oldest call ends, the line shows the next call:", got)
	}
}

// TestTailSplitKeepsEachToolOnItsLine checks a split with two tools of one parallel round:
// each line moves into the new bubble with its own time.
func TestTailSplitKeepsEachToolOnItsLine(t *testing.T) {
	s, api, clk := statusWithFakeAPI(t, "all")
	tailWaits(s)
	s.Add(ctx, Source{}, "execute_code", "import json", "{}")
	s.Add(ctx, Source{}, "web_search", "go 1.26", "{}")
	padBubble(t, s, 8) // one time (6 units) fits, two times do not
	stopA := s.StartTail(ctx, Source{}, "execute_code", nil)
	stopB := s.StartTail(ctx, Source{}, "web_search", nil)
	defer stopA()
	defer stopB()
	clk.Advance(10 * time.Second)
	fireTail(s)
	want := "🐍 execute_code: \"import json\" · 10s\n🔍 web_search: \"go 1.26\" · 10s"
	if sends := api.textsOf("sendMessage"); len(sends) != 2 || sends[1] != want {
		t.Fatalf("sends %q", sends)
	}
	if got := lastEditOf(api, firstBubble); strings.Contains(got, tailSep) {
		t.Fatal("the closed bubble must keep the plain lines:", got[max(0, len(got)-120):])
	}
}
