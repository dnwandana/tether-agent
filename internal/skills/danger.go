package skills

import (
	"path/filepath"

	"github.com/dnwandana/tether-agent/internal/security"
)

// Danger is a local skill that the guard rates dangerous or cannot scan. Name is the clean
// name (security.CleanSummary). Path is the slash path of the folder relative to the skills
// folder. Rule is the ID of the first critical finding, or "cannot scan: <reason>". Hash is
// the ContentHash of the folder.
type Danger struct {
	Name, Path, Rule, Hash string
}

// DangerousLocal returns each local skill in dir that the guard rates dangerous or cannot
// scan, and has no owner override for its present content. total is the count of local
// skills. err is an error of the skills folder. The loader does not scan a local skill, so
// the doctor, the gateway tick, and the restore call this function.
func DangerousLocal(dir string) (dangers []Danger, total int, err error) {
	local, _, err := Load(dir, nil, false)
	if err != nil {
		return nil, 0, err
	}
	// A lockfile that cannot be read gives no override, so each dangerous skill shows.
	lock, lerr := ReadLock(dir)
	if lerr != nil || lock == nil {
		lock = &LockFile{}
	}
	for _, s := range local {
		var rule string
		res, serr := scanDirCached(s.Dir)
		switch {
		case serr != nil:
			// A skill that the guard cannot scan must not pass as safe.
			rule = "cannot scan: " + security.CleanSummary(serr.Error())
		case res.Verdict == VerdictDangerous:
			rule = dangerRule(res)
		default:
			continue
		}
		rel, rerr := filepath.Rel(dir, s.Dir)
		if rerr != nil {
			continue
		}
		rel = filepath.ToSlash(rel)
		hash, _, _ := ContentHash(s.Dir)
		if skillOverride(lock, rel, hash) {
			continue
		}
		dangers = append(dangers, Danger{Name: security.CleanSummary(s.Name), Path: rel, Rule: rule, Hash: hash})
	}
	return dangers, len(local), nil
}

// skillOverride reports whether the lockfile has an owner override for the content hash of
// the skill at the slash path rel.
func skillOverride(lock *LockFile, rel, hash string) bool {
	if hash == "" {
		return false
	}
	e, ok := lock.Installed[rel]
	return ok && e.OwnerOverride && e.ContentHash == hash
}

// dangerRule returns the ID of the first critical finding of res.
func dangerRule(res ScanResult) string {
	for _, f := range res.Findings {
		if f.Severity == SevCritical {
			return f.PatternID
		}
	}
	return "dangerous"
}
