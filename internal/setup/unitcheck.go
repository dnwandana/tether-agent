package setup

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// defaultStopTimeoutS is the stop timeout that systemd uses when the unit sets none.
const defaultStopTimeoutS = 90

// UnitProblems returns one sentence for each part of the unit text that is too old for the
// restart, the memory policy, or the rollback guard. The order is the stop timeout, ExecReload,
// exit status 75, KillMode, OOMPolicy, the rollback guard, and the start limit. A unit with no
// guard and a unit with an old guard get different sentences. Only a unit with the current guard
// gets the sentence about the start limit. The result is empty for a current unit. drainS is the
// drain time in seconds.
func UnitProblems(text string, drainS int) []string {
	svc := serviceKeys(text)
	var out []string
	need := StopTimeoutS(drainS)
	if v, ok := svc["TimeoutStopSec"]; !ok {
		if need > defaultStopTimeoutS {
			out = append(out, fmt.Sprintf("The unit has no TimeoutStopSec, so systemd stops the gateway after %d s. The drain is %d s.",
				defaultStopTimeoutS, drainS))
		}
	} else if secs, finite, valid := parseTimeSpan(v); valid && finite && secs < need {
		out = append(out, fmt.Sprintf("The unit has TimeoutStopSec=%s, which is shorter than the drain of %d s plus 30 s.", v, drainS))
	}
	if svc["ExecReload"] == "" {
		out = append(out, `The unit has no ExecReload, so "systemctl reload tether" does not restart the gateway.`)
	}
	if !hasStatus75(svc["RestartForceExitStatus"]) || !hasStatus75(svc["SuccessExitStatus"]) {
		out = append(out, "The unit has no RestartForceExitStatus=75 and SuccessExitStatus=75, so a /restart shows as a failure in the journal.")
	}
	if svc["KillMode"] != "mixed" {
		out = append(out, "The unit has no KillMode=mixed, so systemd stops the running tool commands at the start of the drain.")
	}
	if svc["OOMPolicy"] != "continue" {
		out = append(out, "The unit has no OOMPolicy=continue, so systemd stops the gateway when the kernel stops one command for memory.")
	}
	switch guardOf(text) {
	case guardNone:
		out = append(out, "The unit has no rollback guard (ExecStartPre and StartLimitBurst), so a release that cannot start restarts forever.")
	case guardOld:
		out = append(out, "The unit has an old rollback guard. In a system unit, the old guard writes in the data folder as root.")
	case guardCurrent:
		// A 0 sets no limit. systemd ignores a value that is not a number.
		if n, err := strconv.Atoi(sectionKeys(text, "Unit")["StartLimitBurst"]); err == nil && n >= 1 && n <= 9 {
			out = append(out, fmt.Sprintf("The unit has StartLimitBurst=%d, so some restarts before a bad update can stop the automatic rollback.", n))
		}
	}
	return out
}

// FindUnit returns the first unit file that exists. Nil paths use the user unit path, then
// the system unit path.
func FindUnit(paths []string) (path, text string, ok bool) {
	units := installedUnits(paths)
	if len(units) == 0 {
		return "", "", false
	}
	return units[0].path, units[0].text, true
}

// unitFile is an installed unit file.
type unitFile struct{ path, text string }

// installedUnits returns each unit file that exists, in the order of paths. Nil paths use the
// user unit path, then the system unit path.
func installedUnits(paths []string) []unitFile {
	if paths == nil {
		for _, system := range []bool{false, true} {
			if p, err := unitPath(system); err == nil {
				paths = append(paths, p)
			}
		}
	}
	var out []unitFile
	for _, p := range paths {
		if b, err := os.ReadFile(p); err == nil {
			out = append(out, unitFile{p, string(b)})
		}
	}
	return out
}

// UnitNext returns the action that replaces an old unit.
func UnitNext(system bool) string {
	reload := `"systemctl --user daemon-reload"`
	if system {
		reload = `"sudo systemctl daemon-reload"`
	}
	return `run "tether setup" and answer yes at "Write the systemd unit?". Then run ` + reload + "."
}

// checkUnit checks the installed unit. It returns false when no unit exists.
func (d *Doctor) checkUnit(drainS int) (Check, bool) {
	path, text, ok := FindUnit(d.UnitPaths)
	if !ok {
		return Check{}, false
	}
	c := Check{Name: "systemd unit", Status: StatusOK, Detail: path + " is current"}
	if problems := UnitProblems(text, drainS); len(problems) > 0 {
		system := filepath.Dir(path) == systemUnitDir
		c.Status, c.Detail, c.Next = StatusWarn, strings.Join(problems, " "), UnitNext(system)
	}
	return c, true
}

// rootHome is the home folder of root. A user unit under it runs the gateway as root. Tests
// replace it.
var rootHome = "/root"

// checkRoot returns the checks of the user that runs the gateway. It reads the installed unit,
// not the user of doctor, because doctor must check the gateway. It gives one check for each
// installed unit, so a user unit does not hide a system unit that runs as root.
func (d *Doctor) checkRoot() []Check {
	var out []Check
	for _, u := range installedUnits(d.UnitPaths) {
		path, text := u.path, u.text
		c := Check{Name: "gateway user", Status: StatusOK}
		if filepath.Dir(path) == systemUnitDir {
			user := serviceKeys(text)["User"]
			// User=0 is the user ID of root, so it counts like User=root.
			if user == "" || user == "root" || user == "0" {
				c.Status = StatusWarn
				c.Detail = path + " runs the gateway as root"
			} else {
				c.Detail = path + " runs the gateway as " + user
			}
		} else if strings.HasPrefix(path, rootHome+"/") {
			c.Status = StatusWarn
			c.Detail = path + " runs the gateway as root"
		} else {
			c.Detail = path + " runs the gateway as your user"
		}
		if c.Status == StatusWarn {
			c.Next = "run tether setup --system with sudo from your user account"
		}
		out = append(out, c)
	}
	if geteuid() == 0 {
		out = append(out, Check{Name: "doctor user", Status: StatusWarn,
			Detail: "tether doctor runs as root", Next: "run tether doctor as the user of the gateway"})
	}
	return out
}

// serviceKeys returns the Key=Value pairs of the [Service] section. The last value wins.
func serviceKeys(text string) map[string]string { return sectionKeys(text, "Service") }

// sectionKeys returns the Key=Value pairs of one section, for example "Unit". The last
// value wins.
func sectionKeys(text, section string) map[string]string {
	out := map[string]string{}
	eachKey(text, section, func(k, v string) { out[k] = v })
	return out
}

// sectionValues returns each value of key in one section, in order. An empty value clears
// the list, as in systemd.
func sectionValues(text, section, key string) []string {
	var out []string
	eachKey(text, section, func(k, v string) {
		if k != key {
			return
		}
		if v == "" {
			out = nil
			return
		}
		out = append(out, v)
	})
	return out
}

// eachKey calls fn for each Key=Value line of the named section. A section can come more
// than one time. A line that is empty or starts with # or ; is a comment.
func eachKey(text, section string, fn func(k, v string)) {
	in := false
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "" || line[0] == '#' || line[0] == ';':
		case line[0] == '[':
			in = line == "["+section+"]"
		case in:
			if k, v, found := strings.Cut(line, "="); found {
				fn(strings.TrimSpace(k), strings.TrimSpace(v))
			}
		}
	}
}

// hasStatus75 reports whether a list of exit statuses holds 75.
func hasStatus75(v string) bool {
	for _, f := range strings.Fields(v) {
		if f == "75" {
			return true
		}
	}
	return false
}

// guardKind is the state of the rollback guard of a unit.
type guardKind int

const (
	// guardNone is a unit with no StartLimitBurst in [Unit] or no tether-guard line.
	guardNone guardKind = iota
	// guardOld is a unit with tether-guard lines that are not the lines of unitText, for
	// example the one guard line of an older release.
	guardOld
	// guardCurrent is a unit with the guard lines that unitText writes.
	guardCurrent
)

// guardOf returns the state of the rollback guard of the unit. The guard is current when
// the tether-guard lines of [Service] run the scripts of guardScripts, in that order, and
// only the swap line can have the + prefix. A line with + runs as root, and only the swap
// line is safe as root.
func guardOf(text string) guardKind {
	if sectionKeys(text, "Unit")["StartLimitBurst"] == "" {
		return guardNone
	}
	var found []int
	for _, v := range sectionValues(text, "Service", "ExecStartPre") {
		if !slices.Contains(strings.Fields(v), "tether-guard") {
			continue
		}
		idx := slices.IndexFunc(guardScripts[:], func(script string) bool {
			return strings.Contains(v, "'"+strings.ReplaceAll(script, "$", "$$")+"'")
		})
		prefix := v[:len(v)-len(strings.TrimLeft(v, "-+!@:|"))]
		if idx < 0 || idx != guardRoot && strings.Contains(prefix, "+") {
			idx = -1
		}
		found = append(found, idx)
	}
	switch {
	case len(found) == 0:
		return guardNone
	case slices.Equal(found, []int{0, 1, 2}):
		return guardCurrent
	}
	return guardOld
}

// parseTimeSpan parses a systemd time span in seconds. The value is a plain number or a sum
// of parts with the units s, sec, m, min, and h. finite is false for "infinity" and for 0,
// because systemd disables the timeout for both. valid is false for a negative number and
// for a value that this parser does not know.
func parseTimeSpan(v string) (secs int, finite, valid bool) {
	v = strings.TrimSpace(v)
	if v == "infinity" {
		return 0, false, true
	}
	if n, err := strconv.Atoi(v); err == nil {
		if n < 0 {
			return 0, false, false
		}
		return n, n != 0, true
	}
	fields := strings.Fields(v)
	if len(fields) == 0 {
		return 0, false, false
	}
	total := 0
	for _, f := range fields {
		i := 0
		for i < len(f) && f[i] >= '0' && f[i] <= '9' {
			i++
		}
		n, err := strconv.Atoi(f[:i])
		if err != nil {
			return 0, false, false
		}
		switch f[i:] {
		case "s", "sec":
			total += n
		case "m", "min":
			total += n * 60
		case "h":
			total += n * 3600
		default:
			return 0, false, false
		}
	}
	return total, total != 0, true
}
