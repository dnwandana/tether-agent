package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/backup"
	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/security"
)

// dataDirWithDB returns a temp data dir that holds a migrated state.db.
func dataDirWithDB(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	d, err := db.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestBackupCommand(t *testing.T) {
	dir := dataDirWithDB(t)
	var out, errb bytes.Buffer
	if code := run([]string{"backup", "--data-dir", dir}, &out, &errb); code != 0 {
		t.Fatal(code, errb.String())
	}
	s := out.String()
	for _, want := range []string{
		"Backup saved: " + filepath.Join(dir, "backups") + "/tether-backup-",
		"The archive holds your messages. Keep it private.",
		"The archive does not hold .env. Copy .env on its own when you move to a new host.",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in:\n%s", want, s)
		}
	}
}

func TestBackupStdout(t *testing.T) {
	dir := dataDirWithDB(t)
	var out, errb bytes.Buffer
	if code := run([]string{"backup", "--data-dir", dir, "--out", "-"}, &out, &errb); code != 0 {
		t.Fatal(code, errb.String())
	}
	if !bytes.HasPrefix(out.Bytes(), []byte{0x1f, 0x8b}) || !strings.Contains(errb.String(), "Backup written to stdout (") {
		t.Fatal(errb.String())
	}
}

func TestBackupErrors(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"backup", "--data-dir", t.TempDir()}, &out, &errb); code != 1 ||
		!strings.HasPrefix(errb.String(), "backup: there is no state.db in ") {
		t.Fatal(code, errb.String())
	}
	errb.Reset()
	if code := run([]string{"backup", "extra"}, &out, &errb); code != 2 {
		t.Fatal(code)
	}
}

func TestPrintBackupReport(t *testing.T) {
	r := &backup.Result{
		Path: "/data/backups/tether-backup-20261028-174210.tar.gz",
		Size: 1363149,
		Manifest: backup.Manifest{
			Files: []backup.FileEntry{
				{Path: "state.db", Size: 5033165},
				{Path: "config.yaml", Size: 100},
				{Path: "memory/memory.md", Size: 10},
				{Path: "memory/user_profile.md", Size: 10},
				{Path: "skills/a/SKILL.md", Size: 10},
				{Path: "skills/a/ref.md", Size: 10},
				{Path: "skills/b/SKILL.md", Size: 10},
				{Path: "scripts/x.sh", Size: 10},
			},
			Redacted: backup.Redacted{StateDB: 2, Files: 1, KeyLikeCells: 2, KeyLikeFiles: 1},
		},
		Stats:        backup.DBStats{Messages: 1204, Sessions: 38},
		Skipped:      []string{"skills/link"},
		Replaced:     []backup.Replacement{{KeyPath: "providers.openai.api_key", Name: "OPENAI_API_KEY"}},
		Warnings:     []string{"mcp.servers.search.url"},
		ShortSecrets: []string{"SMTP_PIN"},
	}
	var b bytes.Buffer
	printBackupReport(&b, r)
	want := `state.db      4.8 MB  (1,204 messages, 38 sessions)
memory/       2 files
skills/       2 skills, 3 files
scripts/      1 file
config.yaml   1 literal secret replaced
  providers.openai.api_key -> ${OPENAI_API_KEY}
  The restore needs these names in .env.
config.yaml   1 value looks like a secret and is in the archive
  mcp.servers.search.url
  Move the secret to .env, and use ${NAME} in config.yaml.
Masked 2 known secret values in state.db.
Masked the known secret values in 1 text file.
Warning: 1 secret is shorter than 8 characters and is not masked: SMTP_PIN.
An encoded form of a secret (base64, URL) is not masked.
Note: 3 stored values hold text that looks like a key. The archive keeps them. Keep it private.
Skipped skills/link. The backup copies only regular files, and in memory/notes only files with a note name.
Backup saved: /data/backups/tether-backup-20261028-174210.tar.gz (1.3 MB)
The archive holds your messages. Keep it private.
The archive does not hold .env. Copy .env on its own when you move to a new host.
`
	if got := b.String(); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestPrintBackupReportEmpty(t *testing.T) {
	r := &backup.Result{
		Path:     "-",
		Size:     2048,
		Manifest: backup.Manifest{Files: []backup.FileEntry{{Path: "state.db", Size: 500}, {Path: "config.yaml", Size: 9}}},
	}
	var b bytes.Buffer
	printBackupReport(&b, r)
	want := `state.db      0.5 KB  (0 messages, 0 sessions)
config.yaml   saved with no change
An encoded form of a secret (base64, URL) is not masked.
Backup written to stdout (2.0 KB)
The archive holds your messages. Keep it private.
The archive does not hold .env. Copy .env on its own when you move to a new host.
`
	if got := b.String(); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestPrintBackupReportKeyNoteAtLimit(t *testing.T) {
	r := &backup.Result{
		Path: "-", Size: 2048,
		Manifest: backup.Manifest{
			Files:    []backup.FileEntry{{Path: "state.db", Size: 500}},
			Redacted: backup.Redacted{KeyLikeCells: backup.KeyLikeMax},
		},
	}
	var b bytes.Buffer
	printBackupReport(&b, r)
	got := b.String()
	if !strings.Contains(got, "Note: at least 1000 stored values hold text that looks like a key. The archive keeps them. Keep it private.\n") {
		t.Fatalf("missing note in:\n%s", got)
	}
	if strings.Contains(got, "Note: 1,000") || strings.Contains(got, "Note: 1000") {
		t.Fatalf("count has no limit text in:\n%s", got)
	}
}

func TestPrintBackupReportKeyNotePartialScan(t *testing.T) {
	r := &backup.Result{
		Path: "-", Size: 2048,
		Manifest: backup.Manifest{
			Files:    []backup.FileEntry{{Path: "state.db", Size: 500}},
			Redacted: backup.Redacted{KeyLikeCells: 3, KeyLikePartial: true},
		},
	}
	var b bytes.Buffer
	printBackupReport(&b, r)
	if got := b.String(); !strings.Contains(got, "Note: at least 3 stored values hold text that looks like a key.") {
		t.Fatalf("a partial scan must say at least:\n%s", got)
	}
}

func TestBackupSetsBoundNames(t *testing.T) {
	t.Cleanup(security.ResetPolicy)
	dir := dataDirWithDB(t)
	cfg := "exec_secrets:\n  GITHUB_PAT:\n    commands: [\"gh release\"]\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"backup", "--data-dir", dir}, &out, &errb); code != 0 {
		t.Fatal(code, errb.String())
	}
	if got := security.BoundSecretNames(); !slices.Equal(got, []string{"GITHUB_PAT"}) {
		t.Fatalf("bound names %v", got)
	}
}

func TestCountItemsSkipsDotFolders(t *testing.T) {
	c := countItems([]backup.FileEntry{
		{Path: "skills/a/SKILL.md"}, {Path: "skills/.history/7/SKILL.md"},
		{Path: "skills/.archive/b-3/SKILL.md"}, {Path: "skills/.hub/lock.json"},
	})
	if len(c.skillDirs) != 1 || !c.skillDirs["a"] || c.skillFiles != 4 {
		t.Fatalf("dirs %v, files %d", c.skillDirs, c.skillFiles)
	}
}

// The backup command changes only the bound names. It keeps the human-only list and the
// protected paths.
func TestBackupKeepsPolicy(t *testing.T) {
	security.SetPolicy(security.Policy{HumanOnly: []string{"recursive_delete"}, ProtectedPaths: []string{"/srv/data/"}})
	t.Cleanup(security.ResetPolicy)
	dir := dataDirWithDB(t)
	cfg := "exec_secrets:\n  DEPLOY_TOKEN:\n    commands: [\"deploy\"]\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"backup", "--data-dir", dir}, &out, &errb); code != 0 {
		t.Fatal(code, errb.String())
	}
	if !security.IsSecretName("DEPLOY_TOKEN", nil) {
		t.Fatal("the backup did not set the bound name")
	}
	if !security.IsHumanOnlyRaised("recursive_delete") {
		t.Fatal("the backup cleared the human-only list")
	}
	cmd := "rm /srv/data/a"
	if len(security.MatchAllDangerousParsed(cmd, security.ReadCommand(cmd))) == 0 {
		t.Fatal("the backup cleared the protected paths")
	}
}

func TestPrintBackupReportShortSecrets(t *testing.T) {
	report := func(names ...string) string {
		var b bytes.Buffer
		printBackupReport(&b, &backup.Result{Path: "-", Size: 2048, ShortSecrets: names,
			Manifest: backup.Manifest{Files: []backup.FileEntry{{Path: "state.db", Size: 500}}}})
		return b.String()
	}
	const encoded = "An encoded form of a secret (base64, URL) is not masked.\n"
	if got := report(); strings.Contains(got, "Warning:") || !strings.Contains(got, "\n"+encoded+"Backup written to stdout") {
		t.Fatalf("a backup with no short secret:\n%s", got)
	}
	if got := report("SMTP_PIN"); !strings.Contains(got, "\nWarning: 1 secret is shorter than 8 characters and is not masked: SMTP_PIN.\n"+encoded) {
		t.Fatalf("one short secret:\n%s", got)
	}
	if got := report("DB_PASSWORD", "SMTP_PIN"); !strings.Contains(got, "\nWarning: 2 secrets are shorter than 8 characters and are not masked: DB_PASSWORD, SMTP_PIN.\n"+encoded) {
		t.Fatalf("two short secrets:\n%s", got)
	}
}

func TestBackupNamesShortSecrets(t *testing.T) {
	t.Cleanup(security.ResetPolicy)
	dir := dataDirWithDB(t)
	cfg := "exec_secrets:\n  SMTP_PIN:\n    commands: [\"msmtp\"]\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("SMTP_PIN=1234\nPORT=8080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"backup", "--data-dir", dir}, &out, &errb); code != 0 {
		t.Fatal(code, errb.String())
	}
	line := ""
	for l := range strings.Lines(out.String()) {
		if strings.HasPrefix(l, "Warning: ") {
			line = strings.TrimSuffix(l, ".\n")
		}
	}
	_, list, ok := strings.Cut(line, " not masked: ")
	names := strings.Split(list, ", ")
	// The environment of the host can add a name. The value never shows.
	if !ok || !slices.Contains(names, "SMTP_PIN") || slices.Contains(names, "PORT") || strings.Contains(line, "1234") || strings.Contains(line, "8080") {
		t.Fatalf("the warning line: %q in:\n%s", line, out.String())
	}
	if !strings.Contains(out.String(), "An encoded form of a secret (base64, URL) is not masked.\n") {
		t.Fatal(out.String())
	}
}
