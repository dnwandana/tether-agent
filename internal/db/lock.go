package db

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"github.com/dnwandana/tether-agent/internal/fsutil"
)

// The lock on <db path>.lock is a flock. It is independent of the fcntl locks of SQLite, so
// it does not change how SQLite locks the database. The kernel releases it when the process
// exits, so a crashed process leaves no stale lock.

// ErrRestoreRunning tells that tether restore holds the exclusive lock on the DB.
var ErrRestoreRunning = errors.New("a restore is running")

// ErrInUse tells that another tether process holds a shared lock on the DB.
var ErrInUse = errors.New("state.db is open in another tether process")

// LockPath returns the path of the lock file for the DB at dbPath.
func LockPath(dbPath string) string {
	return dbPath + ".lock"
}

// lockShared takes a shared lock on the lock file of dbPath. Each open DB holds one, so many
// processes can use the DB at the same time. When a restore holds the exclusive lock, the
// error wraps both ErrRestoreRunning and syscall.EWOULDBLOCK.
func lockShared(dbPath string) (*os.File, error) {
	h, err := fsutil.TryLock(LockPath(dbPath), fsutil.LockOptions{Shared: true})
	if errors.Is(err, fsutil.ErrLocked) {
		return nil, fmt.Errorf("%w: %w", ErrRestoreRunning, syscall.EWOULDBLOCK)
	}
	if err != nil {
		return nil, lockError(LockPath(dbPath), err)
	}
	return h.File(), nil
}

// LockExclusive takes the exclusive lock on the lock file of dbPath, and creates the file
// when it is missing. tether restore uses it to make sure that no other tether process has
// the DB open. It wraps ErrInUse when another process holds a lock. release unlocks and
// closes the file, and keeps the file.
func LockExclusive(dbPath string) (release func() error, err error) {
	h, err := fsutil.TryLock(LockPath(dbPath), fsutil.LockOptions{})
	if errors.Is(err, fsutil.ErrLocked) {
		return nil, fmt.Errorf("db: %w", ErrInUse)
	}
	if err != nil {
		return nil, lockError(LockPath(dbPath), err)
	}
	return h.Release, nil
}

// lockError gives the error of fsutil.TryLock the text of the db package.
func lockError(path string, err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) && pe.Op == "flock" {
		return fmt.Errorf("db: cannot lock %s: %w", path, pe.Err)
	}
	return fmt.Errorf("db: cannot open the lock file %s: %w", path, err)
}

// unlock releases the flock on f and closes f.
func unlock(f *os.File) error {
	uerr := syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return errors.Join(uerr, f.Close())
}
