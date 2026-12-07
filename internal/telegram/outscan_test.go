package telegram

import (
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
