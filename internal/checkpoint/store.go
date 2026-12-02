package checkpoint

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
)

// Options configures a Manager. TempDir "" is os.TempDir(). GitBin "" is "git". BaseEnv
// returns the child environment of the terminal tool. Log nil is slog.Default(). Now nil is
// time.Now.
type Options struct {
	Cfg                            config.CheckpointsConfig
	DataDir, Home, TempDir, GitBin string
	Protected                      []string
	BaseEnv                        func() []string
	Log                            *slog.Logger
	Now                            func() time.Time
}

// Meta is the metadata of one checkpoint in <data>/checkpoints/meta/<hash>.json. It is a file
// and not a commit, because After, LastTouch, and Files change after the commit. Skipped holds
// the paths that exist but that the snapshot did not store (see skipList). SkippedCapped is
// true when the list reached maxSkipped, so it is not complete.
type Meta struct {
	Hash, Project, SessionID, Label, Kind, After string
	At, LastTouch                                time.Time
	Files                                        int
	Skipped                                      []string `json:",omitempty"`
	SkippedCapped                                bool     `json:",omitempty"`
}

// skipList holds the paths of a project that exist but that a snapshot did not store, relative
// to the project and with "/": each file over max_file_size_mb, and each folder with a nested
// repository or a CACHEDIR.TAG marker, with a "/" at the end. A restore must not delete such a
// path, because the snapshot has no copy of it. Capped is true when the list reached
// maxSkipped; then each path counts as skipped.
type skipList struct {
	Paths  []string
	Capped bool
}

// maxSkipped is the length limit of a skipList, so the metadata file stays small. Tests lower
// it.
var maxSkipped = 1000

// add appends rel, or sets Capped when the list is full.
func (l *skipList) add(rel string) {
	if l.Capped {
		return
	}
	if len(l.Paths) >= maxSkipped {
		l.Capped = true
		return
	}
	l.Paths = append(l.Paths, rel)
}

// merge adds the paths of o that l does not hold yet.
func (l *skipList) merge(o skipList) {
	if o.Capped {
		l.Capped = true
	}
	for _, p := range o.Paths {
		if !slices.Contains(l.Paths, p) {
			l.add(p)
		}
	}
}

// has reports whether rel is a skipped file or a path in a skipped folder.
func (l skipList) has(rel string) bool {
	if l.Capped {
		return true
	}
	for _, p := range l.Paths {
		if rel == p || (strings.HasSuffix(p, "/") && strings.HasPrefix(rel, p)) {
			return true
		}
	}
	return false
}

// skips returns the skipList of the checkpoint x.
func (x Meta) skips() skipList { return skipList{Paths: x.Skipped, Capped: x.SkippedCapped} }

// setSkips stores l in x.
func (x *Meta) setSkips(l skipList) { x.Skipped, x.SkippedCapped = l.Paths, l.Capped }

const (
	kindTurn           = "turn"
	kindBeforeRollback = "before-rollback"
)

// Manager keeps the checkpoints of all projects in one shadow git store.
type Manager struct {
	o        Options
	storeDir string // <data>/checkpoints/store
	metaDir  string // <data>/checkpoints/meta
	rule     folderRule

	initMu   sync.Mutex
	initDone bool
	initErr  error

	mu    sync.Mutex             // guards locks
	locks map[string]*sync.Mutex // one mutex for each project

	turns   sync.Map      // turn id to *turn (turn.go)
	turnSeq atomic.Uint64 // the last turn number
	skip    sync.Map      // project to true after a take ran out of time
	logged  sync.Map      // project to true after the file-count skip was logged

	restoring atomic.Bool // true while a restore runs

	pruneMu sync.Mutex // serializes Prune
	lastAge time.Time  // the last prune by project age; pruneMu guards it
}

// errOff is the error of usable when checkpoints are off.
var errOff = errors.New("checkpoints: off")

// errTooManyFiles marks a project with more files than maxFiles after the excludes, or with
// more than visitFactor times maxFiles entries in all.
var errTooManyFiles = errors.New("checkpoints: the project has more than 50000 files")

// maxFiles is the file limit of a project, as in Hermes (manager.py _MAX_FILES). Tests lower it.
var maxFiles = 50000

// New returns a Manager. It does no I/O, so app.New stays fast.
func New(o Options) *Manager {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.GitBin == "" {
		o.GitBin = "git"
	}
	base := filepath.Join(o.DataDir, "checkpoints")
	return &Manager{
		o:        o,
		storeDir: filepath.Join(base, "store"),
		metaDir:  filepath.Join(base, "meta"),
		rule:     folderRule{Home: o.Home, DataDir: o.DataDir, TempDir: o.TempDir, Protected: o.Protected},
		locks:    map[string]*sync.Mutex{},
	}
}

// usable checks git and makes the store at the first call. It returns errOff when checkpoints
// are off and ErrGitMissing when git is missing or too old. It logs the git warning once. A
// cancel or a deadline of ctx during the check gives the ctx error, and the next call checks
// again.
func (m *Manager) usable(ctx context.Context) error {
	if !m.o.Cfg.Enabled {
		return errOff
	}
	m.initMu.Lock()
	defer m.initMu.Unlock()
	if m.initDone {
		return m.initErr
	}
	if err := CheckGit(ctx, m.o.GitBin); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, ErrGitMissing) {
			m.o.Log.Warn("checkpoints: git 2.32 or later is not installed, so checkpoints are off")
			m.initDone, m.initErr = true, ErrGitMissing
			return ErrGitMissing
		}
		return err
	}
	if err := m.initStore(ctx); err != nil {
		m.o.Log.Warn("checkpoints: cannot make the store", "err", err)
		return err
	}
	m.initDone = true
	return nil
}

// storeAttributes stops each filter, end-of-line change, and encoding of a project, so the
// bytes go into the store as they are.
const storeAttributes = "* -text -eol -filter -ident -working-tree-encoding\n"

// staleIndexAge is the age of an index-* temp folder that initStore removes. A git call of a
// take ends in 30 s and a git gc in 10 minutes, so an older folder is left from a crash.
const staleIndexAge = time.Hour

// initStore makes the folders and the bare repository of the store. It also removes the old
// index-* temp folders that a crash left, because StoreSize counts them.
func (m *Manager) initStore(ctx context.Context) error {
	for _, d := range []string{filepath.Dir(m.storeDir), m.metaDir, m.storeDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return fmt.Errorf("checkpoints: make %s: %w", d, err)
		}
		if err := os.Chmod(d, 0o700); err != nil {
			return fmt.Errorf("checkpoints: protect %s: %w", d, err)
		}
	}
	m.removeStaleIndexes()
	g := m.runner()
	if _, err := os.Stat(filepath.Join(m.storeDir, "HEAD")); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if _, err := g.run(ctx, "", "", nil, "init", "--bare", "--quiet"); err != nil {
			return err
		}
		for _, kv := range [][]string{
			{"user.name", "Tether Agent"}, {"user.email", "tether@localhost"},
			{"commit.gpgSign", "false"}, {"gc.auto", "0"},
		} {
			if _, err := g.run(ctx, "", "", nil, "config", kv[0], kv[1]); err != nil {
				return err
			}
		}
	}
	attrs := filepath.Join(m.storeDir, "info", "attributes")
	if b, err := os.ReadFile(attrs); err == nil && string(b) == storeAttributes {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(attrs), 0o700); err != nil {
		return err
	}
	return os.WriteFile(attrs, []byte(storeAttributes), 0o600)
}

// removeStaleIndexes removes each index-* folder next to the store that is older than
// staleIndexAge. A newer folder can belong to a git call of another process.
func (m *Manager) removeStaleIndexes() {
	dir := filepath.Dir(m.storeDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "index-") {
			continue
		}
		info, err := e.Info()
		if err != nil || time.Since(info.ModTime()) < staleIndexAge {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			m.o.Log.Warn("checkpoints: cannot remove an old index folder", "dir", e.Name(), "err", err)
		}
	}
}

// runner returns a gitRunner for the store with no budget.
func (m *Manager) runner() gitRunner {
	return gitRunner{Bin: m.o.GitBin, StoreDir: m.storeDir, BaseEnv: m.o.BaseEnv}
}

// lockProject locks the mutex of project and returns its unlock. The take, the "after"
// snapshot, the restore, and the prune of one project hold it.
func (m *Manager) lockProject(project string) (unlock func()) {
	m.mu.Lock()
	l := m.locks[project]
	if l == nil {
		l = &sync.Mutex{}
		m.locks[project] = l
	}
	m.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// refFor returns refs/tether/<the first 16 hex characters of the SHA-256 of project>.
func refFor(project string) string {
	sum := sha256.Sum256([]byte(project))
	return "refs/tether/" + hex.EncodeToString(sum[:])[:16]
}

// keepRef returns the ref that keeps the checkpoint hash from git gc.
func keepRef(hash string) string { return "refs/tether-keep/" + hash }

// afterRef returns the ref of the "after" snapshot of the checkpoint hash.
func afterRef(hash string) string { return "refs/tether-after/" + hash }

// head returns the newest checkpoint of project, or "" when the project has no ref.
func (m *Manager) head(ctx context.Context, project string) (string, error) {
	out, err := m.runner().run(ctx, "", "", nil, "for-each-ref", "--format=%(objectname)", refFor(project))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// moveRef moves ref from oldCommit to newCommit with one compare-and-swap, so two writers
// cannot lose a checkpoint. oldCommit "" means that ref must not exist yet. newCommit ""
// deletes ref; then oldCommit "" deletes it with no check.
func (m *Manager) moveRef(ctx context.Context, ref, newCommit, oldCommit string) error {
	args := []string{"update-ref"}
	if newCommit == "" {
		args = append(args, "-d", ref)
		if oldCommit != "" {
			args = append(args, oldCommit)
		}
	} else {
		if oldCommit == "" {
			oldCommit = strings.Repeat("0", len(newCommit))
		}
		args = append(args, ref, newCommit, oldCommit)
	}
	_, err := m.runner().run(ctx, "", "", nil, args...)
	return err
}

// excludeDirs are the folder names that a checkpoint skips: the Hermes list
// (agent/checkpoints/manager.py DEFAULT_EXCLUDES).
var excludeDirs = []string{"node_modules", "dist", "build", "target", "out", ".next", ".nuxt",
	"__pycache__", ".cache", ".pytest_cache", ".mypy_cache", ".ruff_cache", "coverage", ".venv",
	"venv", "env", ".git", ".hg", ".svn", ".worktrees", "chrome_cdp_profile", "agent-browser-chrome-*"}

// excludeFiles are the name patterns that a checkpoint skips: the Hermes list, and the key,
// credential, database, and state files that Tether adds.
var excludeFiles = []string{"*.pyc", "*.pyo", ".coverage", "*.so", "*.dylib", "*.dll", "*.o", "*.a",
	"*.jar", "*.class", "*.exe", "*.obj", "*.mp4", "*.mov", "*.mkv", "*.webm", "*.zip", "*.tar",
	"*.tar.gz", "*.tgz", "*.7z", "*.rar", "*.iso", ".env*", ".DS_Store", "Thumbs.db", "*.log",
	"*.pem", "*.key", "*.p12", "*.db", "id_rsa*", "id_dsa*", "id_ecdsa*", "id_ed25519*", ".netrc", ".npmrc", ".git-credentials", "*.tfstate"}

// matchAny reports whether name matches one of the patterns.
func matchAny(name string, patterns []string) bool {
	for _, p := range patterns {
		if ok, _ := path.Match(p, name); ok {
			return true
		}
	}
	return false
}

// walkCheckEvery is the count of visited entries between two checks of the ctx in listFiles.
const walkCheckEvery = 256

// visitFactor times maxFiles is the limit of the entries that listFiles visits, the excluded
// entries too, so a large tree of excluded files cannot make the walk endless.
const visitFactor = 10

// skipMarkers are the names that make a folder a nested repository or a cache folder. A
// snapshot does not store such a folder.
var skipMarkers = []string{".git", "CACHEDIR.TAG"}

// hasSkipMarker reports whether the folder dir holds one of skipMarkers.
func hasSkipMarker(dir string) bool {
	for _, marker := range skipMarkers {
		if _, err := os.Lstat(filepath.Join(dir, marker)); err == nil {
			return true
		}
	}
	return false
}

// listFiles returns the paths, relative to project and with "/", that a snapshot stores, and
// the skipList of the paths that exist but that it does not store. It returns errTooManyFiles
// when more than maxFiles paths remain, or when the walk visits more than visitFactor times
// maxFiles entries. A cancel or a deadline of ctx stops the walk with an error that wraps the
// ctx error.
func (m *Manager) listFiles(ctx context.Context, project string) ([]string, skipList, error) {
	limit := int64(m.o.Cfg.MaxFileSizeMB) << 20
	var files []string
	var skipped skipList
	visited := 0
	err := filepath.WalkDir(project, func(p string, d fs.DirEntry, err error) error {
		if p == project {
			return err
		}
		visited++
		if visited%walkCheckEvery == 1 {
			if cerr := ctx.Err(); cerr != nil {
				return fmt.Errorf("checkpoints: the file list of %s stopped: %w", project, cerr)
			}
		}
		if visited > visitFactor*maxFiles {
			return errTooManyFiles
		}
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		name := d.Name()
		rel := func() string {
			r, err := filepath.Rel(project, p)
			if err != nil {
				return ""
			}
			return filepath.ToSlash(r)
		}
		switch {
		case d.IsDir():
			if matchAny(name, excludeDirs) || matchAny(name, excludeFiles) {
				return fs.SkipDir
			}
			if hasSkipMarker(p) {
				if r := rel(); r != "" {
					skipped.add(r + "/")
				}
				return fs.SkipDir
			}
			return nil
		case d.Type()&fs.ModeSymlink != 0:
			if matchAny(name, excludeFiles) {
				return nil
			}
		case d.Type().IsRegular():
			if matchAny(name, excludeFiles) {
				return nil
			}
			if limit > 0 {
				info, err := d.Info()
				if err != nil {
					return nil
				}
				if info.Size() > limit {
					if r := rel(); r != "" {
						skipped.add(r)
					}
					return nil
				}
			}
		default:
			return nil
		}
		r := rel()
		if r == "" {
			return nil
		}
		files = append(files, r)
		if len(files) > maxFiles {
			return errTooManyFiles
		}
		return nil
	})
	if err != nil {
		return nil, skipList{}, err
	}
	return files, skipped, nil
}

// addFiles stages the listed files of project in a new index and returns the tree hash.
func (m *Manager) addFiles(ctx context.Context, g gitRunner, project string, files []string) (string, error) {
	index, done, err := g.newIndex()
	if err != nil {
		return "", err
	}
	defer done()
	if len(files) > 0 {
		var in []byte
		for _, f := range files {
			in = append(in, f...)
			in = append(in, 0)
		}
		if _, err := g.run(ctx, project, index, in, "add", "-f", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
			return "", err
		}
	}
	out, err := g.run(ctx, project, index, nil, "write-tree")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// snapshot stores the files of project in a new commit with no parent and returns its hash.
// It moves no ref.
func (m *Manager) snapshot(ctx context.Context, g gitRunner, project string) (commit string, err error) {
	commit, _, err = m.snapshotSkips(ctx, g, project)
	return commit, err
}

// snapshotSkips is snapshot that also returns the skipList of the snapshot.
func (m *Manager) snapshotSkips(ctx context.Context, g gitRunner, project string) (commit string, skipped skipList, err error) {
	files, skipped, err := m.listFiles(ctx, project)
	if err != nil {
		return "", skipList{}, err
	}
	tree, err := m.addFiles(ctx, g, project, files)
	if err != nil {
		// A parallel tool call can remove a file between the list and the add.
		if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
			return "", skipList{}, err
		}
		if files, skipped, err = m.listFiles(ctx, project); err != nil {
			return "", skipList{}, err
		}
		if tree, err = m.addFiles(ctx, g, project, files); err != nil {
			return "", skipList{}, err
		}
	}
	msg := "Tether Agent snapshot\n\nProject: " + project + "\nTaken-At: " + time.Now().UTC().Format(time.RFC3339Nano)
	out, err := g.run(ctx, "", "", nil, "commit-tree", tree, "--no-gpg-sign", "-m", msg)
	if err != nil {
		return "", skipList{}, err
	}
	return strings.TrimSpace(string(out)), skipped, nil
}

// diffNames returns the paths that differ between the commits from and to.
func (m *Manager) diffNames(ctx context.Context, g gitRunner, from, to string) ([]string, error) {
	out, err := g.run(ctx, "", "", nil, "diff-tree", "-r", "--no-renames", "--name-only", "-z", from, to)
	if err != nil {
		return nil, err
	}
	var names []string
	for n := range strings.SplitSeq(string(out), "\x00") {
		if n != "" {
			names = append(names, n)
		}
	}
	return names, nil
}

// metaHashRE matches a full commit hash, SHA-1 or SHA-256. A metadata file name must match
// it, so no hash can name a path outside the metadata folder.
var metaHashRE = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// writeMeta writes the metadata file of x.Hash (0600, folder 0700) with a rename, so a reader
// never sees half a file.
func (m *Manager) writeMeta(x Meta) error {
	if !metaHashRE.MatchString(x.Hash) {
		return fmt.Errorf("checkpoints: %q is not a commit hash", x.Hash)
	}
	if err := os.MkdirAll(m.metaDir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(x, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(m.metaDir, ".tmp-")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, 0o600)
	}
	if err == nil {
		err = os.Rename(tmp, filepath.Join(m.metaDir, x.Hash+".json"))
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

// readMeta reads the metadata of the full commit hash. A missing file or a bad hash gives an
// error that wraps fs.ErrNotExist.
func (m *Manager) readMeta(hash string) (Meta, error) {
	if !metaHashRE.MatchString(hash) {
		return Meta{}, fmt.Errorf("checkpoints: no metadata for %q: %w", hash, fs.ErrNotExist)
	}
	b, err := os.ReadFile(filepath.Join(m.metaDir, hash+".json"))
	if err != nil {
		return Meta{}, err
	}
	var x Meta
	if err := json.Unmarshal(b, &x); err != nil {
		return Meta{}, err
	}
	return x, nil
}

// allMeta returns the metadata of all checkpoints, oldest first (by At, then by Hash). It
// skips a file that does not decode and logs it. A missing folder gives nil.
func (m *Manager) allMeta() ([]Meta, error) {
	entries, err := os.ReadDir(m.metaDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var all []Meta
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || strings.HasPrefix(name, ".tmp-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		x, err := m.readMeta(strings.TrimSuffix(name, ".json"))
		if err != nil {
			m.o.Log.Warn("checkpoints: cannot read the metadata", "file", name, "err", err)
			continue
		}
		all = append(all, x)
	}
	slices.SortFunc(all, func(a, b Meta) int {
		if c := a.At.Compare(b.At); c != 0 {
			return c
		}
		return strings.Compare(a.Hash, b.Hash)
	})
	return all, nil
}

// removeCheckpoint deletes the keep ref, the "after" ref, and the metadata file of x. When x
// is the newest checkpoint of its project, it also deletes the project ref.
func (m *Manager) removeCheckpoint(ctx context.Context, x Meta) error {
	var errs []error
	h, err := m.head(ctx, x.Project)
	if err != nil {
		errs = append(errs, err)
	} else if h == x.Hash {
		errs = append(errs, m.moveRef(ctx, refFor(x.Project), "", x.Hash))
	}
	errs = append(errs, m.moveRef(ctx, keepRef(x.Hash), "", ""))
	if x.After != "" {
		errs = append(errs, m.moveRef(ctx, afterRef(x.Hash), "", ""))
	}
	if metaHashRE.MatchString(x.Hash) {
		if err := os.Remove(filepath.Join(m.metaDir, x.Hash+".json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// trimProject keeps the newest MaxSnapshots checkpoints of project and removes the others.
func (m *Manager) trimProject(ctx context.Context, project string) error {
	all, err := m.allMeta()
	if err != nil {
		return err
	}
	var mine []Meta
	for _, x := range all {
		if x.Project == project {
			mine = append(mine, x)
		}
	}
	var errs []error
	for len(mine) > m.o.Cfg.MaxSnapshots {
		errs = append(errs, m.removeCheckpoint(ctx, mine[0]))
		mine = mine[1:]
	}
	return errors.Join(errs...)
}
