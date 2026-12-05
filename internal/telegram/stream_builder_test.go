package telegram

import (
	"runtime"
	"strings"
	"testing"
)

// TestDeltaAppendsWithoutFullCopy checks that Delta adds the text with no copy of the full
// segment, and that the segment keeps each delta in order.
func TestDeltaAppendsWithoutFullCopy(t *testing.T) {
	s, _, _ := streamer(t, false)
	s.Delta(ctx, "x")
	s.mu.Lock()
	s.editsOff = true // Delta now only adds the text.
	s.mu.Unlock()
	const n = 10000
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range n {
		s.Delta(ctx, "abcd")
	}
	runtime.ReadMemStats(&after)
	if got := after.TotalAlloc - before.TotalAlloc; got > 8<<20 {
		t.Fatalf("%d deltas allocated %d bytes, want at most 8 MiB", n, got)
	}
	s.mu.Lock()
	text := s.acc.String()
	s.mu.Unlock()
	if want := "x" + strings.Repeat("abcd", n); text != want {
		t.Fatalf("the segment has %d bytes, want %d", len(text), len(want))
	}
}
