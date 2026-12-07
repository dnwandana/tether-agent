// Package gatewaylock holds the gateway lock of a data dir. It is a small package, so tether
// restore can check for a running gateway without an import of the gateway runtime.
package gatewaylock

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/dnwandana/tether-agent/internal/fsutil"
)

// LockedError is the error of Acquire when another process holds the lock. tether restore
// reads PID from it.
type LockedError struct {
	// PID is the number text from the lock file, or "unknown".
	PID string
}

func (e *LockedError) Error() string {
	return "another gateway is running (pid " + e.PID + "); stop it first or use tether chat"
}

// Acquire takes the gateway lock at path and writes the PID of the process into the file. The
// lock is an advisory flock: it ends when the process exits, so a crashed gateway leaves no
// stale lock. When another process holds the lock, the error names its PID. release frees the
// lock and keeps the file.
func Acquire(path string) (release func() error, err error) {
	h, err := fsutil.TryLock(path, fsutil.LockOptions{})
	if errors.Is(err, fsutil.ErrLocked) {
		return nil, &LockedError{PID: holderPID(path)}
	}
	if err != nil {
		return nil, lockError("gateway: cannot lock %s: %w", path, err)
	}
	f := h.File()
	err = f.Truncate(0)
	if err == nil {
		_, err = f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	}
	if err != nil {
		_ = h.Release()
		return nil, fmt.Errorf("gateway: cannot write the PID to %s: %w", path, err)
	}
	return h.Release, nil
}

// holderPID reads the PID text of the lock file, or gives "unknown".
func holderPID(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return "unknown"
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, 32))
	pid := strings.TrimSpace(string(b))
	if _, perr := strconv.Atoi(pid); perr != nil {
		return "unknown"
	}
	return pid
}

// lockError gives the error of fsutil.TryLock the text of this package. flockFormat has the
// text for a flock error.
func lockError(flockFormat, path string, err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) && pe.Op == "flock" {
		return fmt.Errorf(flockFormat, path, pe.Err)
	}
	return fmt.Errorf("gateway: cannot open the lock file %s: %w", path, err)
}

// Held reports if a running gateway holds the lock at path. The update command uses it to find
// a running gateway without a write to the data folder. It opens the file read-only and never
// creates it, so a missing file means that no gateway runs. It tries a shared lock and
// releases that lock at once.
func Held(path string) (bool, error) {
	h, err := fsutil.TryLock(path, fsutil.LockOptions{Shared: true, ReadOnly: true, MissingOK: true})
	if errors.Is(err, fsutil.ErrLocked) {
		return true, nil
	}
	if err != nil {
		return false, lockError("gateway: cannot probe the lock %s: %w", path, err)
	}
	if h == nil {
		return false, nil
	}
	_ = h.Release()
	return false, nil
}
