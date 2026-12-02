package setup

import (
	"reflect"
	"strings"
	"testing"
)

// guardLines are the [Unit] and [Service] lines of the rollback guard of a user unit.
var guardLines = "[Unit]\nStartLimitBurst=5\n[Service]\n" + guardExecLines(false, "/bin/tether", "/d")

// noGuard is the problem of a unit with no rollback guard.
const noGuard = "The unit has no rollback guard (ExecStartPre and StartLimitBurst), so a release that cannot start restarts forever."

// oldGuard is the problem of a unit with a rollback guard that is not current.
const oldGuard = "The unit has an old rollback guard. In a system unit, the old guard writes in the data folder as root."

func TestUnitProblemsCurrentUnit(t *testing.T) {
	fixedTZ(t, "UTC")
	if p := UnitProblems(UnitText("/bin/tether", "/d", 180), 180); len(p) != 0 {
		t.Fatal(p)
	}
}

func TestUnitProblemsOldUnit(t *testing.T) {
	old := "[Service]\nExecStart=/bin/tether gateway\nRestart=on-failure\nRestartSec=5\n"
	p := UnitProblems(old, 180)
	want := []string{
		"The unit has no TimeoutStopSec, so systemd stops the gateway after 90 s. The drain is 180 s.",
		`The unit has no ExecReload, so "systemctl reload tether" does not restart the gateway.`,
		"The unit has no RestartForceExitStatus=75 and SuccessExitStatus=75, so a /restart shows as a failure in the journal.",
		"The unit has no KillMode=mixed, so systemd stops the running tool commands at the start of the drain.",
		noGuard,
	}
	if !reflect.DeepEqual(p, want) {
		t.Fatalf("%q", p)
	}
}

func TestUnitProblemsTimeSpans(t *testing.T) {
	base := "[Service]\nExecReload=/bin/kill -USR1 $MAINPID\nRestartForceExitStatus=75\nSuccessExitStatus=75\nKillMode=mixed\n"
	for span, short := range map[string]bool{
		"210": false, "210s": false, "3min 30s": false, "4min": false, "1h": false, "infinity": false,
		"0": false, "0s": false, "-5": false, "-5s": false,
		"90": true, "3min": true, "209s": true,
	} {
		p := UnitProblems(guardLines+base+"TimeoutStopSec="+span+"\n", 180)
		if (len(p) == 1) != short {
			t.Fatalf("%s: %q", span, p)
		}
		if short && p[0] != "The unit has TimeoutStopSec="+span+", which is shorter than the drain of 180 s plus 30 s." {
			t.Fatalf("%q", p[0])
		}
	}
}

func TestUnitProblemsParser(t *testing.T) {
	text := "[Unit]\nTimeoutStopSec=1\n[Service]\n# TimeoutStopSec=1\nTimeoutStopSec=1\nTimeoutStopSec=300\n" +
		"ExecReload=/bin/true\nRestartForceExitStatus=75\nSuccessExitStatus=75\nKillMode=mixed\n[Install]\nExecReload=\n"
	if p := UnitProblems(text+guardLines, 180); len(p) != 0 {
		t.Fatal(p)
	}
}

func TestUnitProblemsKillMode(t *testing.T) {
	base := "[Service]\nExecReload=/bin/kill -USR1 $MAINPID\nRestartForceExitStatus=75\nSuccessExitStatus=75\nTimeoutStopSec=210\n"
	want := "The unit has no KillMode=mixed, so systemd stops the running tool commands at the start of the drain."
	for line, warn := range map[string]bool{
		"": true, "KillMode=control-group\n": true, "KillMode=process\n": true, "KillMode=mixed\n": false,
	} {
		p := UnitProblems(guardLines+base+line, 180)
		if warn && !reflect.DeepEqual(p, []string{want}) || !warn && len(p) != 0 {
			t.Fatalf("%q: %q", line, p)
		}
	}
}

func TestUnitProblemsRollbackGuard(t *testing.T) {
	svc := "[Service]\nExecReload=/bin/kill -USR1 $MAINPID\nRestartForceExitStatus=75\nSuccessExitStatus=75\n" +
		"TimeoutStopSec=210\nKillMode=mixed\n"
	guard := guardExecLines(false, "/bin/tether", "/d")
	system := guardExecLines(true, "/bin/tether", "/d")
	lines := strings.SplitAfter(guard, "\n")[:3]
	sysLines := strings.SplitAfter(system, "\n")[:3]
	// oneLine is the one guard line of an older release. It ran each step as root in a
	// system unit.
	oneLine := "ExecStartPre=-+/bin/sh -c 'exit 0' tether-guard /bin/tether /d\n"
	plus := func(line string) string { return strings.Replace(line, "=-/", "=-+/", 1) }
	for _, c := range []struct {
		name, text string
		want       string
	}{
		{"the full guard", "[Unit]\nStartLimitIntervalSec=120\nStartLimitBurst=5\n" + svc + guard, ""},
		{"a system unit", "[Unit]\nStartLimitBurst=5\n" + svc + system, ""},
		{"no ExecStartPre", "[Unit]\nStartLimitBurst=5\n" + svc, noGuard},
		{"another ExecStartPre", "[Unit]\nStartLimitBurst=5\n" + svc + "ExecStartPre=/bin/true\n", noGuard},
		{"the guard and another ExecStartPre", "[Unit]\nStartLimitBurst=5\n" + svc + guard + "ExecStartPre=/bin/true\n", ""},
		{"an empty ExecStartPre clears the list", "[Unit]\nStartLimitBurst=5\n" + svc + guard + "ExecStartPre=\n", noGuard},
		{"a guard in a comment", "[Unit]\nStartLimitBurst=5\n" + svc + "# " + strings.Join(lines, "# "), noGuard},
		{"no StartLimitBurst", "[Unit]\nStartLimitIntervalSec=120\n" + svc + guard, noGuard},
		{"an empty StartLimitBurst", "[Unit]\nStartLimitBurst=\n" + svc + guard, noGuard},
		{"StartLimitBurst in [Service]", svc + "StartLimitBurst=5\n" + guard, noGuard},
		{"ExecStartPre in [Unit]", "[Unit]\nStartLimitBurst=5\n" + guard + svc, noGuard},
		{"the one line of an older release", "[Unit]\nStartLimitBurst=5\n" + svc + oneLine, oldGuard},
		{"the older line and the new lines", "[Unit]\nStartLimitBurst=5\n" + svc + oneLine + system, oldGuard},
		{"a count line as root", "[Unit]\nStartLimitBurst=5\n" + svc + plus(sysLines[0]) + sysLines[1] + sysLines[2], oldGuard},
		{"a finish line as root", "[Unit]\nStartLimitBurst=5\n" + svc + sysLines[0] + sysLines[1] + plus(sysLines[2]), oldGuard},
		{"the lines in another order", "[Unit]\nStartLimitBurst=5\n" + svc + lines[1] + lines[0] + lines[2], oldGuard},
		{"no finish line", "[Unit]\nStartLimitBurst=5\n" + svc + lines[0] + lines[1], oldGuard},
	} {
		p := UnitProblems(c.text, 180)
		if c.want != "" && !reflect.DeepEqual(p, []string{c.want}) || c.want == "" && len(p) != 0 {
			t.Errorf("%s: %q", c.name, p)
		}
	}
}

func TestUnitNext(t *testing.T) {
	want := `run "tether setup" and answer yes at "Write the systemd unit?". Then run "systemctl --user daemon-reload".`
	if got := UnitNext(false); got != want {
		t.Fatalf("%q", got)
	}
	if got := UnitNext(true); got == want || got == "" {
		t.Fatalf("%q", got)
	}
}
