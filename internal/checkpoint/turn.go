package checkpoint

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// turn is one agent turn, or one background child run, that takes checkpoints. A foreground
// child gets the turn id of its parent, so it shares the turn.
type turn struct {
	sessionID, label string
	mu               sync.Mutex
	points           map[string]*point // project to its point
	projects         map[string]string // real start folder to its project; "" when refused
}

// point is the checkpoint of one project in one turn.
type point struct {
	done chan struct{} // closed when the take ends
	hash string        // the checkpoint; "" when the take failed or was skipped
}

// BeginTurn opens a turn and returns its id. It returns "" when checkpoints are off. It does
// no I/O.
func (m *Manager) BeginTurn(sessionID, label string) string {
	if !m.o.Cfg.Enabled {
		return ""
	}
	id := "t" + strconv.FormatUint(m.turnSeq.Add(1), 10)
	m.turns.Store(id, &turn{sessionID: sessionID, label: label, points: map[string]*point{},
		projects: map[string]string{}})
	return id
}

// Take takes the checkpoint of the project of start, once for each project in the turn. A
// later call for the same project waits for the first take and then moves LastTouch. An
// error skips the checkpoint and is logged; the caller runs the tool call anyway.
func (m *Manager) Take(ctx context.Context, turnID, start string) error {
	if turnID == "" {
		return nil
	}
	v, ok := m.turns.Load(turnID)
	if !ok {
		return nil
	}
	tn := v.(*turn)
	project, ok, err := m.projectOf(tn, start)
	if err != nil || !ok {
		return err
	}
	if _, skipped := m.skip.Load(project); skipped {
		return nil
	}
	if err := m.usable(ctx); err != nil {
		return err
	}
	tn.mu.Lock()
	if p, exists := tn.points[project]; exists {
		tn.mu.Unlock()
		select {
		case <-p.done:
		case <-ctx.Done():
			return ctx.Err()
		}
		if p.hash != "" {
			m.touch(project, p.hash)
		}
		return nil
	}
	p := &point{done: make(chan struct{})}
	tn.points[project] = p
	tn.mu.Unlock()
	defer close(p.done)

	dl := time.Now().Add(takeBudget)
	g := m.runner()
	g.Budget = &dl
	ctx, cancel := context.WithDeadline(ctx, dl)
	defer cancel()
	p.hash, err = m.take(ctx, g, project, tn)
	return err
}

// projectOf maps start to its project with the folder rule, and returns false when the rule
// refuses it. The turn keeps the result for each real start folder, so a later trigger in the
// same folder does not read all the metadata files again.
func (m *Manager) projectOf(tn *turn, start string) (string, bool, error) {
	base, found := realDir(start)
	if found {
		tn.mu.Lock()
		project, cached := tn.projects[base]
		tn.mu.Unlock()
		if cached {
			return project, project != "", nil
		}
	}
	metas, err := m.allMeta()
	if err != nil {
		return "", false, err
	}
	known := map[string]bool{}
	for _, x := range metas {
		known[x.Project] = true
	}
	project, ok := m.rule.project(start, func(d string) bool { return known[d] })
	if found {
		tn.mu.Lock()
		tn.projects[base] = project
		tn.mu.Unlock()
	}
	return project, ok, nil
}

// budgetSpent reports whether the deadline of the take in g has passed.
func budgetSpent(g gitRunner) bool {
	return g.Budget != nil && !time.Now().Before(*g.Budget)
}

// take runs under the project lock. It returns the hash of the checkpoint of the turn.
func (m *Manager) take(ctx context.Context, g gitRunner, project string, tn *turn) (string, error) {
	unlock := m.lockProject(project)
	defer unlock()
	hash, err := m.takeLocked(ctx, g, project, tn)
	if err != nil {
		switch {
		case errors.Is(err, context.DeadlineExceeded) && budgetSpent(g):
			// Only the own budget of the take marks the project. A deadline of the caller,
			// for example the timeout of a child run, says nothing about the project.
			m.skip.Store(project, true)
			m.o.Log.Warn("checkpoints: the take ran out of time, so the project gets no checkpoint until the next start", "project", project)
		case errors.Is(err, errTooManyFiles):
			if _, found := m.logged.LoadOrStore(project, true); !found {
				m.o.Log.Warn("checkpoints: the project has more than 50000 files, so it gets no checkpoint", "project", project)
			}
		default:
			m.o.Log.Warn("checkpoints: the take failed, so the tool call runs with no checkpoint", "project", project, "err", err)
		}
		return "", err
	}
	return hash, nil
}

func (m *Manager) takeLocked(ctx context.Context, g gitRunner, project string, tn *turn) (string, error) {
	head, err := m.head(ctx, project)
	if err != nil {
		return "", err
	}
	commit, skipped, err := m.snapshotSkips(ctx, g, project)
	if err != nil {
		return "", err
	}
	if head != "" {
		same, err := m.sameTree(ctx, g, head, commit)
		if err != nil {
			return "", err
		}
		if same {
			// Only a turn checkpoint can serve again. A "before rollback" point is not in the
			// list, so the turn would get no row.
			if x, err := m.readMeta(head); err == nil && x.SessionID == tn.sessionID && x.Kind == kindTurn {
				x.Label = tn.label
				x.LastTouch = m.o.Now()
				l := x.skips()
				l.merge(skipped)
				x.setSkips(l)
				if err := m.writeMeta(x); err != nil {
					return "", err
				}
				return head, nil
			}
		}
	}
	if err := m.moveRef(ctx, refFor(project), commit, head); err != nil {
		return "", err
	}
	if err := m.moveRef(ctx, keepRef(commit), commit, ""); err != nil {
		return "", err
	}
	now := m.o.Now()
	x := Meta{Hash: commit, Project: project, SessionID: tn.sessionID, Label: tn.label,
		Kind: kindTurn, At: now, LastTouch: now}
	x.setSkips(skipped)
	if err := m.writeMeta(x); err != nil {
		return "", err
	}
	if err := m.trimProject(ctx, project); err != nil {
		m.o.Log.Warn("checkpoints: cannot trim the project", "project", project, "err", err)
	}
	return commit, nil
}

// touch sets LastTouch of the checkpoint hash to now.
func (m *Manager) touch(project, hash string) {
	unlock := m.lockProject(project)
	defer unlock()
	x, err := m.readMeta(hash)
	if err != nil {
		return
	}
	x.LastTouch = m.o.Now()
	if err := m.writeMeta(x); err != nil {
		m.o.Log.Warn("checkpoints: cannot write the metadata", "project", project, "err", err)
	}
}

// sameTree reports whether the commits a and b hold the same tree.
func (m *Manager) sameTree(ctx context.Context, g gitRunner, a, b string) (bool, error) {
	out, err := g.run(ctx, "", "", nil, "rev-parse", a+"^{tree}", b+"^{tree}")
	if err != nil {
		return false, err
	}
	lines := strings.Fields(string(out))
	return len(lines) == 2 && lines[0] == lines[1], nil
}

// EndTurn takes the "after" snapshot of each project that got a checkpoint in the turn, and
// closes the turn. It ignores the cancel of ctx, so a turn that ended with an error or a
// /stop still gets its snapshot while the process runs.
func (m *Manager) EndTurn(ctx context.Context, turnID string) {
	if turnID == "" {
		return
	}
	v, ok := m.turns.LoadAndDelete(turnID)
	if !ok {
		return
	}
	tn := v.(*turn)
	ctx = context.WithoutCancel(ctx)
	tn.mu.Lock()
	points := make(map[string]*point, len(tn.points))
	projects := make([]string, 0, len(tn.points))
	for project, p := range tn.points {
		points[project] = p
		projects = append(projects, project)
	}
	tn.mu.Unlock()
	sort.Strings(projects)
	for _, project := range projects {
		p := points[project]
		<-p.done
		if p.hash == "" {
			continue
		}
		m.after(ctx, project, p.hash)
	}
}

// after stores the "after" snapshot of the checkpoint hash of project.
func (m *Manager) after(ctx context.Context, project, hash string) {
	unlock := m.lockProject(project)
	defer unlock()
	dl := time.Now().Add(takeBudget)
	g := m.runner()
	g.Budget = &dl
	ctx, cancel := context.WithDeadline(ctx, dl)
	defer cancel()
	fail := func(err error) {
		m.o.Log.Warn("checkpoints: the after snapshot failed", "project", project, "err", err)
	}
	commit, err := m.snapshot(ctx, g, project)
	if err != nil {
		fail(err)
		return
	}
	x, err := m.readMeta(hash)
	if err != nil {
		return
	}
	if err := m.moveRef(ctx, afterRef(hash), commit, x.After); err != nil {
		fail(err)
		return
	}
	names, err := m.diffNames(ctx, g, hash, commit)
	if err != nil {
		fail(err)
		return
	}
	x.After = commit
	x.Files = len(names)
	x.LastTouch = m.o.Now()
	if err := m.writeMeta(x); err != nil {
		fail(err)
	}
}
