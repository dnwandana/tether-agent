package telegram

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/security"
)

func testScan(_ string, _ int64, text string) (string, []security.Finding) {
	f := security.Scan(text, nil, nil)
	return security.RedactFindings(text, f), f
}

func TestOutScanOff(t *testing.T) {
	var o outScan // outbound.scan: false gives this value
	if o.active(-100) || o.mask("", -100, "4111 1111 1111 1111") != "4111 1111 1111 1111" ||
		o.files("", -100, []string{"a.txt"}) != nil {
		t.Fatal("an outScan with no scan function must change nothing")
	}
	if p := o.plan("", -100, "full", "send"); p.text != "send" || p.held || len(p.findings) != 0 {
		t.Fatal(p)
	}
}

func TestOutScanNilPrivateScansEachChat(t *testing.T) {
	o := outScan{scan: testScan}
	if !o.active(5) || !o.active(-100) {
		t.Fatal("a nil private function must scan each chat")
	}
	o.private = func(c int64) bool { return c > 0 }
	if o.active(5) || !o.active(-100) {
		t.Fatal("a private chat must not be scanned")
	}
}

func TestOutScanPlan(t *testing.T) {
	o := outScan{scan: testScan}
	p := o.plan("", -100, "a 4111 1111 1111 1111 b", "b 5500 0000 0000 0004")
	if p.text != "b [card ••••0004]" {
		t.Fatalf("text: %q", p.text)
	}
	if len(p.findings) != 1 || !p.held {
		t.Fatalf("findings: %v held: %v", p.findings, p.held)
	}
	if got := o.mask("", -100, "a 4111 1111 1111 1111 b"); got != "a [card ••••1111] b" {
		t.Fatal(got)
	}
}

const scanCard = "4111 1111 1111 1111"

// scanFile writes data to the file name in a new folder and returns the path.
func scanFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTextLike(t *testing.T) {
	fullHead := append(bytes.Repeat([]byte("a"), scanHeadBytes-1), 0xc3) // the cut is inside "é"
	for _, c := range []struct {
		name string
		head []byte
		want bool
	}{
		{"notes.TXT", []byte("\x00\xff"), true},          // a text extension, in each case
		{".env", []byte("\x00"), true},                   // a name that starts with .env
		{".env.production", []byte("\x00"), true},        // a name that starts with .env
		{"Makefile", []byte("all:\n\tgo build\n"), true}, // a text head
		{"data.bin", []byte("plain text"), true},         // a text head with an unknown extension
		{"long", fullHead, true},                         // a full head that ends inside a rune
		{"empty", nil, true},
		{"short", []byte("ab\xc3"), false}, // the file ends inside a rune
		{"pic.png", []byte("\x89PNG\r\n\x1a\n"), false},
		{"lib.so", []byte("\x7fELF\x02\x01\x01\x00"), false},
	} {
		if got := textLike(c.name, c.head); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestOutScanFilesReadsTextLikeFiles(t *testing.T) {
	card := []byte("card " + scanCard + "\n")
	filler := bytes.Repeat([]byte("all good here\n"), (2<<20)/14)
	// The first block ends 8 bytes after the start of the card number.
	edge := append(append(bytes.Repeat([]byte("a"), scanFileLimit-9), '\n'), []byte(scanCard+"\n")...)
	var utf16 []byte
	for _, b := range card {
		utf16 = append(utf16, b, 0)
	}
	cases := []struct {
		name, file string
		data       []byte
		held       bool
	}{
		{"a clean text file", "notes.txt", []byte("all good\n"), false},
		{"a NUL byte in a log", "app.log", append([]byte("start\x00\n"), card...), true},
		{"an invalid byte in a log", "app.log", append([]byte("start \xff\n"), card...), true},
		{"a secret after 2 MB", "big.log", append(append([]byte{}, filler...), card...), true},
		{"a secret at the end of a block", "edge.log", edge, true},
		{"a UTF-16 text file", "export.txt", utf16, true},
		{"no extension and a text head", "NOTES", card, true},
		{"a name that starts with .env", ".env.local", append([]byte("\x00"), card...), true},
		{"a PNG", "pic.png", append([]byte("\x89PNG\r\n\x1a\n\x00\x00"), card...), false},
		{"a JPEG", "photo.jpg", append([]byte("\xff\xd8\xff\xe0\x00\x10JFIF "), card...), false},
		{"a shared library", "lib.so", append([]byte("\x7fELF\x02\x01\x01\x00 "), card...), false},
		{"an empty file", "empty", nil, false},
	}
	o := outScan{scan: testScan}
	for _, c := range cases {
		p := scanFile(t, c.file, c.data)
		held := o.files("", -100, []string{p})
		if (len(held) == 1) != c.held || (c.held && held[0] != p) {
			t.Errorf("%s: held %v, want held=%v", c.name, held, c.held)
		}
	}
}

// The scan stops at the read limit: a secret after the limit is not found, and the scan does
// not read the rest of a large file.
func TestOutScanFilesStopsAtReadLimit(t *testing.T) {
	old := scanReadLimit
	scanReadLimit = 3 << 20
	t.Cleanup(func() { scanReadLimit = old })
	card := []byte("card " + scanCard + "\n")
	filler := bytes.Repeat([]byte("all good here\n"), (4<<20)/14)
	before := scanFile(t, "before.log", append(bytes.Repeat([]byte("a"), 2<<20), card...))
	after := scanFile(t, "after.log", append(append([]byte{}, filler...), card...))
	o := outScan{scan: testScan}
	if held := o.files("", -100, []string{before}); len(held) != 1 {
		t.Errorf("a secret before the limit: held %v, want 1 path", held)
	}
	if held := o.files("", -100, []string{after}); len(held) != 0 {
		t.Errorf("a secret after the limit: held %v, want none", held)
	}
}

// A file that cannot be read gets the name-only scan and one warning.
func TestOutScanFilesReadErrorScansTheName(t *testing.T) {
	var buf bytes.Buffer
	o := outScan{scan: testScan, log: slog.New(slog.NewTextHandler(&buf, nil))}
	dir := t.TempDir()
	gone := filepath.Join(dir, "notes.txt")
	named := filepath.Join(dir, "card "+scanCard+".txt")
	held := o.files("", -100, []string{gone, named})
	if len(held) != 1 || held[0] != named {
		t.Fatalf("only the file with a finding in its name is held: %v", held)
	}
	// The name of the second file has a finding, so the scan does not open that file.
	if n := strings.Count(buf.String(), "level=WARN"); n != 1 || !strings.Contains(buf.String(), gone) {
		t.Fatalf("one warning with the path: %s", buf.String())
	}
	// A nil logger is valid.
	if held := (&outScan{scan: testScan}).files("", -100, []string{gone}); held != nil {
		t.Fatal(held)
	}
}

// A file that becomes shorter during the block scan ends the scan with no panic. The scan
// keeps the result of the text that it read.
func TestOutScanFilesShrinkingFile(t *testing.T) {
	p := scanFile(t, "grow.log", bytes.Repeat([]byte("all good here\n"), (3<<20)/14))
	var texts []string
	o := outScan{scan: func(_ string, _ int64, text string) (string, []security.Finding) {
		texts = append(texts, text)
		if len(texts) == 2 { // the first block of the content
			if err := os.Truncate(p, 100); err != nil {
				t.Error(err)
			}
		}
		return text, nil
	}}
	if held := o.files("", -100, []string{p}); held != nil {
		t.Fatal(held)
	}
	if len(texts) != 2 || texts[0] != "grow.log" || len(texts[1]) != scanFileLimit ||
		!strings.HasPrefix(texts[1], "all good here\n") {
		t.Fatalf("%d scans", len(texts))
	}
}
