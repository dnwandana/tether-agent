package goals

import (
	"testing"

	"github.com/dnwandana/tether-agent/internal/security"
)

func TestCheckGateCommand(t *testing.T) {
	cases := []struct {
		cmd                string
		inGateway, sudoSet bool
		want               GateCheck
	}{
		{"go test ./...", true, false, GateCheck{}},
		{"rm -rf /", true, false, GateCheck{Refused: true,
			Reason:      "BLOCKED (hardline): recursive delete of root filesystem. This command cannot be a gate.",
			Description: "recursive delete of root filesystem"}},
		{"systemctl restart tether", true, false, GateCheck{Refused: true,
			Reason:      "BLOCKED: stop/restart own gateway via systemctl. This command cannot be a gate.",
			Description: "stop/restart own gateway via systemctl"}},
		{"systemctl restart tether", false, false, GateCheck{Dangerous: true,
			Reason:      "⚠️ This gate matches a dangerous pattern: stop/restart system service. The gate runs before each judge call, with no approval prompt. Add it?",
			Description: "stop/restart system service"}},
		{"echo pw | sudo -S make install", true, false, GateCheck{Refused: true,
			Reason: "sudo with a password on stdin cannot be a gate."}},
		// With a sudo password set, the stdin guard is off, but the dangerous
		// rules still ask for a confirm, like the approval gate.
		{"echo pw | sudo -S make install", true, true, GateCheck{Dangerous: true,
			Reason:      "⚠️ This gate matches a dangerous pattern: sudo with privilege flag (stdin/askpass/shell/list). The gate runs before each judge call, with no approval prompt. Add it?",
			Description: "sudo with privilege flag (stdin/askpass/shell/list)"}},
		{"rm -rf build && go test ./...", true, false, GateCheck{Dangerous: true,
			Reason:      "⚠️ This gate matches a dangerous pattern: recursive delete. The gate runs before each judge call, with no approval prompt. Add it?",
			Description: "recursive delete"}},
		{"passwd", true, false, GateCheck{Refused: true, Description: "password change",
			Reason: "BLOCKED (human-only): password change. This command cannot be a gate."}},
		{"sudo passwd root", true, false, GateCheck{Refused: true, Description: "password change",
			Reason: "BLOCKED (human-only): password change. This command cannot be a gate."}},
		{"$c x", true, false, GateCheck{Refused: true,
			Description: "could not read the command: the program name is built at run time",
			Reason:      "BLOCKED: could not read the command: the program name is built at run time. This command cannot be a gate."}},
		// A read of /etc/passwd is not a password change.
		{"cat /etc/passwd", true, false, GateCheck{}},
	}
	for _, c := range cases {
		if got := CheckGateCommand(c.cmd, c.inGateway, c.sudoSet, ""); got != c.want {
			t.Errorf("CheckGateCommand(%q, %v, %v) = %+v, want %+v", c.cmd, c.inGateway, c.sudoSet, got, c.want)
		}
	}
}

func TestGateCommandGlobOfStateDB(t *testing.T) {
	t.Cleanup(security.ResetPolicy)
	security.UpdatePolicy(func(p *security.Policy) { p.ProtectedPaths = security.ProtectedPaths("/home/d/.tether", "/home/d") })
	want := GateCheck{Dangerous: true, Description: "use of the Tether Agent database",
		Reason: "⚠️ This gate matches a dangerous pattern: use of the Tether Agent database. " +
			"The gate runs before each judge call, with no approval prompt. Add it?"}
	if got := CheckGateCommand("sqlite3 /home/d/.tether/stat*", true, false, ""); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestGateEdits(t *testing.T) {
	st := State{Goal: "ship it", Status: StatusActive, MaxTurns: 20, Epoch: 1}
	if n := st.AddGate("  go test ./...  "); n != 1 {
		t.Fatal(n)
	}
	if n := st.AddGate("make lint"); n != 2 {
		t.Fatal(n)
	}
	if n := st.AddGate("   "); n != 0 || len(st.Gates) != 2 {
		t.Fatal("an empty command adds no gate")
	}
	if g := st.Gates[0]; g.Command != "go test ./..." || g.TimeoutSeconds != 300 || g.MaxRetries != 3 || g.Attempts != 0 || g.LastExitCode != nil {
		t.Fatalf("%+v", g)
	}
	if got := RenderGates(st.Gates); got != "- 1. $ go test ./...\n- 2. $ make lint" {
		t.Fatalf("no result shows before the first run: %q", got)
	}
	pass, fail := 0, 2
	st.Gates[0].LastExitCode = &pass
	st.Gates[1].LastExitCode, st.Gates[1].Attempts = &fail, 1
	if got := RenderGates(st.Gates); got != "- 1. $ go test ./... ✓ passing\n- 2. $ make lint ✗ failing (exit 2, attempt 1/3)" {
		t.Fatalf("%q", got)
	}
	g, err := st.RemoveGate(1)
	if err != nil || g.Command != "go test ./..." || len(st.Gates) != 1 || st.Gates[0].Command != "make lint" {
		t.Fatal(g, err, st.Gates)
	}
	for _, n := range []int{0, 2, -1} {
		if _, err := st.RemoveGate(n); err == nil || err.Error() != "index out of range (1..1)" {
			t.Fatalf("RemoveGate(%d): %v", n, err)
		}
	}
	st.ClearGates()
	if len(st.Gates) != 0 {
		t.Fatal(st.Gates)
	}
	if got := RenderGates(st.Gates); got != "(no quality gates — use /goal gate add <command> to require one)" {
		t.Fatalf("%q", got)
	}
	if st.Epoch != 1 || st.Status != StatusActive {
		t.Fatal("a gate edit does not change the epoch or the status")
	}
}

func TestGateConstants(t *testing.T) {
	if GateTimeout.Seconds() != 300 || GateMaxRetries != 3 || GateOutputTail != 3000 {
		t.Fatal(GateTimeout, GateMaxRetries, GateOutputTail)
	}
}

func TestAddGateWithWritesTheValues(t *testing.T) {
	st := State{Goal: "ship it", Status: StatusActive, MaxTurns: 20, Epoch: 1}
	if n := st.AddGateWith("  make test  ", 600, 5); n != 1 {
		t.Fatal(n)
	}
	if g := st.Gates[0]; g.Command != "make test" || g.TimeoutSeconds != 600 || g.MaxRetries != 5 {
		t.Fatalf("%+v", g)
	}
	st.AddGateWith("make lint", 0, 0)
	if g := st.Gates[1]; g.TimeoutSeconds != 300 || g.MaxRetries != 3 {
		t.Fatalf("0 keeps the consts: %+v", g)
	}
	if n := st.AddGateWith("   ", 600, 5); n != 0 || len(st.Gates) != 2 {
		t.Fatal("an empty command adds no gate")
	}
}

func TestGateCommandRaisedRuleIsRefused(t *testing.T) {
	t.Cleanup(security.ResetPolicy)
	security.UpdatePolicy(func(p *security.Policy) { p.HumanOnly = []string{"git_force_push"} })
	want := GateCheck{Refused: true, Description: "git force push (rewrites remote history)",
		Reason: "BLOCKED (human-only): git force push (rewrites remote history). This command cannot be a gate."}
	if got := CheckGateCommand("git push --force origin main", true, false, ""); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	security.ResetPolicy()
	if got := CheckGateCommand("git push --force origin main", true, false, ""); !got.Dangerous || got.Refused {
		t.Fatalf("without the raise, the rule needs only a confirm: %+v", got)
	}
}

func TestCheckGateCommandFloorOrder(t *testing.T) {
	got := CheckGateCommand("echo pw | sudo -S systemctl restart tether", true, false, "")
	want := GateCheck{Refused: true, Reason: "sudo with a password on stdin cannot be a gate."}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// TestCheckGateCommandWorkdir: the check resolves a relative target from the work folder.
func TestCheckGateCommandWorkdir(t *testing.T) {
	t.Cleanup(security.ResetPolicy)
	security.UpdatePolicy(func(p *security.Policy) { p.ProtectedPaths = security.ProtectedPaths("/home/d/.tether", "/home/d") })
	for _, c := range []struct{ cmd, desc string }{
		{"echo x >> ../.bashrc", "write to protected path /home/d/.bashrc"},
		{"cp a ../.tether/skills/x/SKILL.md", "write to protected path /home/d/.tether/skills/"},
	} {
		want := GateCheck{Dangerous: true, Description: c.desc,
			Reason: "⚠️ This gate matches a dangerous pattern: " + c.desc +
				". The gate runs before each judge call, with no approval prompt. Add it?"}
		if got := CheckGateCommand(c.cmd, true, false, "/home/d/proj"); got != want {
			t.Errorf("%q: got %+v, want %+v", c.cmd, got, want)
		}
		if got := CheckGateCommand(c.cmd, true, false, ""); got != (GateCheck{}) {
			t.Errorf("%q with no work folder: got %+v, want the result of today", c.cmd, got)
		}
	}
}

// Each spelling of inline code needs the confirm step, and a script file needs none.
func TestGateCommandInlineCode(t *testing.T) {
	for _, c := range []struct{ cmd, desc string }{
		{"python3 -c 'print(1)'", "script execution via -e/-c flag"},
		{"python3 -u -c 'print(1)'", "script execution via -e/-c flag"},
		{"python3 - <<EOF\nprint(1)\nEOF", "script execution via -e/-c flag"},
		{"bash -x -c 'go test ./...'", "shell command via -c/-lc flag"},
	} {
		if got := CheckGateCommand(c.cmd, true, false, ""); !got.Dangerous || got.Refused || got.Description != c.desc {
			t.Errorf("%q: %+v", c.cmd, got)
		}
	}
	for _, cmd := range []string{"python3 run.py", "python3 -mpytest", "bash build.sh"} {
		if got := CheckGateCommand(cmd, true, false, ""); got != (GateCheck{}) {
			t.Errorf("%q: %+v", cmd, got)
		}
	}
}
