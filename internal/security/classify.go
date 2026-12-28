package security

import "slices"

// Stage is the class of a command in the approval gate. The stages come in the order of the
// checks of Gate.Check.
type Stage int

const (
	// StageSafe is a command that the gate read and that matches no rule.
	StageSafe Stage = iota
	// StageFloor is a command that the hardline list, the sudo guard, or the gateway self-stop
	// rules block.
	StageFloor
	// StageHumanOnly is a command that only a present owner can approve.
	StageHumanOnly
	// StageUnread is a command that the gate could not read in full.
	StageUnread
	// StageDangerous is a command that matches a dangerous rule.
	StageDangerous
)

// ClassifyOpts holds the facts of the caller that change the floor.
type ClassifyOpts struct {
	// InGateway is true when the command runs in the gateway process.
	InGateway bool
	// SudoSet is true when SUDO_PASSWORD is set, so sudo -S is allowed.
	SudoSet bool
	// Cron is true for a cron run or a child of a cron run.
	Cron bool
	// Workdir is the work folder of the command for the target rule. "" means not known.
	Workdir string
	// RelativeUnknown handles each relative word as a word that cannot be resolved.
	RelativeUnknown bool
}

// Class is the result of Classify.
type Class struct {
	Stage Stage
	// Patterns holds the one rule that decided for StageFloor and StageHumanOnly. It holds the
	// full list of dangerous rules for StageUnread (it can be empty) and StageDangerous.
	Patterns []Pattern
	// Parsed is the one reading of the command.
	Parsed Parsed
	// FloorErr is the block error for StageFloor.
	FloorErr error
}

// Classify reads cmd one time and returns its stage. The order is the floor, the human-only
// rules, the unread command, the dangerous rules, and safe.
func Classify(cmd string, o ClassifyOpts) Class {
	parsed := limitTargetWords(ReadCommand(cmd))
	c := Class{Parsed: parsed}
	if pat, _, err := floorBlock(cmd, parsed, o.SudoSet, o.InGateway && !o.Cron); err != nil {
		c.Stage, c.Patterns, c.FloorErr = StageFloor, []Pattern{pat}, err
		return c
	}
	pats := MatchAllDangerousIn(cmd, parsed, TargetOpts{Workdir: o.Workdir, RelativeUnknown: o.RelativeUnknown})
	pats = append(pats, parsedRules(parsed, pats)...)
	if pat, ok := MatchHumanOnlyParsed(cmd, parsed); ok {
		c.Stage, c.Patterns = StageHumanOnly, []Pattern{pat}
		return c
	}
	if pat, ok := firstRaised(pats); ok {
		c.Stage, c.Patterns = StageHumanOnly, []Pattern{pat}
		return c
	}
	switch {
	case !parsed.Read:
		c.Stage, c.Patterns = StageUnread, pats
	case len(pats) > 0:
		c.Stage, c.Patterns = StageDangerous, pats
	}
	return c
}

// limitTargetWords marks a command with more than maxTargetWords words as not read, so the
// gate asks. The target rule must not test a list of words with no limit.
func limitTargetWords(p Parsed) Parsed {
	if !p.Read {
		return p
	}
	if targetWordCount(p) <= maxTargetWords {
		return p
	}
	p.Read, p.Why, p.CdOutsideMain, p.text = false, whyTooManyWords, true, ""
	p.ranText = nil
	p.Cmds = slices.Clone(p.Cmds)
	for i := range p.Cmds {
		p.Cmds[i].Data = false
	}
	return p
}

// targetWordCount returns the count of the words that the target rule tests in p.
func targetWordCount(p Parsed) int {
	n := len(p.inputs)
	for _, c := range p.Cmds {
		n += partWords(c)
	}
	return n
}

// floorBlock runs the floor in its order: the hardline list, the sudo guard, and the gateway
// self-stop rules. selfStop is true when the gateway self-stop rules apply. It returns the rule,
// the short label, and the block error. The error is nil when the floor allows the command.
// The hardline text has no write_file hint: the gate sets ApprovalRequest.Unread only after
// the floor, so no request reaches the floor with Unread set.
func floorBlock(cmd string, p Parsed, sudoPasswordSet, selfStop bool) (Pattern, string, error) {
	if pat, ok := MatchHardlineParsed(cmd, p); ok {
		return pat, "hardline: " + pat.Description, endBlock(ApprovalRequest{},
			"BLOCKED (hardline): %s. This command is on the unconditional blocklist. "+
				"No approval mode, cron setting, or earlier answer can allow it. "+
				"If you really need it, the user must run it in a terminal outside the agent.", pat.Description)
	}
	if MatchSudoStdin(cmd, sudoPasswordSet) {
		return Pattern{ID: sudoStdinRule}, "sudo -S", blocked("BLOCKED: sudo password guessing via stdin (sudo -S). " +
			"Do not pipe passwords to 'sudo -S'. Set SUDO_PASSWORD in the .env file " +
			"if the agent needs sudo, or run the sudo command in your own terminal.")
	}
	if selfStop {
		if pat, ok := MatchGatewaySelf(cmd); ok {
			return pat, "gateway self-stop", blocked("%s", GatewaySelfBlocked)
		}
	}
	return Pattern{}, "", nil
}
