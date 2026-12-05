package dbtest

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/db"
	_ "modernc.org/sqlite"
)

// freshCache points os.UserCacheDir at a new folder, so the next Open builds a template.
func freshCache(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", dir)
	t.Setenv("HOME", dir) // os.UserCacheDir uses HOME/Library/Caches on macOS
	return CacheDir()
}

func TestOpenGivesSeparateCopies(t *testing.T) {
	a, b := Open(t), Open(t)
	if _, err := a.Exec(`INSERT INTO sessions (id) VALUES ('only-in-a')`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := b.QueryRow(`SELECT count(*) FROM sessions WHERE id = 'only-in-a'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a write to one copy shows in the other: %d, %v", n, err)
	}
}

func TestOpenIsMigrated(t *testing.T) {
	d := Open(t)
	v, err := d.SchemaVersion(context.Background())
	if err != nil || v != db.LatestVersion() {
		t.Fatalf("version %d, %v", v, err)
	}
	var sync int
	if err := d.QueryRow("PRAGMA synchronous").Scan(&sync); err != nil || sync != 0 {
		t.Fatalf("synchronous is %d, want 0 (OFF): %v", sync, err)
	}
}

func TestTemplateBuiltInThisRunHasRows(t *testing.T) {
	dir := freshCache(t)
	seed := func(o *options) {
		o.seedVersion = "t1"
		o.seed = func(ctx context.Context, d *db.DB, end time.Time) error {
			_, err := d.ExecContext(ctx, `INSERT INTO sessions (id, started_at) VALUES ('seeded', ?)`, end.UnixMilli())
			return err
		}
	}
	d := Open(t, seed)
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM sessions WHERE id = 'seeded'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the copy has no seeded row: %d, %v", n, err)
	}
	names, _ := filepath.Glob(filepath.Join(dir, "seeded-*-t1-"+time.Now().UTC().Format("20060102")+".db"))
	if len(names) != 1 {
		t.Fatalf("want one seeded template, got %v", names)
	}
	if fi, err := os.Stat(names[0] + "-wal"); err == nil && fi.Size() > 0 {
		t.Fatal("the template has a WAL file with data: the checkpoint did not run before the rename")
	}
	raw, err := sql.Open("sqlite", "file:"+names[0]+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if err := raw.QueryRow(`SELECT count(*) FROM sessions WHERE id = 'seeded'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the template file has no seeded row: %d, %v", n, err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.tmp-*")); len(left) != 0 {
		t.Fatalf("temp files stay: %v", left)
	}
}

func TestCacheDirFallsBackToTempDir(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("HOME", "")
	if got, want := CacheDir(), filepath.Join(tmp, "tether-dbtest"); got != want {
		t.Fatalf("CacheDir() = %q, want %q", got, want)
	}
	d := Open(t)
	if err := d.Ping(); err != nil {
		t.Fatal(err)
	}
}

func TestDurableKeepsProductionPragmas(t *testing.T) {
	d := Durable()
	var o options
	d(&o)
	if !o.durable {
		t.Fatal("Durable must set durable")
	}
	h := Open(t, Durable())
	var sync int
	var file string
	if err := h.QueryRow("PRAGMA synchronous").Scan(&sync); err != nil || sync != 2 {
		t.Fatalf("synchronous is %d, want 2 (FULL): %v", sync, err)
	}
	if err := h.QueryRow("SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&file); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(file, filepath.Join(CacheDir(), "run-")) {
		t.Fatalf("the durable copy is at %q, want it under %q", file, filepath.Join(CacheDir(), "run-"))
	}
}

func TestBuildPrunesOldTemplates(t *testing.T) {
	dir := freshCache(t)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	for _, name := range []string{"empty-0000000000000000.db", "empty-1111111111111111.db", "empty-x.db.tmp-1-1"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"empty-0000000000000000.db", "empty-x.db.tmp-1-1"} {
		if err := os.Chtimes(filepath.Join(dir, name), old, old); err != nil {
			t.Fatal(err)
		}
	}
	Open(t) // builds the empty template of this hash, then prunes
	for name, keep := range map[string]bool{
		"empty-0000000000000000.db": false, // another hash, older than one day
		"empty-x.db.tmp-1-1":        false, // a broken build, older than one day
		"empty-1111111111111111.db": true,  // another hash, but new
	} {
		_, err := os.Stat(filepath.Join(dir, name))
		if keep != (err == nil) {
			t.Errorf("%s: keep %v, stat error %v", name, keep, err)
		}
	}
}
