package security

import (
	"strings"
	"testing"
)

func TestCleanPreview(t *testing.T) {
	split := strings.Repeat("a", 190) + " 4111 1111 1111 1111"
	for _, c := range []struct {
		name, in  string
		isCommand bool
		limit     int
		want      string
	}{
		{"password change", "echo 'root:hunter2' | chpasswd", true, 200, "chpasswd"},
		{"long password change", "echo '" + strings.Repeat("x", 300) + "' | chpasswd", true, 200, "chpasswd"},
		{"control and format runes", "ls\x1b[31m red\u202e txt", true, 200, "ls red txt"},
		{"one line", "https://example.com/a\nb", false, 200, "https://example.com/a b"},
		{"card", "pay 4111 1111 1111 1111 now", false, 200, "pay [card ••••1111] now"},
		{"card split by the cut", split, false, 200, strings.Repeat("a", 190) + " •••• •••…"},
		{"limit", strings.Repeat("b", 50), false, 10, strings.Repeat("b", 9) + "…"},
	} {
		if got := CleanPreview(nil, c.in, c.isCommand, c.limit); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestCleanPreviewRedacts(t *testing.T) {
	red := NewRedactor([]string{"my-helius-value-0001"})
	got := CleanPreview(red, "curl -H 'k: my-helius-value-0001' https://x.io", true, 200)
	if strings.Contains(got, "my-helius-value-0001") || !strings.HasPrefix(got, "curl -H 'k: ") {
		t.Fatalf("%q", got)
	}
}

func TestCleanPreviewRedactsBeforeTheCut(t *testing.T) {
	secret := "my-helius-value-0001"
	red := NewRedactor([]string{secret})
	// The secret crosses rune 200, so a cut before the redaction keeps its start.
	in := strings.Repeat("a", 190) + " " + secret
	got := CleanPreview(red, in, false, 200)
	if strings.Contains(got, "my-heli") { // The mask keeps 6 runes.
		t.Fatalf("the start of the secret stays: %q", got)
	}
	// The markers are split, so that the push scan of GitHub does not see a key.
	key := "-----BEGIN " + "PRIVATE KEY-----\n" + strings.Repeat("A", 300) + "\n-----END " + "PRIVATE KEY-----"
	if got := CleanPreview(red, "echo '"+key+"'", true, 200); strings.Contains(got, "AAAA") {
		t.Fatalf("the key stays: %q", got)
	}
	// A format rune inside the secret does not hide it from the redaction.
	if got := CleanPreview(red, "k my-helius\u200b-value-0001", false, 200); strings.Contains(got, "value-0001") {
		t.Fatalf("the secret with a format rune stays: %q", got)
	}
}

func TestCleanPreviewLimitRange(t *testing.T) {
	for _, limit := range []int{0, -5} {
		if got := CleanPreview(nil, "abc", false, limit); got != "…" {
			t.Errorf("limit %d: got %q", limit, got)
		}
	}
	if got := CleanPreview(nil, strings.Repeat("c", 300), false, 500); len([]rune(got)) != 200 {
		t.Errorf("limit 500: got %d runes", len([]rune(got)))
	}
}
