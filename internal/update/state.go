package update

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
)

// The files in <data>/update/ connect tether update, the systemd guard of the unit, and the
// gateway. tether update writes probation.json. The ExecStartPre lines of the unit count the
// starts in probation.count. At the 4th start they rename probation.json to probation.swap,
// put the old binary back, and rename probation.swap to rolled-back.json. When the swap of
// the binary fails, they rename probation.swap back to probation.json. The gateway ends the
// probation, and it moves the version of rolled-back.json to skipped.json. tether update
// never reads state.db, so these are files.

const (
	probationFile  = "probation.json"
	countFile      = "probation.count"
	swapFile       = "probation.swap"
	rolledBackFile = "rolled-back.json"
	skippedFile    = "skipped.json"
)

// versionRe is a release version: an optional v, 3 numbers, and an optional -rc.N.
var versionRe = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?$`)

// Probation is an open update. From is the version before the update, To is the new
// version, and At is the time of the update in Unix ms.
type Probation struct {
	From string `json:"from"`
	To   string `json:"to"`
	At   int64  `json:"at"`
}

// StateDir returns the folder of the update state files.
func StateDir(dataDir string) string { return filepath.Join(dataDir, "update") }

// ValidVersion reports whether v is a release version string.
func ValidVersion(v string) bool { return versionRe.MatchString(v) }

// writeState writes data to a file of the update folder through a temp file and a rename.
func writeState(dataDir, name string, data []byte) error {
	dir := StateDir(dataDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("update: make %s: %w", dir, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("update: chmod %s: %w", dir, err)
	}
	path := filepath.Join(dir, name)
	tmp, err := os.CreateTemp(dir, name+".*.tmp")
	if err != nil {
		return fmt.Errorf("update: write %s: %w", path, err)
	}
	tmpName := tmp.Name()
	fail := func(err error) error {
		tmp.Close()
		os.Remove(tmpName)
		return fmt.Errorf("update: write %s: %w", path, err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		return fail(err)
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("update: write %s: %w", path, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("update: write %s: %w", path, err)
	}
	return nil
}

// removeState removes a file of the update folder. A missing file is no error.
func removeState(dataDir, name string) error {
	path := filepath.Join(StateDir(dataDir), name)
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("update: remove %s: %w", path, err)
	}
	return nil
}

// readState reads a file of the update folder. A missing file gives nil data and no error.
func readState(dataDir, name string) ([]byte, error) {
	path := filepath.Join(StateDir(dataDir), name)
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("update: read %s: %w", path, err)
	}
	return b, nil
}

// WriteProbation writes probation.json and removes probation.count, so a new update gets
// fresh starts. It also removes probation.swap, so an old marker cannot swap the new release.
func WriteProbation(dataDir string, p Probation) error {
	b, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("update: encode %s: %w", probationFile, err)
	}
	if err := writeState(dataDir, probationFile, b); err != nil {
		return err
	}
	return errors.Join(removeState(dataDir, countFile), removeState(dataDir, swapFile))
}

// removeProbation removes both probation files.
func removeProbation(dataDir string) error {
	err := removeState(dataDir, probationFile)
	return errors.Join(err, removeState(dataDir, countFile))
}

// EndProbation removes the probation files when the open probation is for version.
// A file that does not parse is removed too, so the guard does not roll back a good release.
// It always removes probation.swap. The guard lines of a start remove the marker before the
// gateway starts, so a marker that remains is old: for example, the guard of an older unit
// failed to swap the binary. At a later start, it would swap a good release back.
func EndProbation(dataDir, version string) (ended bool, err error) {
	swapErr := removeState(dataDir, swapFile)
	ended, err = endProbation(dataDir, version)
	return ended, errors.Join(err, swapErr)
}

// endProbation is EndProbation without the removal of probation.swap.
func endProbation(dataDir, version string) (ended bool, err error) {
	b, err := readState(dataDir, probationFile)
	if err != nil {
		return false, err
	}
	if b == nil {
		return false, nil
	}
	var p Probation
	path := filepath.Join(StateDir(dataDir), probationFile)
	if err := json.Unmarshal(b, &p); err != nil {
		return false, errors.Join(fmt.Errorf("update: parse %s: %w", path, err), removeProbation(dataDir))
	}
	if !ValidVersion(p.To) {
		return false, errors.Join(fmt.Errorf("update: %s has a bad version %q", path, p.To), removeProbation(dataDir))
	}
	if c, err := Compare(p.To, version); err != nil || c != 0 {
		return false, nil
	}
	if err := removeProbation(dataDir); err != nil {
		return false, err
	}
	return true, nil
}

// TakeRolledBack reads and removes rolled-back.json. ok is false for a missing file, a file
// that does not parse, or a bad version.
func TakeRolledBack(dataDir string) (p Probation, ok bool, err error) {
	b, err := readState(dataDir, rolledBackFile)
	if err != nil || b == nil {
		return Probation{}, false, err
	}
	rmErr := removeState(dataDir, rolledBackFile)
	path := filepath.Join(StateDir(dataDir), rolledBackFile)
	if err := json.Unmarshal(b, &p); err != nil {
		return Probation{}, false, errors.Join(fmt.Errorf("update: parse %s: %w", path, err), rmErr)
	}
	if !ValidVersion(p.From) || !ValidVersion(p.To) {
		return Probation{}, false, rmErr
	}
	return p, true, rmErr
}

// ReadSkipped returns the versions that tether update skips. A missing file gives nil.
func ReadSkipped(dataDir string) ([]string, error) {
	b, err := readState(dataDir, skippedFile)
	if err != nil || b == nil {
		return nil, err
	}
	var list []string
	if err := json.Unmarshal(b, &list); err != nil {
		path := filepath.Join(StateDir(dataDir), skippedFile)
		return nil, fmt.Errorf("update: parse %s: %w", path, err)
	}
	return list, nil
}

// writeSkipped writes the list, or removes the file for an empty list.
func writeSkipped(dataDir string, list []string) error {
	if len(list) == 0 {
		return removeState(dataDir, skippedFile)
	}
	b, err := json.Marshal(list)
	if err != nil {
		return fmt.Errorf("update: encode %s: %w", skippedFile, err)
	}
	return writeState(dataDir, skippedFile, b)
}

// AddSkipped adds a version to the skip list. A version that matches a listed one is not added again.
func AddSkipped(dataDir, version string) error {
	if !ValidVersion(version) {
		return fmt.Errorf("update: %q is not a release version", version)
	}
	list, err := ReadSkipped(dataDir)
	if err != nil {
		return err
	}
	for _, v := range list {
		if c, err := Compare(v, version); err == nil && c == 0 {
			return nil
		}
	}
	return writeSkipped(dataDir, append(list, version))
}

// RemoveSkipped removes each listed version that matches version.
func RemoveSkipped(dataDir, version string) error {
	list, err := ReadSkipped(dataDir)
	if err != nil || list == nil {
		return err
	}
	var keep []string
	for _, v := range list {
		if c, err := Compare(v, version); err == nil && c == 0 {
			continue
		}
		keep = append(keep, v)
	}
	if len(keep) == len(list) {
		return nil
	}
	return writeSkipped(dataDir, keep)
}
