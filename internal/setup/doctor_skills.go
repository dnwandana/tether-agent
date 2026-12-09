package setup

import (
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/skills"
)

// checkSkills scans each local skill with the skill guard and lists the skills with a
// dangerous verdict and no owner override. The loader does not scan a local skill, so this
// check is the scan of a skill that a restore or a hand edit put into the folder. It scans
// also when skills.guard is false, because the doctor runs on demand.
func (d *Doctor) checkSkills() Check {
	c := Check{Name: "skills", Status: StatusOK}
	dir := filepath.Join(d.DataDir, "skills")
	local, _, err := skills.Load(dir, nil, false)
	if err != nil {
		c.Status, c.Detail, c.Next = StatusWarn, "cannot read the skills folder: "+err.Error(), "check the folder "+dir
		return c
	}
	// A lockfile that cannot be read gives no override, so each dangerous skill shows.
	lock, err := skills.ReadLock(dir)
	if err != nil || lock == nil {
		lock = &skills.LockFile{}
	}
	var items []string
	for _, s := range local {
		res, err := skills.ScanDir(s.Dir)
		if err != nil {
			slog.Default().Warn("doctor: cannot scan a skill", "skill", s.Name, "err", err)
			continue
		}
		if res.Verdict != skills.VerdictDangerous || skillOverride(lock, dir, s.Dir) {
			continue
		}
		items = append(items, security.CleanSummary(s.Name)+" ("+dangerRule(res)+")")
	}
	if len(items) == 0 {
		switch len(local) {
		case 0:
			c.Detail = "no local skills"
		case 1:
			c.Detail = "1 local skill, no dangerous content"
		default:
			c.Detail = fmt.Sprintf("%d local skills, no dangerous content", len(local))
		}
		return c
	}
	c.Status = StatusWarn
	head := fmt.Sprintf("%d skills have", len(items))
	if len(items) == 1 {
		head = "1 skill has"
	}
	c.Detail = head + " content that the guard rates dangerous, with no owner override: " + strings.Join(items, ", ") + "."
	c.Next = "Read the files, or remove the skill."
	return c
}

// skillOverride reports whether the lockfile has an owner override for the present content
// of the skill folder skillDir.
func skillOverride(lock *skills.LockFile, skillsDir, skillDir string) bool {
	rel, err := filepath.Rel(skillsDir, skillDir)
	if err != nil {
		return false
	}
	e, ok := lock.Installed[filepath.ToSlash(rel)]
	if !ok || !e.OwnerOverride {
		return false
	}
	hash, _, err := skills.ContentHash(skillDir)
	return err == nil && hash == e.ContentHash
}

// dangerRule returns the ID of the first critical finding of res.
func dangerRule(res skills.ScanResult) string {
	for _, f := range res.Findings {
		if f.Severity == skills.SevCritical {
			return f.PatternID
		}
	}
	return "dangerous"
}
