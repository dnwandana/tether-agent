package setup

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/dnwandana/tether-agent/internal/skills"
)

// checkSkills lists the local skills that the guard rates dangerous or cannot scan, and that
// have no owner override. The loader does not scan a local skill, so this check is the scan of
// a skill that a restore or a hand edit put into the folder. It scans also when skills.guard is
// false, because the doctor runs on demand. A skill that the guard cannot scan is in the list
// too.
func (d *Doctor) checkSkills() Check {
	c := Check{Name: "skills", Status: StatusOK}
	dir := filepath.Join(d.DataDir, "skills")
	dangers, total, err := skills.DangerousLocal(dir)
	if err != nil {
		c.Status, c.Detail, c.Next = StatusWarn, "cannot read the skills folder: "+err.Error(), "check the folder "+dir
		return c
	}
	if len(dangers) == 0 {
		switch total {
		case 0:
			c.Detail = "no local skills"
		case 1:
			c.Detail = "1 local skill, no dangerous content"
		default:
			c.Detail = fmt.Sprintf("%d local skills, no dangerous content", total)
		}
		return c
	}
	items := make([]string, 0, len(dangers))
	for _, s := range dangers {
		items = append(items, s.Name+" ("+s.Rule+")")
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
