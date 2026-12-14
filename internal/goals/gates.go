package goals

import (
	"fmt"
	"strings"
	"time"

	"github.com/dnwandana/tether-agent/internal/security"
)

// The limits of a quality gate, copied from Hermes. Each one is the fallback for a value of 0.
const (
	// GateTimeout is the run time limit of one gate run when no other value is set.
	GateTimeout = 300 * time.Second
	// GateMaxRetries is the number of failed runs before the goal pauses when no other value is set.
	GateMaxRetries = 3
	// GateOutputTail is the number of output chars that a gate run keeps when no other value is set.
	GateOutputTail = 3000
)

// GateCheck is the result of the check of a gate command when the owner adds it.
// Reason is plain text. The caller escapes it for its channel.
type GateCheck struct {
	Refused     bool
	Reason      string
	Dangerous   bool
	Description string
}

// CheckGateCommand checks cmd once, when the owner adds it as a gate. A gate
// runs before each judge call with no approval prompt. A hardline, self-stop,
// human-only, or unreadable command is refused, and a dangerous command needs a
// confirm. The order of the checks is the order of the approval gate: the floor (hardline,
// sudo guard, gateway self-stop), human-only, unreadable, and dangerous. workdir is the
// folder in which the gate runs. A relative path resolves from it; "" leaves a relative
// path unknown.
func CheckGateCommand(cmd string, inGateway, sudoPasswordSet bool, workdir string) GateCheck {
	c := security.Classify(cmd, security.ClassifyOpts{InGateway: inGateway, SudoSet: sudoPasswordSet, Workdir: workdir})
	switch c.Stage {
	case security.StageFloor:
		p := c.Patterns[0]
		switch {
		case p.ID == "sudo_stdin":
			return GateCheck{Refused: true, Reason: "sudo with a password on stdin cannot be a gate."}
		case strings.HasPrefix(p.ID, "gateway_self_"):
			return GateCheck{Refused: true, Description: p.Description,
				Reason: "BLOCKED: " + p.Description + ". This command cannot be a gate."}
		}
		return GateCheck{Refused: true, Description: p.Description,
			Reason: "BLOCKED (hardline): " + p.Description + ". This command cannot be a gate."}
	case security.StageHumanOnly:
		return humanOnlyRefusal(c.Patterns[0].Description)
	case security.StageUnread:
		desc := "could not read the command: " + c.Parsed.Why
		return GateCheck{Refused: true, Description: desc,
			Reason: "BLOCKED: " + desc + ". This command cannot be a gate."}
	case security.StageDangerous:
		d := c.Patterns[0].Description
		return GateCheck{Dangerous: true, Description: d,
			Reason: "⚠️ This gate matches a dangerous pattern: " + d +
				". The gate runs before each judge call, with no approval prompt. Add it?"}
	}
	return GateCheck{}
}

// humanOnlyRefusal returns the refusal of a human-only gate command.
func humanOnlyRefusal(desc string) GateCheck {
	return GateCheck{Refused: true, Description: desc,
		Reason: "BLOCKED (human-only): " + desc + ". This command cannot be a gate."}
}

// AddGate appends a gate for cmd and returns its 1-based number. An empty
// command adds nothing and returns 0. The epoch stays, so a queued
// continuation stays valid.
func (st *State) AddGate(cmd string) int {
	return st.AddGateWith(cmd, 0, 0)
}

// AddGateWith appends a gate for cmd with the given time limit in seconds and retry count.
// A value of 0 or less uses GateTimeout or GateMaxRetries. It returns the 1-based number of
// the gate, or 0 for an empty command.
func (st *State) AddGateWith(cmd string, timeoutS, maxRetries int) int {
	cmd = strings.TrimSpace(cmd)
	if cmd == "" {
		return 0
	}
	if timeoutS <= 0 {
		timeoutS = int(GateTimeout / time.Second)
	}
	if maxRetries <= 0 {
		maxRetries = GateMaxRetries
	}
	st.Gates = append(st.Gates, Gate{
		Command:        cmd,
		TimeoutSeconds: timeoutS,
		MaxRetries:     maxRetries,
	})
	return len(st.Gates)
}

// RemoveGate removes the gate with the 1-based number n and returns it.
func (st *State) RemoveGate(n int) (Gate, error) {
	if n < 1 || n > len(st.Gates) {
		return Gate{}, fmt.Errorf("index out of range (1..%d)", len(st.Gates))
	}
	g := st.Gates[n-1]
	st.Gates = append(st.Gates[:n-1], st.Gates[n:]...)
	return g, nil
}

// ClearGates removes all gates.
func (st *State) ClearGates() {
	st.Gates = nil
}

// RenderGates returns the gate list as plain text, one line for each gate,
// like Hermes render_gates. A gate that has not run yet shows no result.
func RenderGates(gates []Gate) string {
	if len(gates) == 0 {
		return "(no quality gates — use /goal gate add <command> to require one)"
	}
	lines := make([]string, 0, len(gates))
	for i, g := range gates {
		status := ""
		if g.LastExitCode != nil {
			if code := *g.LastExitCode; code == 0 {
				status = " ✓ passing"
			} else {
				status = fmt.Sprintf(" ✗ failing (exit %d, attempt %d/%d)", code, g.Attempts, g.MaxRetries)
			}
		}
		lines = append(lines, fmt.Sprintf("- %d. $ %s%s", i+1, g.Command, status))
	}
	return strings.Join(lines, "\n")
}
