package checkpoint

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Checkpoint is one row of the /rollback list. Files is the count of the files that the turn
// changed. Kind is "turn" or "before-rollback".
type Checkpoint struct {
	Hash, Project, Label, SessionID, Kind string
	At                                    time.Time
	Files                                 int
}

// Preview is the restore plan of one checkpoint. Restore holds the files that go back to the
// state before the turn. Keep holds the files that changed after the turn; a safe restore
// does not touch them. Source names the state after the turn that the plan used.
type Preview struct {
	Checkpoint
	Restore, Keep []string
	Source        string
}

// ErrNoCheckpoint marks a hash that names no checkpoint, or more than one.
var ErrNoCheckpoint = errors.New("checkpoints: no such checkpoint")

// hashRE is the form of a hash from the chat: 7 to 40 lower-case hex characters.
var hashRE = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

const (
	sourceAfter = "after snapshot"
	sourceNext  = "next checkpoint"
	sourceTimes = "file times"
)

func rowOf(x Meta) Checkpoint {
	return Checkpoint{Hash: x.Hash, Project: x.Project, Label: x.Label, SessionID: x.SessionID,
		Kind: x.Kind, At: x.At, Files: x.Files}
}

// List returns at most n turn checkpoints of the sessions, newest first. It leaves out the
// "before rollback" points. It reads only the metadata files.
func (m *Manager) List(sessionIDs []string, n int) ([]Checkpoint, error) {
	if n <= 0 || len(sessionIDs) == 0 {
		return nil, nil
	}
	all, err := m.allMeta()
	if err != nil {
		return nil, err
	}
	var out []Checkpoint
	for i := len(all) - 1; i >= 0 && len(out) < n; i-- {
		x := all[i]
		if x.Kind != kindTurn || !slices.Contains(sessionIDs, x.SessionID) {
			continue
		}
		out = append(out, rowOf(x))
	}
	return out, nil
}

// Preview resolves hash (7 to 40 hex characters, one checkpoint only) and computes its
// restore plan. It changes no file of the project. When the project folder is gone, it
// returns the error together with a Preview that holds only the Checkpoint, so the caller
// can check the session of the checkpoint before it shows the error.
func (m *Manager) Preview(ctx context.Context, hash string) (Preview, error) {
	if !hashRE.MatchString(hash) {
		return Preview{}, ErrNoCheckpoint
	}
	all, err := m.allMeta()
	if err != nil {
		return Preview{}, err
	}
	var found []Meta
	for _, x := range all {
		if strings.HasPrefix(x.Hash, hash) {
			found = append(found, x)
		}
	}
	if len(found) != 1 {
		return Preview{}, ErrNoCheckpoint
	}
	x := found[0]
	gone := fmt.Errorf("checkpoints: the project folder %s does not exist. It was deleted or moved", x.Project)
	real, err := filepath.EvalSymlinks(x.Project)
	if err != nil || real != x.Project {
		return Preview{Checkpoint: rowOf(x)}, gone
	}
	if st, err := os.Stat(real); err != nil || !st.IsDir() {
		return Preview{Checkpoint: rowOf(x)}, gone
	}
	if err := m.usable(ctx); err != nil {
		return Preview{}, err
	}
	g := m.runner()
	now, err := m.snapshot(ctx, g, x.Project)
	if err != nil {
		return Preview{}, err
	}
	changed, err := m.diffNames(ctx, g, x.Hash, now)
	if err != nil {
		return Preview{}, err
	}
	var later []string
	source := sourceTimes
	switch {
	case x.After != "":
		source = sourceAfter
		later, err = m.diffNames(ctx, g, x.After, now)
		if err != nil {
			return Preview{}, err
		}
	default:
		var next *Meta
		for i := range all {
			if all[i].Project == x.Project && all[i].At.After(x.At) {
				next = &all[i]
				break
			}
		}
		if next != nil {
			source = sourceNext
			later, err = m.diffNames(ctx, g, next.Hash, now)
			if err != nil {
				return Preview{}, err
			}
			break
		}
		for _, p := range changed {
			st, err := os.Lstat(filepath.Join(x.Project, filepath.FromSlash(p)))
			if err == nil && st.ModTime().After(x.LastTouch) {
				later = append(later, p)
			}
		}
	}
	p := Preview{Checkpoint: rowOf(x), Source: source}
	for _, name := range changed {
		if slices.Contains(later, name) {
			p.Keep = append(p.Keep, name)
		} else {
			p.Restore = append(p.Restore, name)
		}
	}
	return p, nil
}
