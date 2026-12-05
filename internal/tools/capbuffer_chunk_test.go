package tools

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

// refBuffer is the old capBuffer.Write: one loop step for each byte of the ring part.
type refBuffer struct {
	headMax, tailMax int
	head, tail       []byte
	tailPos, tailLen int
	dropped          int64
}

func (c *refBuffer) write(p []byte) {
	if room := c.headMax - len(c.head); room > 0 {
		k := min(room, len(p))
		c.head = append(c.head, p[:k]...)
		p = p[k:]
	}
	if len(p) == 0 || c.tailMax == 0 {
		c.dropped += int64(len(p))
		return
	}
	if c.tail == nil {
		c.tail = make([]byte, c.tailMax)
	}
	if len(p) > c.tailMax {
		c.dropped += int64(len(p) - c.tailMax)
		p = p[len(p)-c.tailMax:]
	}
	for _, by := range p {
		if c.tailLen == c.tailMax {
			c.dropped++
		} else {
			c.tailLen++
		}
		c.tail[c.tailPos] = by
		c.tailPos = (c.tailPos + 1) % c.tailMax
	}
}

// TestCapBufferChunkedWrites compares writes of odd sizes across the end of the ring with the
// byte loop of the old Write.
func TestCapBufferChunkedWrites(t *testing.T) {
	data := make([]byte, 1000)
	for i := range data {
		data[i] = byte('a' + i%26)
	}
	for _, limit := range []int{16, 17, 64, 301} {
		for _, chunk := range []int{1, 3, 5, 7, 13, 31, 64, 100, 400} {
			t.Run(fmt.Sprintf("limit %d chunk %d", limit, chunk), func(t *testing.T) {
				got := newCapBuffer(limit)
				ref := &refBuffer{headMax: got.headMax, tailMax: got.tailMax}
				for off := 0; off < len(data); off += chunk {
					p := data[off:min(off+chunk, len(data))]
					if n, err := got.Write(p); n != len(p) || err != nil {
						t.Fatal(n, err)
					}
					ref.write(p)
					if got.dropped != ref.dropped || got.tailLen != ref.tailLen || got.tailPos != ref.tailPos {
						t.Fatalf("at %d: dropped %d len %d pos %d, want %d %d %d", off,
							got.dropped, got.tailLen, got.tailPos, ref.dropped, ref.tailLen, ref.tailPos)
					}
					if !bytes.Equal(got.head, ref.head) || !bytes.Equal(got.tail, ref.tail) {
						t.Fatalf("at %d: the kept bytes differ", off)
					}
					for _, n := range []int{0, 1, 5, limit} {
						a, am := got.TailBytes(n)
						if b, bm := oldTailBytes(got, n); !bytes.Equal(a, b) || am != bm {
							t.Fatalf("at %d: TailBytes(%d) = %q %v, want %q %v", off, n, a, am, b, bm)
						}
					}
				}
			})
		}
	}
}

// TestCapBufferAppendToMatchesString checks appendTo and Len against String.
func TestCapBufferAppendToMatchesString(t *testing.T) {
	for _, size := range []int{0, 5, 16, 40} {
		c := newCapBuffer(16)
		_, _ = c.Write(bytes.Repeat([]byte("xy"), size/2))
		var b strings.Builder
		b.WriteString("pre:")
		c.appendTo(&b)
		if want := "pre:" + c.String(); b.String() != want {
			t.Fatalf("size %d: appendTo gives %q, want %q", size, b.String(), want)
		}
		if c.Len() != len(c.String()) {
			t.Fatalf("size %d: Len %d, want %d", size, c.Len(), len(c.String()))
		}
	}
}
