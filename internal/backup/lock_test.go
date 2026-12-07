package backup

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/memory"
)

func TestLockBackupsKeepsTexts(t *testing.T) {
	dir := t.TempDir()
	release, err := lockBackups(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := lockBackups(dir); err == nil || err.Error() != "another backup is running in "+dir+". Wait for it to end, then try again" {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing")
	if _, err := lockBackups(missing); err == nil || !strings.HasPrefix(err.Error(), "open the folder "+missing+": ") {
		t.Fatal(err)
	}
}

func TestLockMemoryKeepsRules(t *testing.T) {
	data := t.TempDir()
	os.MkdirAll(filepath.Join(data, "memory"), 0o700)
	lockFile := filepath.Join(data, "memory", memory.LockFileName)
	release, err := lockMemory(context.Background(), data)
	if err != nil || release == nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lockFile); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("a missing lock file means no lock, and the backup makes no file:", err)
	}
	f, _ := os.OpenFile(lockFile, os.O_CREATE|os.O_RDWR, 0o600)
	defer f.Close()
	syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := lockMemory(ctx, data); err == nil || err.Error() != "wait for the memory lock: context deadline exceeded" {
		t.Fatal(err)
	}
	syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	release, err = lockMemory(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	release()
	release() // safe to call more than one time
}
