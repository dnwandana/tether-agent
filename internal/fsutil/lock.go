// Package fsutil holds the file lock and the atomic write that many packages share. It imports
// only the standard library.
package fsutil

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// NoWait makes Lock return ErrLocked at once when the lock is held.
const NoWait time.Duration = 0

// WaitForever makes Lock wait until it gets the lock.
const WaitForever time.Duration = -1

// ErrLocked means another holder has the lock.
var ErrLocked = errors.New("fsutil: the file is locked")

// LockOptions selects how Lock opens and locks the file.
type LockOptions struct {
	// Shared takes a shared lock in place of an exclusive lock.
	Shared bool
	// ReadOnly opens the file for reading and never creates it. A folder works too.
	ReadOnly bool
	// MissingOK makes a missing file give (nil, nil). It is for ReadOnly.
	MissingOK bool
	// MkdirMode, when not 0, makes the parent folders with this mode.
	MkdirMode os.FileMode
	// Wait is NoWait, WaitForever, or the longest time to wait for the lock.
	Wait time.Duration
	// PollEvery is the time between two tries. 0 means 10 ms. With WaitForever and 0, Lock
	// makes one blocking flock.
	PollEvery time.Duration
}

// Handle is a held lock.
type Handle struct {
	mu sync.Mutex
	f  *os.File
}

// File returns the locked file.
func (h *Handle) File() *os.File { return h.f }

// Release unlocks and closes the file. A call after the first returns nil.
func (h *Handle) Release() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.f == nil {
		return nil
	}
	f := h.f
	h.f = nil
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return f.Close()
}

// TryLock takes the lock and never waits.
func TryLock(path string, o LockOptions) (*Handle, error) {
	o.Wait = NoWait
	return Lock(context.Background(), path, o)
}

// Lock opens path and takes a flock on it. The errors have a fixed form: the error of
// os.MkdirAll or os.OpenFile, ErrLocked, ctx.Err(), or an *os.PathError with Op "flock".
func Lock(ctx context.Context, path string, o LockOptions) (*Handle, error) {
	if o.MkdirMode != 0 {
		if err := os.MkdirAll(filepath.Dir(path), o.MkdirMode); err != nil {
			return nil, err
		}
	}
	var f *os.File
	var err error
	if o.ReadOnly {
		f, err = os.OpenFile(path, os.O_RDONLY, 0)
	} else {
		f, err = os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	}
	if err != nil {
		if o.MissingOK && errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	how := syscall.LOCK_EX
	if o.Shared {
		how = syscall.LOCK_SH
	}
	fd := int(f.Fd())
	fail := func(err error) (*Handle, error) {
		f.Close()
		return nil, err
	}
	if o.Wait == WaitForever && o.PollEvery == 0 {
		for {
			err := syscall.Flock(fd, how)
			if err == syscall.EINTR {
				continue
			}
			if err != nil {
				return fail(&os.PathError{Op: "flock", Path: path, Err: err})
			}
			return &Handle{f: f}, nil
		}
	}
	poll := o.PollEvery
	if poll <= 0 {
		poll = 10 * time.Millisecond
	}
	start := time.Now()
	for {
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		err := syscall.Flock(fd, how|syscall.LOCK_NB)
		if err == nil {
			return &Handle{f: f}, nil
		}
		if err == syscall.EINTR {
			continue
		}
		if err != syscall.EWOULDBLOCK {
			return fail(&os.PathError{Op: "flock", Path: path, Err: err})
		}
		if o.Wait == NoWait || (o.Wait > 0 && time.Since(start) >= o.Wait) {
			return fail(ErrLocked)
		}
		select {
		case <-ctx.Done():
			return fail(ctx.Err())
		case <-time.After(poll):
		}
	}
}
