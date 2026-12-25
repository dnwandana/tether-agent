package setup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/dnwandana/tether-agent/internal/config"
)

// unitName is the file name of the systemd unit.
const unitName = "tether.service"

// systemUnitDir is the folder of the system units. Tests replace it, so a test never
// writes /etc.
var systemUnitDir = "/etc/systemd/system"

// exampleTZ is the time zone in the example unit docs/tether.service.
const exampleTZ = "UTC"

// hostTZ returns the time zone of the host for the unit. Tests replace it.
var hostTZ = detectTZ

// geteuid returns the effective user id. Tests replace it.
var geteuid = os.Geteuid

// detectTZ returns the IANA time zone of the host: TZ, then /etc/timezone, then the
// target of the /etc/localtime link. The fallback is UTC.
func detectTZ() string {
	if tz := strings.TrimPrefix(os.Getenv("TZ"), ":"); tz != "" {
		return tz
	}
	if b, err := os.ReadFile("/etc/timezone"); err == nil {
		if tz := strings.TrimSpace(string(b)); tz != "" {
			return tz
		}
	}
	if target, err := os.Readlink("/etc/localtime"); err == nil {
		if _, tz, ok := strings.Cut(target, "zoneinfo/"); ok && tz != "" {
			return tz
		}
	}
	return "UTC"
}

// StopTimeoutS returns the stop timeout of the unit in seconds. It is the larger of 60 s
// and the drain time, plus 30 s for the steps after the drain.
func StopTimeoutS(drainS int) int {
	return max(60, drainS) + 30
}

// The rollback guard is three ExecStartPre lines. Each line runs one script with sh, with
// $0 tether-guard, $1 the real path of the binary, and $2 the data dir. The service user owns
// the data dir, so a symlink there can point anywhere. Thus only the count line and the
// finish line read and write the files in <data>/update/, and they run as the service user.
// The swap line runs as root in a system unit, because the bin folder can belong to root. It
// only tests for the marker probation.swap, and it renames only <bin>, <bin>.prev, and
// <bin>.failed. Each step can run again with no harm, so a stop in the middle repairs itself
// at the next start. Each script always exits 0. The texts have no quote, no backslash, and
// no %, so the unit line needs only the $ escape.

// guardCount counts the starts in probation.count while probation.json exists. At start 4 or
// later, when <bin>.prev exists, it renames probation.json to probation.swap. This marker
// tells the swap line to put the old binary back.
const guardCount = `u="$2/update"; [ -f "$u/probation.json" ] || exit 0; ` +
	`n=$(cat "$u/probation.count" 2>/dev/null); case "$n" in ""|*[!0-9]*) n=0;; esac; ` +
	`n=$((n+1)); echo "$n" > "$u/probation.count"; ` +
	`if [ "$n" -ge 4 ] && [ -f "$1.prev" ]; then mv -f "$u/probation.json" "$u/probation.swap"; fi; exit 0`

// guardSwap renames <bin> to <bin>.failed and <bin>.prev to <bin> when probation.swap and
// <bin>.prev exist. It writes nothing in the data dir. It does nothing when one of the three
// binary paths is a symlink or a folder, because mv as root follows a symlink to a folder.
const guardSwap = `b="$1"; if [ ! -f "$2/update/probation.swap" ] || [ ! -f "$b.prev" ]; then exit 0; fi; ` +
	`for f in "$b" "$b.prev" "$b.failed"; do if [ -L "$f" ] || [ -d "$f" ]; then exit 0; fi; done; ` +
	`mv -f "$b" "$b.failed" 2>/dev/null; mv -f "$b.prev" "$b"; exit 0`

// guardFinish ends the swap. When <bin>.prev is gone, the swap is done: it renames
// probation.swap to rolled-back.json and removes probation.count. When <bin>.prev still
// exists, the swap failed, for example in a bin folder that the user cannot write. Then it
// renames probation.swap back to probation.json, so no later start acts on an old marker and
// the next start tries the swap again.
const guardFinish = `u="$2/update"; [ -f "$u/probation.swap" ] || exit 0; ` +
	`if [ -f "$1.prev" ]; then mv -f "$u/probation.swap" "$u/probation.json"; exit 0; fi; ` +
	`mv -f "$u/probation.swap" "$u/rolled-back.json"; rm -f "$u/probation.count"; exit 0`

// guardScripts are the scripts of the guard lines in the order of the unit.
var guardScripts = [...]string{guardCount, guardSwap, guardFinish}

// guardRoot is the index of the script in guardScripts that can run as root.
const guardRoot = 1

// realBinPath returns the path of the binary with the symlinks resolved, because the update
// replaces the real file. A path that does not resolve stays as it is. Tests replace it.
var realBinPath = func(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

// UnitText returns the systemd unit that runs the gateway. The logs go to stderr, so
// journald keeps them. TZ comes from the host, because the cron schedules use
// the local time. drainS is the drain time in seconds, and it sets the stop timeout.
// The unit also holds the rollback guard: the start limit, the ExecStartPre lines, and LimitCORE=0.
// OOMPolicy=continue keeps the gateway up when the kernel stops one command for memory.
func UnitText(binPath, dataDir string, drainS int) string {
	return unitText(binPath, dataDir, hostTZ(), "", drainS)
}

// unitText returns the unit. A user that is not empty adds a User= line.
func unitText(binPath, dataDir, tz, user string, drainS int) string {
	var b strings.Builder
	b.WriteString("# tether gateway: the Telegram channel and the cron scheduler.\n")
	b.WriteString("# tether setup writes this file. TZ sets the time zone of the cron schedules.\n")
	b.WriteString("[Unit]\n")
	b.WriteString("Description=tether gateway\n")
	b.WriteString("After=network-online.target\n")
	b.WriteString("# After 10 starts in 240 s, systemd stops the restarts and the unit is failed.\n")
	b.WriteString("StartLimitIntervalSec=240\n")
	b.WriteString("StartLimitBurst=10\n\n")
	b.WriteString("[Service]\n")
	b.WriteString("Type=simple\n")
	if user != "" {
		fmt.Fprintf(&b, "User=%s\n", user)
	}
	b.WriteString("# The rollback guard: after 3 failed starts of a new release, the next start puts the old binary back.\n")
	if user != "" {
		b.WriteString("# Only the second line runs as root. It changes only the binary files, not the data folder.\n")
	}
	b.WriteString(guardExecLines(user != "", systemdArg(realBinPath(binPath)), systemdArg(dataDir)))
	fmt.Fprintf(&b, "ExecStart=%s gateway --data-dir %s --log-stderr\n", systemdArg(binPath), systemdArg(dataDir))
	// $MAINPID is a systemd variable, so it must not go through systemdArg.
	b.WriteString("ExecReload=/bin/kill -USR1 $MAINPID\n")
	b.WriteString("Restart=on-failure\n")
	b.WriteString("RestartSec=5\n")
	b.WriteString("RestartForceExitStatus=75\n")
	b.WriteString("SuccessExitStatus=75\n")
	fmt.Fprintf(&b, "TimeoutStopSec=%d\n", StopTimeoutS(drainS))
	// Mixed sends SIGTERM to the gateway only, so the tool commands live through the drain.
	b.WriteString("KillMode=mixed\n")
	b.WriteString("# The kernel can stop one command for memory. The gateway then continues.\n")
	b.WriteString("OOMPolicy=continue\n")
	b.WriteString("# No core dump, so a crash cannot write a secret to the disk.\n")
	b.WriteString("LimitCORE=0\n")
	fmt.Fprintf(&b, "Environment=TZ=%s\n\n", systemdArg(tz))
	b.WriteString("[Install]\n")
	b.WriteString("WantedBy=default.target\n")
	return b.String()
}

// guardExecLines returns the ExecStartPre lines of the rollback guard. bin and data are
// arguments that systemdArg escaped. The - prefix makes systemd ignore a fault of a script.
// With root, the swap line also gets +, because the bin folder of a system unit can belong
// to root while the service runs as the user. "tether-guard" is $0 of each script.
func guardExecLines(root bool, bin, data string) string {
	var b strings.Builder
	for i, script := range guardScripts {
		prefix := "-"
		if root && i == guardRoot {
			prefix = "-+"
		}
		fmt.Fprintf(&b, "ExecStartPre=%s/bin/sh -c '%s' tether-guard %s %s\n", prefix,
			strings.ReplaceAll(script, "$", "$$"), bin, data)
	}
	return b.String()
}

// systemdArg escapes one argument of a unit line. "%" and "$" are special in systemd. An
// argument with spaces, quotes, or a backslash goes in double quotes.
func systemdArg(s string) string {
	s = strings.NewReplacer("%", "%%", "$", "$$").Replace(s)
	if !strings.ContainsAny(s, " \t\"'\\") {
		return s
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// unitPath returns the path of the user unit or the system unit.
func unitPath(system bool) (string, error) {
	if system {
		return filepath.Join(systemUnitDir, unitName), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("setup: cannot find the home folder for the user unit: %w", err)
	}
	return filepath.Join(home, ".config", "systemd", "user", unitName), nil
}

// errRootUnit is the refusal for a unit that would run the gateway as root.
//
//lint:ignore ST1005 the text is a fixed user message with full sentences.
var errRootUnit = errors.New("setup: the unit would run the gateway as root. Run setup as your user " +
	"(with sudo for --system), or add --allow-root to run the gateway as root.")

// sudoUser returns the user who called sudo. It returns an empty string when there is
// no such user, or when the user is root.
func sudoUser() string {
	if u := os.Getenv("SUDO_USER"); u != "root" {
		return u
	}
	return ""
}

// CheckRootUnit returns the setup refusal when the unit would run the gateway as root.
// runSetup calls it before the wizard, so a root user does not answer the first steps
// for nothing.
func CheckRootUnit(system, allowRoot bool) error {
	switch {
	case allowRoot:
		return nil
	case system:
		if geteuid() == 0 && sudoUser() == "" {
			return errRootUnit
		}
	case geteuid() == 0:
		// The user manager of root also runs the gateway as root.
		return errRootUnit
	}
	return nil
}

// WriteUnit writes the systemd unit and returns its path. The default is a user unit in
// ~/.config/systemd/user. With system, it writes a system unit, which needs root. It
// refuses a unit that would run the gateway as root, unless allowRoot is true. Before
// it replaces a unit, it copies the old unit to a .bak file.
func WriteUnit(system, allowRoot bool, binPath, dataDir string, drainS int) (path string, err error) {
	user := ""
	if system {
		if geteuid() != 0 {
			return "", errors.New("setup: a system unit needs root; run with sudo, or write a user unit without --system")
		}
		// Under sudo, the service runs as the user who called sudo, not as root.
		user = sudoUser()
	}
	if err := CheckRootUnit(system, allowRoot); err != nil {
		return "", err
	}
	if path, err = unitPath(system); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", fmt.Errorf("setup: cannot make the folder %s: %w", filepath.Dir(path), err)
	}
	old, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := atomicWrite(path+".bak", old, 0o644); err != nil {
			return "", err
		}
	case !errors.Is(err, fs.ErrNotExist):
		return "", fmt.Errorf("setup: cannot read %s for the backup: %w", path, err)
	}
	if err := atomicWrite(path, []byte(unitText(binPath, dataDir, hostTZ(), user, drainS)), 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// EnableHint returns the commands that start the service now and at each boot. The
// wizard only prints them. It never runs systemctl.
func EnableHint(system bool) string {
	if system {
		return "sudo systemctl daemon-reload\n" +
			"sudo systemctl enable --now tether\n" +
			"journalctl -u tether -f    # shows the logs\n"
	}
	return "systemctl --user daemon-reload\n" +
		"systemctl --user enable --now tether\n" +
		"loginctl enable-linger $USER     # keeps the service on after you log out\n" +
		"journalctl --user -u tether -f    # shows the logs\n"
}

// serviceStep is step 5: it writes the systemd unit when the user agrees. It runs only on
// Linux.
func (w *Wizard) serviceStep() error {
	goos := w.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	if goos != "linux" {
		w.say("systemd is only on Linux, so this step does nothing on %s.", goos)
		return nil
	}
	yes, err := w.confirm("Write the systemd unit?")
	if err != nil || !yes {
		return err
	}
	bin := w.BinPath
	if bin == "" {
		bin = "/usr/local/bin/tether"
	}
	drainS := config.Default().Agent.RestartDrainTimeoutS
	if n, err := strconv.Atoi(w.cfg.get("agent", "restart_drain_timeout_s")); err == nil && n >= 0 {
		drainS = n
	}
	path, err := WriteUnit(w.System, w.AllowRoot, bin, w.DataDir, drainS)
	if err != nil {
		return err
	}
	w.say("Wrote %s. To start the service now and at each boot, run:\n%s", path, EnableHint(w.System))
	return nil
}
