package db

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// oldDB makes a state.db at schema version upTo with one session row, and closes it.
func oldDB(t *testing.T, upTo int) string {
	t.Helper()
	ctx := context.Background()
	p := filepath.Join(t.TempDir(), "state.db")
	sdb, err := sql.Open("sqlite", p+dsnParams)
	if err != nil {
		t.Fatal(err)
	}
	sdb.SetMaxOpenConns(1)
	old := &DB{DB: sdb}
	if _, err := old.ExecContext(ctx, `CREATE TABLE schema_version (version INTEGER PRIMARY KEY,
		name TEXT NOT NULL, applied_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	ms, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		if m.version <= upTo {
			if err := old.apply(ctx, m); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := old.ExecContext(ctx, "INSERT INTO sessions(id, title) VALUES('s1', 'before the migration')"); err != nil {
		t.Fatal(err)
	}
	old.Close()
	return p
}

var preName = regexp.MustCompile(`^pre-015-\d{8}-\d{6}\.db$`)

// A pending migration copies the file first. The copy holds the old schema and the rows.
func TestOpenCopiesBeforePendingMigration(t *testing.T) {
	p := oldDB(t, 14)
	d, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if d.SnapshotWarning != "" {
		t.Fatal(d.SnapshotWarning)
	}
	dir := SnapshotsDir(filepath.Dir(p))
	files, err := ListSnapshots(dir)
	if err != nil || len(files) != 1 || !preName.MatchString(files[0].Name) {
		t.Fatal(files, err)
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Fatal(fi.Mode())
	}
	if fi, _ := os.Stat(filepath.Join(dir, files[0].Name)); fi.Mode().Perm() != 0o600 {
		t.Fatal(fi.Mode())
	}
	c, err := OpenExisting(filepath.Join(dir, files[0].Name))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var v int
	var title string
	if err := c.QueryRow("SELECT max(version) FROM schema_version").Scan(&v); err != nil || v != 14 {
		t.Fatal("the copy must hold the old schema:", v, err)
	}
	if err := c.QueryRow("SELECT title FROM sessions WHERE id='s1'").Scan(&title); err != nil || title != "before the migration" {
		t.Fatal(title, err)
	}
	if v, err := d.SchemaVersion(context.Background()); err != nil || v != LatestVersion() {
		t.Fatal(v, err)
	}
}

// A new file and a current file get no copy.
func TestOpenNoCopyForNewOrCurrentFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state.db")
	for range 2 {
		d, err := Open(p)
		if err != nil {
			t.Fatal(err)
		}
		d.Close()
	}
	if _, err := os.Stat(SnapshotsDir(filepath.Dir(p))); !os.IsNotExist(err) {
		t.Fatal("no copy must exist:", err)
	}
}

// A failed copy leaves a warning, and the migration still runs.
func TestOpenMigratesAfterFailedCopy(t *testing.T) {
	p := oldDB(t, 14)
	// A file in place of the folder makes the copy fail.
	if err := os.WriteFile(SnapshotsDir(filepath.Dir(p)), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if !strings.Contains(d.SnapshotWarning, "snapshots") || !strings.Contains(d.SnapshotWarning, "migration 015") {
		t.Fatal(d.SnapshotWarning)
	}
	if v, err := d.SchemaVersion(context.Background()); err != nil || v != LatestVersion() {
		t.Fatal(v, err)
	}
}
