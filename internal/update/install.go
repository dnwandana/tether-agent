package update

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// candidatePattern names the temp files next to the binary. The same prefix in
// CheckWritable and Install lets a user find and remove a file that stays after a crash.
const candidatePattern = ".tether-update-*"

// ErrNoPrev is the error of Rollback when no previous binary exists.
var ErrNoPrev = errors.New("update: no previous binary")

// linkFile makes a hard link. Tests replace it to make the link fail.
var linkFile = os.Link

// PrevPath returns the path of the previous binary that Install keeps.
func PrevPath(binPath string) string { return binPath + ".prev" }

// keepFile makes dst a hard link of src. When the link fails, for example on a file system
// with no hard links, it copies src to dst with the mode of src. A failed copy leaves no dst.
func keepFile(src, dst string) error {
	if err := os.Remove(dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := linkFile(src, dst); err == nil {
		return nil
	}
	st, err := os.Stat(src)
	if err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(dst)
		return err
	}
	if err := os.Chmod(dst, st.Mode().Perm()); err != nil {
		os.Remove(dst)
		return err
	}
	return nil
}

// ExecutablePath returns the real file of the running binary. A symlink to the binary
// stays, and only its target changes.
func ExecutablePath() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("cannot find the path of the tether binary: %w", err)
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", fmt.Errorf("cannot resolve the path %s: %w", p, err)
	}
	return real, nil
}

// CheckWritable creates and removes one temp file in the folder of binPath. The updater
// calls it before the download, so a user with no write permission does not wait.
func CheckWritable(binPath string) error {
	dir := filepath.Dir(binPath)
	f, err := os.CreateTemp(dir, candidatePattern)
	if err != nil {
		return writeError(dir, err)
	}
	name := f.Name()
	closeErr := f.Close()
	removeErr := os.Remove(name)
	if closeErr != nil {
		return writeError(dir, closeErr)
	}
	if removeErr != nil {
		return writeError(dir, removeErr)
	}
	return nil
}

// Install writes data to a temp file next to binPath, runs check on it, keeps the old
// binary as <bin>.prev, and renames the temp file over binPath. The temp file is in the
// same folder, so the rename is atomic. On each failure, the old binary stays and the temp
// file is removed.
func Install(binPath string, data []byte, check func(candidate string) error) error {
	dir := filepath.Dir(binPath)
	f, err := os.CreateTemp(dir, candidatePattern)
	if err != nil {
		return writeError(dir, err)
	}
	candidate := f.Name()
	done := false
	defer func() {
		if !done {
			os.Remove(candidate)
		}
	}()

	if _, err := f.Write(data); err != nil {
		f.Close()
		return writeError(dir, err)
	}
	if err := f.Close(); err != nil {
		return writeError(dir, err)
	}
	if err := os.Chmod(candidate, 0o755); err != nil {
		return writeError(dir, err)
	}
	if err := check(candidate); err != nil {
		return fmt.Errorf("new binary failed its check: %w", err)
	}
	// Keep the running binary as <bin>.prev for a rollback. A hard link leaves <bin> in
	// place, so <bin> exists at each step. A first install has no old binary to keep.
	if _, err := os.Stat(binPath); err == nil {
		if err := keepFile(binPath, PrevPath(binPath)); err != nil {
			return writeError(dir, err)
		}
	}
	if err := os.Rename(candidate, binPath); err != nil {
		return writeError(dir, err)
	}
	done = true
	return nil
}

// Rollback puts <bin>.prev back as <bin> and keeps the replaced binary as <bin>.failed. It
// returns ErrNoPrev when no <bin>.prev exists. <bin>.failed is a hard link or a copy, and
// the last step is one rename, so <bin> exists at each step.
func Rollback(binPath string) error {
	dir := filepath.Dir(binPath)
	if _, err := os.Stat(PrevPath(binPath)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNoPrev
		}
		return writeError(dir, err)
	}
	if _, err := os.Stat(binPath); err == nil {
		if err := keepFile(binPath, binPath+".failed"); err != nil {
			return writeError(dir, err)
		}
	}
	if err := os.Rename(PrevPath(binPath), binPath); err != nil {
		return writeError(dir, err)
	}
	return nil
}

// writeError gives the sudo hint for a permission error and keeps the cause for others.
func writeError(dir string, err error) error {
	if errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("cannot write to %s: permission denied; run: sudo tether update", dir)
	}
	return fmt.Errorf("cannot write to %s: %w", dir, err)
}
