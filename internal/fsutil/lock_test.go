package fsutil

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func lockPath(t *testing.T) string { return filepath.Join(t.TempDir(), "x.lock") }

func TestTryLockHeldGivesErrLocked(t *testing.T) {
	p := lockPath(t)
	h, err := TryLock(p, LockOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()
	for _, o := range []LockOptions{{}, {Shared: true}} {
		if _, err := TryLock(p, o); err != ErrLocked {
			t.Fatalf("%+v: got %v, want ErrLocked", o, err)
		}
	}
}

func TestSharedLocksShare(t *testing.T) {
	p := lockPath(t)
	a, err := TryLock(p, LockOptions{Shared: true})
	b, err2 := TryLock(p, LockOptions{Shared: true})
	if err != nil || err2 != nil {
		t.Fatal(err, err2)
	}
	defer a.Release()
	defer b.Release()
	if _, err := TryLock(p, LockOptions{}); err != ErrLocked {
		t.Fatal(err)
	}
}

func TestLockFileModeAndHandleFile(t *testing.T) {
	p := lockPath(t)
	h, err := TryLock(p, LockOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if h.File().Name() != p {
		t.Fatal(h.File().Name())
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
		t.Fatal(st.Mode())
	}
	if err := h.Release(); err != nil {
		t.Fatal(err)
	}
	if err := h.Release(); err != nil { // a second Release is safe
		t.Fatal(err)
	}
	h2, err := TryLock(p, LockOptions{})
	if err != nil {
		t.Fatal("Release must free the lock:", err)
	}
	h2.Release()
}

func TestMissingOKGivesNoHandleAndNoFile(t *testing.T) {
	p := lockPath(t)
	h, err := TryLock(p, LockOptions{ReadOnly: true, MissingOK: true})
	if h != nil || err != nil {
		t.Fatal(h, err)
	}
	if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("ReadOnly must not create the file:", err)
	}
	_, err = TryLock(p, LockOptions{ReadOnly: true})
	var pe *os.PathError
	if !errors.Is(err, fs.ErrNotExist) || !errors.As(err, &pe) || pe.Op != "open" {
		t.Fatal(err)
	}
}

func TestReadOnlyLocksAFolder(t *testing.T) {
	dir := t.TempDir()
	h, err := TryLock(dir, LockOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()
	if _, err := TryLock(dir, LockOptions{ReadOnly: true}); err != ErrLocked {
		t.Fatal(err)
	}
}

func TestMkdirMode(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a", "b", "x.lock")
	var pe *os.PathError
	if _, err := TryLock(p, LockOptions{}); !errors.As(err, &pe) || pe.Op != "open" {
		t.Fatal("MkdirMode 0 makes no folder:", err)
	}
	h, err := TryLock(p, LockOptions{MkdirMode: 0o700})
	if err != nil {
		t.Fatal(err)
	}
	h.Release()
	if st, _ := os.Stat(filepath.Dir(p)); st.Mode().Perm() != 0o700 {
		t.Fatal(st.Mode())
	}
	file := filepath.Join(t.TempDir(), "file")
	os.WriteFile(file, nil, 0o600)
	if _, err := TryLock(filepath.Join(file, "sub", "x.lock"), LockOptions{MkdirMode: 0o700}); !errors.As(err, &pe) || pe.Op != "mkdir" {
		t.Fatal(err)
	}
}

func TestWaitDurationEndsWithErrLocked(t *testing.T) {
	p := lockPath(t)
	h, _ := TryLock(p, LockOptions{})
	defer h.Release()
	start := time.Now()
	_, err := Lock(context.Background(), p, LockOptions{Wait: 100 * time.Millisecond, PollEvery: 10 * time.Millisecond})
	if err != ErrLocked || time.Since(start) < 100*time.Millisecond {
		t.Fatal(err, time.Since(start))
	}
}

func TestWaitGetsTheLockAfterRelease(t *testing.T) {
	for _, o := range []LockOptions{
		{Wait: 2 * time.Second, PollEvery: 10 * time.Millisecond},
		{Wait: WaitForever, PollEvery: 10 * time.Millisecond},
		{Wait: WaitForever}, // one blocking flock
	} {
		p := lockPath(t)
		h, _ := TryLock(p, LockOptions{})
		time.AfterFunc(50*time.Millisecond, func() { h.Release() })
		h2, err := Lock(context.Background(), p, o)
		if err != nil {
			t.Fatalf("%+v: %v", o, err)
		}
		h2.Release()
	}
}

func TestWaitStopsWhenContextEnds(t *testing.T) {
	p := lockPath(t)
	h, _ := TryLock(p, LockOptions{})
	defer h.Release()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := Lock(ctx, p, LockOptions{Shared: true, Wait: WaitForever, PollEvery: 10 * time.Millisecond})
	if err != context.DeadlineExceeded {
		t.Fatal(err)
	}
}
