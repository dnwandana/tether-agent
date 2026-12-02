package db

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

var snapCtx = context.Background()

// liveDB opens <tmp>/state.db with one session row and one message row. The rows stay in
// the WAL, because live stays open until the test ends.
func liveDB(t *testing.T) (dir string, live *DB) {
	t.Helper()
	dir = t.TempDir()
	live, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { live.Close() })
	if _, err := live.Exec("INSERT INTO sessions(id, title) VALUES('s1', 'snapshot')"); err != nil {
		t.Fatal(err)
	}
	if _, err := live.Exec("INSERT INTO messages(session_id, role, content) VALUES('s1', 'user', 'hello snapshot')"); err != nil {
		t.Fatal(err)
	}
	return dir, live
}

func TestSnapshotHasWALRows(t *testing.T) {
	dir, live := liveDB(t)
	if fi, _ := os.Stat(filepath.Join(dir, "state.db-wal")); fi == nil || fi.Size() == 0 {
		t.Fatal("the row must still be in the WAL")
	}
	dst := filepath.Join(t.TempDir(), "copy.db")
	if err := live.SnapshotTo(snapCtx, dst); err != nil {
		t.Fatal(err)
	}
	c, err := OpenExisting(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var n int
	if err := c.QueryRow("SELECT count(*) FROM messages WHERE content='hello snapshot'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal(n)
	}
}

func TestSnapshotDoesNotBlockWriter(t *testing.T) {
	dir, live := liveDB(t)
	w, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	tx, err := w.BeginTx(snapCtx, nil) // holds the write lock (_txlock=immediate)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("INSERT INTO kv(key, value) VALUES('during', 'x')"); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "copy.db")
	if err := live.SnapshotTo(snapCtx, dst); err != nil {
		t.Fatal("the snapshot waited for the writer:", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal("the writer failed after the snapshot:", err)
	}
	c, err := OpenExisting(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var n int
	if err := c.QueryRow("SELECT count(*) FROM kv WHERE key='during'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("an uncommitted row is in the copy")
	}
}

func TestSnapshotMode0600(t *testing.T) {
	old := syscall.Umask(0o022)
	defer syscall.Umask(old)
	_, live := liveDB(t)
	dst := filepath.Join(t.TempDir(), "copy.db")
	if err := live.SnapshotTo(snapCtx, dst); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatal(fi.Mode())
	}
}

func TestSnapshotPathWithQuoteAndSpace(t *testing.T) {
	_, live := liveDB(t)
	dst := filepath.Join(t.TempDir(), "it's a dir", "copy.db")
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := live.SnapshotTo(snapCtx, dst); err != nil {
		t.Fatal(err)
	}
	c, err := OpenExisting(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Check(snapCtx); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotExistingDstFails(t *testing.T) {
	_, live := liveDB(t)
	dst := filepath.Join(t.TempDir(), "keep.db")
	if err := os.WriteFile(dst, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := live.SnapshotTo(snapCtx, dst); err == nil {
		t.Fatal("SnapshotTo must not overwrite a file that exists")
	}
	b, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(b); got != "keep" {
		t.Fatalf("SnapshotTo changed the file that exists: %q", got)
	}
}

func TestSnapshotFailRemovesDst(t *testing.T) {
	_, live := liveDB(t)
	dst := filepath.Join(t.TempDir(), "copy.db")
	live.Close()
	if err := live.SnapshotTo(snapCtx, dst); err == nil {
		t.Fatal("SnapshotTo on a closed DB must fail")
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatal("the failed snapshot left the file:", err)
	}
}

func TestCheckLiveDB(t *testing.T) {
	_, live := liveDB(t)
	if err := live.Check(snapCtx); err != nil {
		t.Fatal(err)
	}
	if got := (&IntegrityError{Line: "row 3 missing"}).Error(); got != "state.db failed the integrity check: row 3 missing" {
		t.Fatal(got)
	}
}

// CheckCopy opens the copy read-only and leaves no -wal or -shm file next to it.
func TestCheckCopyLeavesNoLockFiles(t *testing.T) {
	_, live := liveDB(t)
	dir := filepath.Join(t.TempDir(), "it's a dir")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "copy.db")
	if err := live.SnapshotTo(snapCtx, dst); err != nil {
		t.Fatal(err)
	}
	if err := CheckCopy(snapCtx, dst); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Stat(dst + suffix); !os.IsNotExist(err) {
			t.Fatalf("CheckCopy left %s: %v", suffix, err)
		}
	}
}

func TestCheckCopyDamaged(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "bad.db")
	if err := os.WriteFile(dst, []byte("SQLite format 3\x00 this is not a database page"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CheckCopy(snapCtx, dst); err == nil {
		t.Fatal("a damaged copy must fail the check")
	}
	if err := CheckCopy(snapCtx, filepath.Join(t.TempDir(), "missing.db")); err == nil {
		t.Fatal("a missing copy must fail the check")
	}
}

func TestSnapshotsDir(t *testing.T) {
	if got := SnapshotsDir("/d"); got != filepath.Join("/d", "snapshots") {
		t.Fatal(got)
	}
}

// TakeSnapshot makes the folder 0700 and the copy 0600, also with a umask of 022.
func TestTakeSnapshotModes(t *testing.T) {
	old := syscall.Umask(0o022)
	defer syscall.Umask(old)
	data, live := liveDB(t)
	dir := SnapshotsDir(data)
	path, err := TakeSnapshot(snapCtx, live, dir, "weekly-20261202.db")
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(dir, "weekly-20261202.db") {
		t.Fatal(path)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatal(fi.Mode(), err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatal(fi.Mode(), err)
	}
}

// A copy that fails the check is removed, and the error names the first row of the check.
func TestTakeSnapshotRemovesBadCopy(t *testing.T) {
	data, live := liveDB(t)
	old := checkSnapshot
	t.Cleanup(func() { checkSnapshot = old })
	checkSnapshot = func(context.Context, string) error { return &IntegrityError{Line: "page 7 is bad"} }
	dir := SnapshotsDir(data)
	_, err := TakeSnapshot(snapCtx, live, dir, "pre-016-20261202-101500.db")
	if err == nil || !strings.Contains(err.Error(), "page 7 is bad") {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "pre-016-20261202-101500.db")); !os.IsNotExist(err) {
		t.Fatal("a bad copy must be removed:", err)
	}
}

// TakeSnapshot checks the copy as a .part file and renames it only after the check. It
// replaces an old .part file that a crash left, and it leaves no .part file.
func TestTakeSnapshotWritesPartFirst(t *testing.T) {
	data, live := liveDB(t)
	dir := SnapshotsDir(data)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	final := filepath.Join(dir, "weekly-20261202.db")
	if err := os.WriteFile(final+".part", []byte("half a copy from a crash"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := checkSnapshot
	t.Cleanup(func() { checkSnapshot = old })
	var checked string
	checkSnapshot = func(ctx context.Context, path string) error {
		checked = path
		if _, err := os.Stat(final); !os.IsNotExist(err) {
			t.Error("the final name must not exist before the check:", err)
		}
		return CheckCopy(ctx, path)
	}
	path, err := TakeSnapshot(snapCtx, live, dir, "weekly-20261202.db")
	if err != nil {
		t.Fatal(err)
	}
	if path != final || checked != final+".part" {
		t.Fatal(path, checked)
	}
	if _, err := os.Stat(final + ".part"); !os.IsNotExist(err) {
		t.Fatal("the .part file must go:", err)
	}
	if fi, err := os.Stat(final); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatal(fi, err)
	}
	if err := CheckCopy(snapCtx, final); err != nil {
		t.Fatal(err)
	}
}

// A copy that fails the check leaves no .part file and no file at the final name.
func TestTakeSnapshotBadCopyLeavesNoPart(t *testing.T) {
	data, live := liveDB(t)
	old := checkSnapshot
	t.Cleanup(func() { checkSnapshot = old })
	checkSnapshot = func(context.Context, string) error { return &IntegrityError{Line: "page 7 is bad"} }
	dir := SnapshotsDir(data)
	if _, err := TakeSnapshot(snapCtx, live, dir, "weekly-20261202.db"); err == nil {
		t.Fatal("a bad copy must fail")
	}
	if got := names(t, dir); len(got) != 0 {
		t.Fatal("a bad copy must leave no file:", got)
	}
}

// A failed rename removes the .part file. A folder at the final name makes the rename fail.
func TestTakeSnapshotRenameFailRemovesPart(t *testing.T) {
	data, live := liveDB(t)
	dir := SnapshotsDir(data)
	final := filepath.Join(dir, "weekly-20261202.db")
	if err := os.MkdirAll(filepath.Join(final, "inner"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := TakeSnapshot(snapCtx, live, dir, "weekly-20261202.db"); err == nil {
		t.Fatal("the rename onto a folder must fail")
	}
	if _, err := os.Stat(final + ".part"); !os.IsNotExist(err) {
		t.Fatal("the .part file must go:", err)
	}
}

// snapFile writes a snapshot file of size bytes with the age.
func snapFile(t *testing.T, dir, name string, size int, age time.Duration, now time.Time) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
	at := now.Add(-age)
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

// The rotation keeps the 2 newest pre-* and weekly-* copies. Files that do not end in .db,
// and .db files of other names, stay.
func TestRotateSnapshotsKeepsTwoOfEachKind(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	snapFile(t, dir, "pre-013-20261120-090000.db", 1, 12*day, now)
	snapFile(t, dir, "pre-014-20261125-090000.db", 1, 7*day, now)
	snapFile(t, dir, "pre-015-20261201-090000.db", 1, 1*day, now)
	snapFile(t, dir, "weekly-20261111.db", 1, 21*day, now)
	snapFile(t, dir, "weekly-20261118.db", 1, 14*day, now)
	snapFile(t, dir, "weekly-20261125.db", 1, 7*day, now)
	snapFile(t, dir, "weekly-20261028.db.part", 1, 35*day, now)
	snapFile(t, dir, "notes.txt", 1, 60*day, now)
	snapFile(t, dir, "manual.db", 1, 60*day, now)
	if err := RotateSnapshots(dir, now); err != nil {
		t.Fatal(err)
	}
	want := []string{"manual.db", "notes.txt", "pre-014-20261125-090000.db", "pre-015-20261201-090000.db",
		"weekly-20261028.db.part", "weekly-20261118.db", "weekly-20261125.db"}
	if got := names(t, dir); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// A pre-* copy older than 30 days goes, but the newest pre-* copy always stays.
func TestRotateSnapshotsAgeRule(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	snapFile(t, dir, "pre-011-20261020-090000.db", 1, 43*day, now)
	snapFile(t, dir, "pre-012-20261025-090000.db", 1, 38*day, now)
	snapFile(t, dir, "weekly-20261020.db", 1, 43*day, now)
	if err := RotateSnapshots(dir, now); err != nil {
		t.Fatal(err)
	}
	want := []string{"pre-012-20261025-090000.db", "weekly-20261020.db"}
	if got := names(t, dir); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	snapFile(t, dir, "pre-013-20261201-090000.db", 1, day, now)
	if err := RotateSnapshots(dir, now); err != nil {
		t.Fatal(err)
	}
	want = []string{"pre-013-20261201-090000.db", "weekly-20261020.db"}
	if got := names(t, dir); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestListSnapshots(t *testing.T) {
	if got, err := ListSnapshots(filepath.Join(t.TempDir(), "missing")); got != nil || err != nil {
		t.Fatal(got, err)
	}
	dir := t.TempDir()
	now := time.Now()
	snapFile(t, dir, "weekly-20261125.db", 300, 7*24*time.Hour, now)
	snapFile(t, dir, "pre-015-20261201-090000.db", 100, time.Hour, now)
	snapFile(t, dir, "pre-016-20261202-090000.db.part", 50, 0, now)
	if err := os.Mkdir(filepath.Join(dir, "folder.db"), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := ListSnapshots(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "pre-015-20261201-090000.db" || got[0].Size != 100 ||
		got[1].Name != "weekly-20261125.db" || got[1].Size != 300 || !got[0].ModTime.After(got[1].ModTime) {
		t.Fatalf("%+v", got)
	}
}
