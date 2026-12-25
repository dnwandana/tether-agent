package ctxmgr

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var markerRE = regexp.MustCompile(`\[… (\d+) chars omitted\. Full output: (\S+\.txt)\. Use read_file with offset to see more\.\]`)

func TestShortOutputUnchanged(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spill")
	out, err := Truncate("abc", 50000, dir)
	if err != nil || out != "abc" {
		t.Fatal(out, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("a short output must not create a spill file")
	}
}

func TestExactlyMaxUnchanged(t *testing.T) {
	in := strings.Repeat("é", 100)
	out, err := Truncate(in, 100, t.TempDir())
	if err != nil || out != in {
		t.Fatal("max runes must stay unchanged", err)
	}
}

func TestHeadTailAndSpill(t *testing.T) {
	dir := t.TempDir()
	in := strings.Repeat("a", 30000) + strings.Repeat("m", 40000) + strings.Repeat("z", 30000)
	out, err := Truncate(in, 50000, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, strings.Repeat("a", 30000)+"\n") || !strings.HasSuffix(out, "\n"+strings.Repeat("z", 15000)) {
		t.Fatal("head/tail")
	}
	m := markerRE.FindStringSubmatch(out)
	if m == nil {
		t.Fatal("marker")
	}
	if m[1] != "55000" {
		t.Fatal("omitted count", m[1])
	}
	full, err := os.ReadFile(m[2])
	if err != nil || string(full) != in {
		t.Fatal("spill must hold everything", err)
	}
	if !strings.HasPrefix(m[2], dir) || !regexp.MustCompile(`^\d{8}-\d{6}[0-9a-f]{6}\.txt$`).MatchString(filepath.Base(m[2])) {
		t.Fatal("spill path", m[2])
	}
}

func TestSpillDirCreatedPrivate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cache", "spill")
	if _, err := Truncate(strings.Repeat("x", 200), 100, dir); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(dir)
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatal(fi, err)
	}
}

func TestSpillWriteFailureIsError(t *testing.T) {
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := Truncate(strings.Repeat("x", 200), 100, file)
	if err == nil || out != "" {
		t.Fatal("a failed spill write must return an error and no text", out)
	}
}

// Binary or invalid UTF-8 output gives valid UTF-8 that never splits a rune.
func TestInvalidUTF8NeverSplitsRunes(t *testing.T) {
	in := strings.Repeat("é", 40000) + string([]byte{0xff, 0xfe}) + strings.Repeat("ü", 40000)
	out, err := Truncate(in, 50000, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !utf8.ValidString(out) {
		t.Fatal("output must be valid UTF-8")
	}
	b, _ := json.Marshal(out)
	if !json.Valid(b) {
		t.Fatal("json")
	}
	if !strings.HasPrefix(out, strings.Repeat("é", 30000)) || !strings.HasSuffix(out, strings.Repeat("ü", 15000)) {
		t.Fatal("head/tail counted in runes")
	}
}

func TestInvalidUTF8ShortOutputSanitized(t *testing.T) {
	out, err := Truncate("ok"+string([]byte{0xff})+"ok", 50000, t.TempDir())
	if err != nil || out != "ok�ok" {
		t.Fatalf("%q %v", out, err)
	}
}

func TestSanitizeUTF8(t *testing.T) {
	if got := SanitizeUTF8("a\xffb\xc3"); got != "a�b�" || !utf8.ValidString(got) {
		t.Fatalf("%q", got)
	}
	if got := SanitizeUTF8("héllo"); got != "héllo" {
		t.Fatal(got)
	}
}

func TestCleanupSpillOlderThan7Days(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "old.txt")
	fresh := filepath.Join(dir, "new.txt")
	os.WriteFile(old, nil, 0o600)
	os.WriteFile(fresh, nil, 0o600)
	now := time.Now()
	os.Chtimes(old, now.Add(-8*24*time.Hour), now.Add(-8*24*time.Hour))
	n, err := CleanupSpill(dir, 7*24*time.Hour, now)
	if err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("fresh kept")
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("old removed")
	}
}

func TestCleanupSpillMissingDir(t *testing.T) {
	n, err := CleanupSpill(filepath.Join(t.TempDir(), "none"), time.Hour, time.Now())
	if err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

func TestWriteSpill(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cache", "spill")
	path, err := WriteSpill(dir, "delegate_task", "{\n  \"results\": []\n}\n")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(path) != dir ||
		!regexp.MustCompile(`^delegate_task-\d{8}-\d{6}[0-9a-f]{6}\.txt$`).MatchString(filepath.Base(path)) {
		t.Fatal(path)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "{\n  \"results\": []\n}\n" {
		t.Fatalf("%q %v", data, err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal(info, err)
	}
	// The source cannot leave the folder.
	path, err = WriteSpill(dir, "../x y", "a")
	if err != nil || filepath.Dir(path) != dir || !strings.HasPrefix(filepath.Base(path), "___x_y-") {
		t.Fatal(path, err)
	}
	// An empty source gives a name with no source part.
	path, err = WriteSpill(dir, "", "a")
	if err != nil || !regexp.MustCompile(`^\d{8}-\d{6}[0-9a-f]{6}\.txt$`).MatchString(filepath.Base(path)) {
		t.Fatal(path, err)
	}
	// A folder that cannot exist gives an error and no path.
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if path, err := WriteSpill(filepath.Join(blocked, "spill"), "delegate_task", "a"); err == nil || path != "" {
		t.Fatal(path, err)
	}
}

func TestTruncateNamedSpillName(t *testing.T) {
	dir := t.TempDir()
	s := strings.Repeat("w", 200)
	out, err := TruncateNamed(s, 100, dir, "web_fetch")
	if err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatal(entries)
	}
	name := entries[0].Name()
	if !regexp.MustCompile(`^web_fetch-\d{8}-\d{6}[0-9a-f]{6}\.txt$`).MatchString(name) ||
		!strings.Contains(out, filepath.Join(dir, name)) {
		t.Fatal(name, out)
	}
	// A bad rune in the source cannot leave the folder.
	dir2 := t.TempDir()
	if _, err := TruncateNamed(s, 100, dir2, "../mcp/x y"); err != nil {
		t.Fatal(err)
	}
	if e, _ := os.ReadDir(dir2); len(e) != 1 || !strings.HasPrefix(e[0].Name(), "___mcp_x_y-") {
		t.Fatal(e)
	}
	// Truncate keeps the plain name.
	dir3 := t.TempDir()
	if _, err := Truncate(s, 100, dir3); err != nil {
		t.Fatal(err)
	}
	if e, _ := os.ReadDir(dir3); len(e) != 1 || !regexp.MustCompile(`^\d{8}-\d{6}[0-9a-f]{6}\.txt$`).MatchString(e[0].Name()) {
		t.Fatal(e)
	}
}
