package tools

import (
	"bytes"
	"testing"
)

// BenchmarkTerminalLargeOutput measures the capture of a large terminal output: the writes
// into capBuffer, and the text that execIn returns from a full buffer.
func BenchmarkTerminalLargeOutput(b *testing.B) {
	chunk := bytes.Repeat([]byte("0123456789abcdef"), 2048) // 32 KB
	const total = 200 << 20                                 // 200 MB
	b.Run("write", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			c := newCapBuffer(defaultMaxOutputBytes)
			for n := 0; n < total; n += len(chunk) {
				_, _ = c.Write(chunk)
			}
		}
	})
	b.Run("capture", func(b *testing.B) {
		c := newCapBuffer(defaultMaxOutputBytes) // 8 MiB
		for n := 0; n < 16<<20; n += len(chunk) {
			_, _ = c.Write(chunk)
		}
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if s := captureText(c, "[exit code: 1]"); len(s) < defaultMaxOutputBytes {
				b.Fatalf("short capture: %d bytes", len(s))
			}
		}
	})
}
