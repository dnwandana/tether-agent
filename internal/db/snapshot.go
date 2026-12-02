package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// SnapshotTo copies the live database to dst with VACUUM INTO. VACUUM INTO reads in one read
// transaction, so the copy is one consistent snapshot that includes the commits that are still
// only in the WAL. A read transaction does not block a writer in WAL mode.
//
// The empty file keeps mode 0600, because VACUUM INTO creates a missing file with the umask
// mode. The path goes in as a bound parameter, so a quote in the path cannot change the SQL.
func (d *DB) SnapshotTo(ctx context.Context, dst string) error {
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create the copy of state.db: %w", err)
	}
	if err := f.Close(); err != nil {
		return errors.Join(fmt.Errorf("create the copy of state.db: %w", err), os.Remove(dst))
	}
	if _, err := d.ExecContext(ctx, "VACUUM INTO ?", dst); err != nil {
		return errors.Join(fmt.Errorf("copy state.db: %w", err), os.Remove(dst))
	}
	return nil
}

// Check finds damage in the database. Backup, restore, and the snapshots use it before they
// trust a copy. quick_check gives one "ok" row when it finds no problem.
func (d *DB) Check(ctx context.Context) error {
	return quickCheck(ctx, d.DB)
}

// quickCheck runs PRAGMA quick_check on the connection pool of sdb.
func quickCheck(ctx context.Context, sdb *sql.DB) error {
	rows, err := sdb.QueryContext(ctx, "PRAGMA quick_check")
	if err != nil {
		return fmt.Errorf("check state.db: %w", err)
	}
	// Close the rows before the return, because the pool has only one connection.
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return fmt.Errorf("check state.db: %w", err)
		}
		return errors.New("check state.db: the integrity check gave no result")
	}
	var first string
	if err := rows.Scan(&first); err != nil {
		return fmt.Errorf("check state.db: %w", err)
	}
	if first != "ok" {
		return &IntegrityError{Line: first}
	}
	return nil
}

// IntegrityError tells that quick_check found damage. Line is the first row of quick_check, so
// a caller can name the database in its own words.
type IntegrityError struct {
	Line string
}

func (e *IntegrityError) Error() string {
	return "state.db failed the integrity check: " + e.Line
}

// CheckCopy runs quick_check on the snapshot file at path. It opens the file with its own
// read-only, immutable connection and no lock, so it leaves no -wal or -shm file next to the
// copy.
func CheckCopy(ctx context.Context, path string) error {
	if strings.ContainsRune(path, '?') {
		return fmt.Errorf("check %s: the path must not contain '?'", path)
	}
	// Check the file first, because the driver creates a missing file.
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("check %s: %w", path, err)
	}
	sdb, err := sql.Open("sqlite", "file:"+path+"?mode=ro&immutable=1")
	if err != nil {
		return fmt.Errorf("check %s: %w", path, err)
	}
	defer sdb.Close()
	sdb.SetMaxOpenConns(1)
	if err := quickCheck(ctx, sdb); err != nil {
		if _, ok := errors.AsType[*IntegrityError](err); ok {
			return err
		}
		return fmt.Errorf("check %s: %w", path, err)
	}
	return nil
}

// checkSnapshot checks a new snapshot file. Tests replace it.
var checkSnapshot = CheckCopy

// SnapshotsDir returns the folder of the state.db snapshots in the data folder.
func SnapshotsDir(dataDir string) string {
	return filepath.Join(dataDir, "snapshots")
}

// TakeSnapshot copies d to dir/name and checks the copy. It makes dir with mode 0700. The
// copy has mode 0600. It writes and checks the copy as dir/name.part, and then renames it to
// dir/name. A crash thus leaves only a .part file, which ListSnapshots does not count. It
// removes the .part file on each error, and an old .part file of the same name before the copy.
func TakeSnapshot(ctx context.Context, d *DB, dir, name string) (path string, err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("make the snapshot folder: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", fmt.Errorf("make the snapshot folder: %w", err)
	}
	path = filepath.Join(dir, name)
	part := path + ".part"
	if err := os.Remove(part); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("remove the old partial copy of state.db: %w", err)
	}
	if err := d.SnapshotTo(ctx, part); err != nil {
		return "", err
	}
	if err := checkSnapshot(ctx, part); err != nil {
		return "", errors.Join(err, os.Remove(part))
	}
	if err := os.Rename(part, path); err != nil {
		return "", errors.Join(fmt.Errorf("move the copy of state.db into place: %w", err), os.Remove(part))
	}
	return path, nil
}

// SnapshotFile is one snapshot in the snapshot folder.
type SnapshotFile struct {
	Name    string
	Size    int64
	ModTime time.Time
}

// ListSnapshots returns the regular files of dir that end in .db, newest first. A missing
// folder gives nil and no error.
func ListSnapshots(dir string) ([]SnapshotFile, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read the snapshot folder: %w", err)
	}
	var out []SnapshotFile
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".db") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("read the snapshot folder: %w", err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		out = append(out, SnapshotFile{Name: e.Name(), Size: info.Size(), ModTime: info.ModTime()})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].ModTime.Equal(out[j].ModTime) {
			return out[i].ModTime.After(out[j].ModTime)
		}
		return out[i].Name > out[j].Name
	})
	return out, nil
}

// snapshotKeep is the number of copies of each kind that the rotation keeps.
const snapshotKeep = 2

// preMaxAge is the age after which a pre-* copy goes, except the newest one.
const preMaxAge = 30 * 24 * time.Hour

// RotateSnapshots keeps the 2 newest pre-* copies and the 2 newest weekly-* copies of dir,
// and removes the older ones. It also removes each pre-* copy older than 30 days, except
// the newest one. It reads only the files that end in .db.
func RotateSnapshots(dir string, now time.Time) error {
	files, err := ListSnapshots(dir)
	if err != nil {
		return err
	}
	var pre, weekly []SnapshotFile
	for _, f := range files {
		switch {
		case strings.HasPrefix(f.Name, "pre-"):
			pre = append(pre, f)
		case strings.HasPrefix(f.Name, "weekly-"):
			weekly = append(weekly, f)
		}
	}
	var remove []string
	for i, f := range pre {
		if i >= snapshotKeep || (i > 0 && now.Sub(f.ModTime) > preMaxAge) {
			remove = append(remove, f.Name)
		}
	}
	for i, f := range weekly {
		if i >= snapshotKeep {
			remove = append(remove, f.Name)
		}
	}
	var errs []error
	for _, name := range remove {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
