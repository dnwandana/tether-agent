package fsutil

import (
	"os"
	"path/filepath"
)

// WriteOptions sets how WriteAtomic writes a file.
type WriteOptions struct {
	// Mode is the mode of the new file. Mode 0 makes no chmod, so the file
	// keeps the 0600 of os.CreateTemp.
	Mode os.FileMode
	// KeepMode gives the new file the mode of the file that it replaces, when
	// that file exists.
	KeepMode bool
	// MkdirMode makes the parent folders with this mode. 0 makes no folder.
	MkdirMode os.FileMode
	// TempPattern is the pattern of the temp file name. Empty means
	// ".<base>.tmp-*".
	TempPattern string
	// Sync flushes the temp file to disk before the rename.
	Sync bool
}

// WriteAtomic writes data to a temp file in the folder of path and renames the
// temp file to path. A failed write leaves no temp file. It returns the raw
// error of the os call that failed, with no wrap, so that callers keep their
// own error texts.
func WriteAtomic(path string, data []byte, o WriteOptions) error {
	dir := filepath.Dir(path)
	if o.MkdirMode != 0 {
		if err := os.MkdirAll(dir, o.MkdirMode); err != nil {
			return err
		}
	}
	mode := o.Mode
	if o.KeepMode {
		if st, err := os.Stat(path); err == nil {
			mode = st.Mode().Perm()
		}
	}
	pattern := o.TempPattern
	if pattern == "" {
		pattern = "." + filepath.Base(path) + ".tmp-*"
	}
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return err
	}
	tmp := f.Name()
	fail := func(err error) error {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if _, err := f.Write(data); err != nil {
		return fail(err)
	}
	if mode != 0 {
		if err := f.Chmod(mode); err != nil {
			return fail(err)
		}
	}
	if o.Sync {
		if err := f.Sync(); err != nil {
			return fail(err)
		}
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
