package tools

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"time"
)

// recTail is a TailRegistry that keeps the read function of each start and counts the
// stops.
type recTail struct {
	mu    sync.Mutex
	reads []func() ([]byte, bool)
	stops int
}

func (r *recTail) Start(read func() ([]byte, bool)) func() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reads = append(r.reads, read)
	return func() {
		r.mu.Lock()
		r.stops++
		r.mu.Unlock()
	}
}

func (r *recTail) counts() (starts, stops int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.reads), r.stops
}

// TestCapBufferTailBytes reads the tail from the head while the ring is empty, across the
// head and the ring, and from the ring after a drop.
func TestCapBufferTailBytes(t *testing.T) {
	c := newCapBuffer(16) // a head of 8 bytes and a ring of 8 bytes
	if b, mid := c.TailBytes(4); len(b) != 0 || mid {
		t.Fatalf("empty: %q %v", b, mid)
	}
	c.Write([]byte("abcdefgh"))
	if b, mid := c.TailBytes(4); string(b) != "efgh" || !mid {
		t.Fatalf("head only, cut: %q %v", b, mid)
	}
	if b, mid := c.TailBytes(16); string(b) != "abcdefgh" || mid {
		t.Fatalf("head only, all: %q %v", b, mid)
	}
	c.Write([]byte("ij"))
	if b, mid := c.TailBytes(4); string(b) != "ghij" || !mid {
		t.Fatalf("head and ring: %q %v", b, mid)
	}
	if b, mid := c.TailBytes(16); string(b) != "abcdefghij" || mid {
		t.Fatalf("head and ring, all: %q %v", b, mid)
	}
	c.Write([]byte("klmnopqrst")) // the ring keeps "mnopqrst" and drops 4 bytes
	if b, mid := c.TailBytes(4); string(b) != "qrst" || !mid {
		t.Fatalf("ring after a drop: %q %v", b, mid)
	}
	if b, mid := c.TailBytes(16); string(b) != "mnopqrst" || !mid {
		t.Fatalf("ring after a drop, all: %q %v", b, mid)
	}
	// The result is a copy: a later write does not change it.
	b, _ := c.TailBytes(4)
	c.Write([]byte("XYZW"))
	if string(b) != "qrst" {
		t.Fatalf("the result changed: %q", b)
	}
}

// TestCapBufferTailBytesDefaultSize uses the default capture limit: 5000 bytes stay in the
// head, and the read takes the last 4 KB.
func TestCapBufferTailBytesDefaultSize(t *testing.T) {
	c := newCapBuffer(0)
	c.Write([]byte(strings.Repeat("x", 904) + strings.Repeat("y", 4096)))
	b, mid := c.TailBytes(tailReadBytes)
	if len(b) != 4096 || string(b) != strings.Repeat("y", 4096) || !mid {
		t.Fatalf("len %d, mid %v", len(b), mid)
	}
}

func TestExecRegistersTail(t *testing.T) {
	rec := &recTail{}
	env := newEnv(t)
	env.Gate = allowAll{}
	env.Tail = rec
	out := runToolEnv(t, &TerminalTool{DefaultTimeout: time.Minute}, `{"command":"printf 'one\\ntwo\\n'"}`, env)
	if out != "one\ntwo\n" {
		t.Fatalf("%q", out)
	}
	if starts, stops := rec.counts(); starts != 1 || stops != 1 {
		t.Fatalf("starts %d, stops %d, want 1 and 1", starts, stops)
	}
	raw, mid := rec.reads[0]()
	if string(raw) != "one\ntwo\n" || mid {
		t.Fatalf("%q %v", raw, mid)
	}
	// A nil Tail registers nothing and does not fail.
	env.Tail = nil
	runToolEnv(t, &TerminalTool{DefaultTimeout: time.Minute}, `{"command":"echo fine"}`, env)
}

func TestBackgroundHasNoTail(t *testing.T) {
	rec := &recTail{}
	env := newEnv(t)
	env.Gate = allowAll{}
	env.Tail = rec
	runToolEnv(t, &TerminalTool{DefaultTimeout: time.Minute, SpillDir: t.TempDir()}, `{"command":"echo hi","background":true}`, env)
	if starts, _ := rec.counts(); starts != 0 {
		t.Fatalf("a background call must not register a tail: %d starts", starts)
	}
}

func TestCommandFailed(t *testing.T) {
	for text, want := range map[string]bool{
		"":                                   false,
		"hello\n":                            false,
		"[no output]":                        false,
		"boom\n[exit code: 2]":               true,
		"[exit code: -1]":                    true,
		"[exit code: 0]":                     false,
		"[timed out after 120s]":             true,
		"partial\n[killed by signal killed]": true,
		"x\n[wait failed: boom]":             false,
		"the log says [exit code: 1] here":   false,
		"boom\n[exit code: 1]\nnote line":    true,
		"  [exit code: 3]  ":                 true,
		"x\n[exit code: 2]\n[A was not given: no pin]\n[B is unknown.]": true,
		"boom\n[exit code: 1]\n\n\n":                                    true,
		// A note line in the output of the command, for example in a printed log, is not
		// a failure when the output ends clean.
		"old log\n[exit code: 1]\nline 1\nline 2\nline 3\n":           false,
		"[timed out after 120s]\nline 1\nline 2\nline 3":              false,
		"[killed by signal killed]\n\nline 1\n\nline 2\n\nline 3\n\n": false,
	} {
		if got := CommandFailed(text); got != want {
			t.Errorf("CommandFailed(%q) = %v, want %v", text, got, want)
		}
	}
}

// oldTailBytes is the first TailBytes, which copied all the kept output. The test compares
// the short copy with it.
func oldTailBytes(c *capBuffer, n int) ([]byte, bool) {
	var ring []byte
	if c.tailLen > 0 {
		start := (c.tailPos - c.tailLen + c.tailMax) % c.tailMax
		ring = make([]byte, 0, c.tailLen)
		if start+c.tailLen <= c.tailMax {
			ring = append(ring, c.tail[start:start+c.tailLen]...)
		} else {
			ring = append(ring, c.tail[start:]...)
			ring = append(ring, c.tail[:c.tailLen-(c.tailMax-start)]...)
		}
	}
	if c.dropped > 0 {
		k := min(n, len(ring))
		return ring[len(ring)-k:], true
	}
	all := append(append([]byte(nil), c.head...), ring...)
	k := min(n, len(all))
	return all[len(all)-k:], k < len(all)
}

// TestCapBufferTailBytesMatchesFullCopy compares TailBytes with the full copy for each read
// size, after each write: the head only, the head and a ring that wraps, and a ring that
// wrapped many times.
func TestCapBufferTailBytesMatchesFullCopy(t *testing.T) {
	for _, limit := range []int{1, 2, 7, 16, 33} {
		c := newCapBuffer(limit)
		next := byte(0)
		// The sizes give writes into the head, writes that fill the head and start the ring,
		// writes that wrap the ring, and writes that are longer than the ring.
		for step, size := range []int{0, 1, 2, 3, 1, 5, 8, 1, 13, 40, 2, 3, 70, 1, 1, 9} {
			p := make([]byte, size)
			for i := range p {
				p[i] = 'a' + next%26
				next++
			}
			c.Write(p)
			for n := 0; n <= limit+3; n++ {
				got, gotMid := c.TailBytes(n)
				want, wantMid := oldTailBytes(c, n)
				if !bytes.Equal(got, want) || gotMid != wantMid {
					t.Fatalf("limit %d, step %d, n %d: got %q %v, want %q %v", limit, step, n, got, gotMid, want, wantMid)
				}
			}
		}
		if c.dropped == 0 {
			t.Fatalf("limit %d: the writes must wrap the ring and drop bytes", limit)
		}
	}
}
