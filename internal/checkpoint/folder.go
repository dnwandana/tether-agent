package checkpoint

import (
	"os"
	"path/filepath"
	"strings"
)

// projectMarkers are the names that mark the root of a project, as in Hermes
// (agent/checkpoints/manager.py get_working_dir_for_path).
var projectMarkers = []string{".git", "go.mod", "package.json", "pyproject.toml", "Cargo.toml",
	"Makefile", "pom.xml", ".hg", "Gemfile"}

// folderRule finds the project folder of a target and refuses the folders that a checkpoint
// must never cover. TempDir "" is os.TempDir(). A Protected entry that ends in "/" is a folder.
type folderRule struct {
	Home, DataDir, TempDir string
	Protected              []string
}

// project returns the real path of the project folder for the start folder, and false when
// the rule refuses it. hasRef reports a folder that has a checkpoint ref; nil means none.
func (r folderRule) project(start string, hasRef func(dir string) bool) (dir string, ok bool) {
	base, found := realDir(start)
	if !found {
		return "", false
	}
	if hasRef != nil {
		for d := base; ; d = filepath.Dir(d) {
			if hasRef(d) && r.allowed(d) {
				return d, true
			}
			if d == "/" || filepath.Dir(d) == d {
				break
			}
		}
	}
	pick := base
	home := realOr(r.Home)
	for d := base; d != "/" && filepath.Dir(d) != d; d = filepath.Dir(d) {
		if home != "" && within(home, d) {
			break
		}
		if hasMarker(d) {
			pick = d
			break
		}
	}
	if !r.allowed(pick) {
		return "", false
	}
	return pick, true
}

// hasMarker reports whether the folder d holds a project marker.
func hasMarker(d string) bool {
	for _, m := range projectMarkers {
		if _, err := os.Lstat(filepath.Join(d, m)); err == nil {
			return true
		}
	}
	return false
}

// allowed reports whether a checkpoint can cover the real folder dir.
func (r folderRule) allowed(dir string) bool {
	if dir == "/" {
		return false
	}
	if home := realOr(r.Home); home != "" && within(home, dir) {
		return false
	}
	if data := realOr(r.DataDir); data != "" && (within(dir, data) || within(data, dir)) {
		return false
	}
	tmp := r.TempDir
	if tmp == "" {
		tmp = os.TempDir()
	}
	if t := realOr(tmp); t != "" && within(dir, t) {
		return false
	}
	for _, p := range r.Protected {
		if p == "" {
			continue
		}
		b := realOr(strings.TrimSuffix(p, "/"))
		if b != "" && (within(dir, b) || within(b, dir)) {
			return false
		}
	}
	return true
}

// within reports whether path is base or a path in base. Both are clean absolute paths.
func within(path, base string) bool {
	if base == "/" {
		return true
	}
	return path == base || strings.HasPrefix(path, base+"/")
}

// realDir returns the real path of the nearest existing folder at or above p.
func realDir(p string) (string, bool) {
	p, err := filepath.Abs(p)
	if err != nil {
		return "", false
	}
	for {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			if st, err := os.Stat(real); err == nil && st.IsDir() {
				return real, true
			}
		}
		parent := filepath.Dir(p)
		if parent == p {
			return "", false
		}
		p = parent
	}
}

// realOr returns the real path of p, or the clean p when p does not exist. "" stays "".
func realOr(p string) string {
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return filepath.Clean(p)
}
