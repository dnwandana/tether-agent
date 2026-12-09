package telegram

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// BenchmarkOutScanFiles5MB scans one text file of 5 MB with the real rules. The scan reads the
// full content of each text-like file of a send to a chat that is not private.
func BenchmarkOutScanFiles5MB(b *testing.B) {
	line := []byte("INFO the job ran with no error and sent nothing\n")
	p := filepath.Join(b.TempDir(), "big.log")
	if err := os.WriteFile(p, bytes.Repeat(line, (5<<20)/len(line)), 0o600); err != nil {
		b.Fatal(err)
	}
	o := outScan{scan: testScan}
	b.SetBytes(5 << 20)
	b.ReportAllocs()
	for b.Loop() {
		if held := o.files("", -100, []string{p}); len(held) != 0 {
			b.Fatal(held)
		}
	}
}
