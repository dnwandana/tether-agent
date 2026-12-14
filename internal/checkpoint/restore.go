package checkpoint

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/dnwandana/tether-agent/internal/security"
)

// RestoreResult is the result of one restore. Restored and Refused hold paths relative to
// Project. Undo is the hash of the "before rollback" point, or "" when nothing changed.
type RestoreResult struct {
	Project           string
	Restored, Refused []string
	Undo              string
}

// ErrRestoreBusy marks a restore that starts while another restore runs.
var ErrRestoreBusy = errors.New("checkpoints: a restore runs")

// safePath reports whether the restore can write the path rel of the real project folder: its
// real folder stays in the project, it is not a protected path, and no folder between the
// project and the file holds a .git entry (a nested repository).
func (m *Manager) safePath(project, rel string) bool {
	abs := filepath.Join(project, filepath.FromSlash(rel))
	if abs == project || !within(abs, project) {
		return false
	}
	dir := filepath.Dir(abs)
	for {
		if _, err := os.Lstat(dir); err == nil {
			break
		}
		up := filepath.Dir(dir)
		if up == dir {
			return false
		}
		dir = up
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil || !within(real, project) {
		return false
	}
	if security.CheckWritable(abs, m.o.Protected, false) != nil {
		return false
	}
	for d := filepath.Dir(abs); d != project && within(d, project); d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return false
		}
	}
	return true
}

// skippedNow reports whether a snapshot of project leaves out the path rel now: a file over
// max_file_size_mb, or a path in a folder with a nested repository or a CACHEDIR.TAG marker.
// The "before rollback" point cannot store such a path, so Undo could not bring it back.
func (m *Manager) skippedNow(project, rel string) bool {
	abs := filepath.Join(project, filepath.FromSlash(rel))
	if limit := int64(m.o.Cfg.MaxFileSizeMB) << 20; limit > 0 {
		if st, err := os.Lstat(abs); err == nil && st.Mode().IsRegular() && st.Size() > limit {
			return true
		}
	}
	for d := filepath.Dir(abs); d != project && within(d, project); d = filepath.Dir(d) {
		if hasSkipMarker(d) {
			return true
		}
	}
	return false
}

// removeGone removes the file rel of a restore through the root of the project. The root
// refuses a path that leaves the project, also through a symlink that a parent folder became
// after the check of safePath. A file that is already gone is no error.
func removeGone(root *os.Root, rel string) error {
	if err := root.Remove(filepath.FromSlash(rel)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Restore puts the files of the checkpoint hash back: the safe set of Preview, or each
// changed file when all is true. It first takes a "before rollback" point of the project,
// with no prune, so Undo can reverse it. A failed step leaves the files of the steps before
// it, and the error names the step. Refused holds each file that the restore does not touch:
// a path that safePath refuses, a path that the point cannot store, and a path that the
// checkpoint does not hold because its snapshot skipped it. When no file is left, Restore
// takes no point. Each remove of a file that the checkpoint does not hold goes through an
// os.Root of the project.
func (m *Manager) Restore(ctx context.Context, hash string, all bool) (RestoreResult, error) {
	if !m.restoring.CompareAndSwap(false, true) {
		return RestoreResult{}, ErrRestoreBusy
	}
	defer m.restoring.Store(false)
	p, err := m.Preview(ctx, hash)
	if err != nil {
		return RestoreResult{}, err
	}
	unlock := m.lockProject(p.Project)
	defer unlock()
	chosen := slices.Clone(p.Restore)
	if all {
		chosen = append(chosen, p.Keep...)
	}
	slices.Sort(chosen)
	if len(chosen) == 0 {
		return RestoreResult{Project: p.Project}, nil
	}
	x, err := m.readMeta(p.Hash)
	if err != nil {
		return RestoreResult{}, err
	}
	skips := x.skips()
	g := m.runner()
	out, err := g.run(ctx, p.Project, "", nil, "ls-tree", "-r", "-z", "--name-only", p.Hash)
	if err != nil {
		return RestoreResult{}, fmt.Errorf("checkpoints: the restore of %s failed: %w", p.Project, err)
	}
	inTree := map[string]bool{}
	for f := range bytes.SplitSeq(out, []byte{0}) {
		if len(f) > 0 {
			inTree[string(f)] = true
		}
	}
	var back, gone, refused []string
	for _, c := range chosen {
		switch {
		case !m.safePath(p.Project, c), m.skippedNow(p.Project, c):
			refused = append(refused, c)
		case inTree[c]:
			back = append(back, c)
		case skips.has(c):
			// The checkpoint did not store the path, so the path can have existed before.
			refused = append(refused, c)
		default:
			gone = append(gone, c)
		}
	}
	if len(back)+len(gone) == 0 {
		return RestoreResult{Project: p.Project, Refused: refused}, nil
	}
	// The root opens before the "before rollback" point, so a failed open writes nothing.
	root, err := os.OpenRoot(p.Project)
	if err != nil {
		return RestoreResult{}, fmt.Errorf("checkpoints: the restore of %s failed: %w", p.Project, err)
	}
	defer root.Close()
	point, pointSkips, err := m.snapshotSkips(ctx, g, p.Project)
	if err != nil {
		return RestoreResult{}, fmt.Errorf("checkpoints: the point before the restore of %s failed: %w", p.Project, err)
	}
	head, err := m.head(ctx, p.Project)
	if err != nil {
		return RestoreResult{}, err
	}
	if err := m.moveRef(ctx, refFor(p.Project), point, head); err != nil {
		return RestoreResult{}, err
	}
	if err := m.moveRef(ctx, keepRef(point), point, ""); err != nil {
		return RestoreResult{}, err
	}
	now := m.o.Now()
	px := Meta{Hash: point, Project: p.Project, SessionID: p.SessionID, Label: "before rollback",
		Kind: kindBeforeRollback, At: now, LastTouch: now, Files: len(back) + len(gone)}
	px.setSkips(pointSkips)
	if err := m.writeMeta(px); err != nil {
		return RestoreResult{}, err
	}
	res := RestoreResult{Project: p.Project, Refused: refused, Undo: point}
	failed := func(err error) (RestoreResult, error) {
		slices.Sort(res.Restored)
		return res, fmt.Errorf("checkpoints: the restore of %s failed: %w", p.Project, err)
	}
	if len(back) > 0 {
		var in bytes.Buffer
		for _, f := range back {
			in.WriteString(f)
			in.WriteByte(0)
		}
		if _, err := g.run(ctx, p.Project, "", in.Bytes(), "checkout", p.Hash,
			"--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
			return failed(err)
		}
		res.Restored = append(res.Restored, back...)
	}
	for _, f := range gone {
		if err := removeGone(root, f); err != nil {
			return failed(err)
		}
		res.Restored = append(res.Restored, f)
	}
	slices.Sort(res.Restored)
	return res, nil
}
