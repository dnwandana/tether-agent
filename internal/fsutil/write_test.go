package fsutil

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func perm(t *testing.T, p string) os.FileMode {
	t.Helper()
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

func TestWriteAtomicMode(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	if err := WriteAtomic(a, []byte("x"), WriteOptions{Mode: 0o640}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(a); string(got) != "x" || perm(t, a) != 0o640 {
		t.Fatalf("%q %v", got, perm(t, a))
	}
	if err := WriteAtomic(b, []byte("y"), WriteOptions{}); err != nil || perm(t, b) != 0o600 {
		t.Fatal("Mode 0 keeps the 0600 of os.CreateTemp:", err)
	}
}

func TestWriteAtomicKeepMode(t *testing.T) {
	dir := t.TempDir()
	old, fresh := filepath.Join(dir, "old"), filepath.Join(dir, "new")
	os.WriteFile(old, []byte("1"), 0o600)
	os.Chmod(old, 0o604)
	o := WriteOptions{Mode: 0o644, KeepMode: true}
	if err := WriteAtomic(old, []byte("2"), o); err != nil || perm(t, old) != 0o604 {
		t.Fatal(err, perm(t, old))
	}
	if err := WriteAtomic(fresh, []byte("2"), o); err != nil || perm(t, fresh) != 0o644 {
		t.Fatal(err, perm(t, fresh))
	}
}

func TestWriteAtomicMkdirMode(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a", "b", "f")
	var pe *os.PathError
	if err := WriteAtomic(p, nil, WriteOptions{}); !errors.As(err, &pe) || pe.Op != "open" {
		t.Fatal("MkdirMode 0 makes no folder:", err)
	}
	if err := WriteAtomic(p, nil, WriteOptions{MkdirMode: 0o700}); err != nil || perm(t, filepath.Dir(p)) != 0o700 {
		t.Fatal(err)
	}
}

func TestWriteAtomicFailureLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	os.MkdirAll(filepath.Join(target, "child"), 0o700) // a rename onto a full folder fails
	err := WriteAtomic(target, []byte("x"), WriteOptions{TempPattern: ".t-*"})
	var le *os.LinkError
	if !errors.As(err, &le) || le.Op != "rename" {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".t-*")); len(left) != 0 {
		t.Fatal("temp file left:", left)
	}
}
