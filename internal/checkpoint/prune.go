package checkpoint

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"time"
)

// gcExpire is the --prune value of git gc. Objects of a take that runs at the same time are
// newer than one hour, so gc keeps them (Hermes agent/checkpoints/maintenance.py). Tests set
// it to "now".
var gcExpire = "1.hour.ago"

// sizeMinAge is the youngest checkpoint that the size prune removes. gc keeps the objects of
// a younger checkpoint, so its removal would free no space.
const sizeMinAge = time.Hour

// pruneBudget is the time limit of one git gc.
const pruneBudget = 10 * time.Minute

// StoreSize returns the bytes of the regular files in <dataDir>/checkpoints. A missing folder
// gives 0.
func StoreSize(dataDir string) (int64, error) {
	root := filepath.Join(dataDir, "checkpoints")
	var total int64
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		total += info.Size()
		return nil
	})
	if err != nil {
		return total, err
	}
	return total, nil
}

// Prune runs in the tick of the gateway. It keeps the newest MaxSnapshots checkpoints of each
// project, removes the projects with no checkpoint for RetentionDays (at most once a day), and
// removes the oldest checkpoints while the store is over MaxTotalSizeMB. It runs git gc after
// a removal. The size prune stops when a removal frees no space, because each git gc writes a
// new pack, and gc keeps the objects of a new pack for gcExpire. Without the stop, the loop
// could remove each checkpoint that is older than sizeMinAge.
func (m *Manager) Prune(ctx context.Context) error {
	if !m.o.Cfg.Enabled {
		return nil
	}
	m.pruneMu.Lock()
	defer m.pruneMu.Unlock()
	if err := m.usable(ctx); err != nil {
		if errors.Is(err, ErrGitMissing) {
			return nil
		}
		return err
	}
	var errs []error
	note := func(msg string, err error) {
		if err != nil {
			m.o.Log.Warn(msg, "err", err)
			errs = append(errs, err)
		}
	}
	count := func() int {
		all, err := m.allMeta()
		note("checkpoints: cannot read the metadata", err)
		return len(all)
	}
	removed := 0

	// By count.
	before := count()
	all, err := m.allMeta()
	note("checkpoints: cannot read the metadata", err)
	for _, project := range projectsOf(all) {
		unlock := m.lockProject(project)
		note("checkpoints: cannot trim a project", m.trimProject(ctx, project))
		unlock()
	}
	removed += before - count()

	// By project age, at most once in 24 hours.
	now := m.o.Now()
	if m.lastAge.IsZero() || now.Sub(m.lastAge) >= 24*time.Hour {
		m.lastAge = now
		all, err := m.allMeta()
		note("checkpoints: cannot read the metadata", err)
		newest := map[string]time.Time{}
		for _, x := range all {
			if x.At.After(newest[x.Project]) {
				newest[x.Project] = x.At
			}
		}
		limit := time.Duration(m.o.Cfg.RetentionDays) * 24 * time.Hour
		for _, x := range all {
			if now.Sub(newest[x.Project]) <= limit {
				continue
			}
			unlock := m.lockProject(x.Project)
			err := m.removeCheckpoint(ctx, x)
			unlock()
			note("checkpoints: cannot remove an old checkpoint", err)
			if err == nil {
				removed++
			}
		}
	}
	if removed > 0 {
		note("checkpoints: git gc failed", m.gc(ctx))
	}

	// By size.
	limit := int64(m.o.Cfg.MaxTotalSizeMB) << 20
	for {
		size, err := StoreSize(m.o.DataDir)
		note("checkpoints: cannot measure the store", err)
		if err != nil || size <= limit {
			break
		}
		all, err := m.allMeta()
		note("checkpoints: cannot read the metadata", err)
		var oldest *Meta
		for i := range all {
			if all[i].At.Before(now.Add(-sizeMinAge)) && (oldest == nil || all[i].At.Before(oldest.At)) {
				oldest = &all[i]
			}
		}
		if oldest == nil {
			m.o.Log.Warn("checkpoints: the store is over max_total_size_mb, and no checkpoint is old enough to remove", "size", size)
			break
		}
		unlock := m.lockProject(oldest.Project)
		err = m.removeCheckpoint(ctx, *oldest)
		unlock()
		if err != nil {
			note("checkpoints: cannot remove a checkpoint", err)
			break
		}
		gcErr := m.gc(ctx)
		note("checkpoints: git gc failed", gcErr)
		if gcErr != nil {
			break
		}
		after, err := StoreSize(m.o.DataDir)
		if err == nil && after > limit && (after >= size || m.hasObject(ctx, oldest.Hash)) {
			m.o.Log.Warn("checkpoints: the store is over max_total_size_mb, but the removal of a checkpoint freed no space, so the prune stops until the next run",
				"size", after)
			break
		}
	}
	return errors.Join(errs...)
}

// projectsOf returns the sorted project folders of the checkpoints.
func projectsOf(all []Meta) []string {
	var out []string
	for _, x := range all {
		out = append(out, x.Project)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// hasObject reports whether the store still holds the object hash. A commit of a checkpoint is
// unique to it, so after a removal and a gc, the commit stays only when gc kept the objects
// of the checkpoint.
func (m *Manager) hasObject(ctx context.Context, hash string) bool {
	_, err := m.runner().run(ctx, "", "", nil, "cat-file", "-e", hash)
	return err == nil
}

// gc runs git gc with the expiry gcExpire and the budget pruneBudget.
func (m *Manager) gc(ctx context.Context) error {
	g := m.runner()
	dl := time.Now().Add(pruneBudget)
	g.Budget = &dl
	_, err := g.run(ctx, "", "", nil, "gc", "--quiet", "--prune="+gcExpire)
	return err
}
