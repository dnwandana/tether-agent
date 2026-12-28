package security

import (
	"context"
	"slices"
	"unicode/utf8"
)

// CheckScript returns nil when the script in req.Command may run. It asks one
// time for each script with the rule ScriptPatternID. A literal match of a
// danger rule makes the gate ask each time. A human-only match asks each time in each mode. In a
// cron run, each script follows approvals.cron_mode. A script never reads or writes
// approval_grants. A member request reads no earlier answer and saves none. A script is Python,
// so the gate does not read it as a shell command. A script that names a protected path asks
// each time, and the card names the path. In an auto chat, a script with a literal core match
// asks each time with the answer Once only, a script with a literal match of a check rule or of
// a protected rule that is not core goes to the check model, and each other script runs. A
// member request ignores an auto chat. In an auto chat, after the run read outside content
// (req.Outside), a rule that only says that a script runs is a check rule too, and a script with
// no rule goes to the check model with the rule of execute_code. After the run read outside
// content, a script that names a skill or a memory file has a core match. The judge gets the
// script with a label in place of each known secret.
func (g *Gate) CheckScript(ctx context.Context, req ApprovalRequest, p Prompter) error {
	if rule, _, err := g.floorRule(req, g.SudoPasswordSet, Parsed{}); err != nil {
		req.PatternID = rule
		g.record(ctx, req, DecisionBlocked, sourceHardline, "")
		return err
	}
	pats := mentionHits(req.Command, nil, currentPolicy())
	for _, pat := range MatchAllDangerousParsed(req.Command, Parsed{}) {
		if !slices.ContainsFunc(pats, func(p Pattern) bool { return p.ID == pat.ID }) {
			pats = append(pats, pat)
		}
	}
	req.PatternID, req.Description, req.NoAlways = ScriptPatternID, scriptDescription, true
	if pat, ok := humanOnlyScript(req.Command, pats); ok {
		req.PatternID = pat.ID
		req.Description = scriptDescription + " (" + pat.Description + ")"
		req.HumanOnly, req.NoSession = true, true
		return g.humanOnlyAsk(ctx, req, p)
	}
	// After the run read outside content, a script that names a skill or a memory file has a
	// core match. A script with a literal match already asks with the answer Once only.
	if req.Outside {
		for i := range pats {
			if IsProtectedPatternID(pats[i].ID) && !IsStateDBPatternID(pats[i].ID) {
				pats[i].Core = true
			}
		}
	}
	mode, offSource := g.liveMode(ctx, req)
	// auto is true for an owner request of an auto chat. liveMode gives no auto source to a
	// cron request.
	auto := fullSource(offSource)
	checks := autoCasePats(pats, req.Outside)
	core := false
	switch {
	case auto && g.Mode == "off":
		// approvals.mode: off is the choice of the owner for the full gate.
		mode, offSource = "off", sourceModeOff
	case auto && anyCore(pats):
		// A script with a literal core match keeps the card. Go on as in a guarded chat.
		mode, offSource, core = g.Mode, sourceModeOff, true
	case auto && len(checks) > 0:
		req.NoSession = true
		req.Description = scriptDescription + " (" + checks[0].Description + ")"
		return g.autoCheck(ctx, req, p, checks)
	case auto && req.Outside:
		// The run read outside content, and the script has no rule. The check model gets the
		// rule line of execute_code.
		req.NoSession = true
		return g.autoCheck(ctx, req, p, []Pattern{{ID: ScriptPatternID, Description: scriptDescription}})
	}
	if mode == "off" {
		g.record(ctx, req, DecisionAllowed, offSource, "")
		return nil
	}
	var pat Pattern
	literal := len(pats) > 0
	if literal {
		pat = pats[0]
		req.NoSession = true
		req.Description = scriptDescription + " (" + pat.Description + ")"
	} else {
		req.GrantKey = scriptGrantKey(req.Command)
		if !req.Member && g.sessionApproved(sessionOf(req), req.GrantKey) {
			g.record(ctx, req, DecisionAllowed, sourceGrant, "")
			return nil
		}
	}
	if req.Member || g.grantsOff.Load() {
		req.NoSession = true
	}
	if isCron(req) {
		if cronApproves(g.CronMode) {
			g.record(ctx, req, DecisionAllowed, sourceCronMode, "")
			return nil
		}
		g.record(ctx, req, DecisionBlocked, sourceCronMode, "")
		if literal {
			return endBlock(req, "BLOCKED: Command flagged as dangerous (%s) but cron jobs run without a user "+
				"present to approve it. Find an alternative approach that avoids this command. "+
				"To allow dangerous commands in cron jobs, set approvals.cron_mode: approve in config.yaml.",
				pat.Description)
		}
		return blocked("%s", cronScriptBlocked(g.ScriptsDir))
	}
	// A script with a protected literal match never goes to the judge, the same as a command.
	protected := literal && IsProtectedPatternID(pat.ID)
	if sj, ok := g.Judge.(ScriptJudge); ok && mode == "smart" && !protected && !core &&
		(!req.Member || g.smartMember(req.UserID)) && utf8.RuneCountInString(req.Command) <= g.scriptMax() {
		risky, err := sj.JudgeScript(ctx, g.Redactor.RedactExact(req.Command), req.Description, req.SessionID)
		if err != nil {
			g.logf("approval: the smart judge failed, so the gate asks the user", "pattern", ScriptPatternID, "err", err)
		}
		if err == nil && !risky {
			g.record(ctx, req, DecisionAllowed, sourceSmart, "")
			return nil
		}
	}
	return g.ask(ctx, req, p, nil)
}

// humanOnlyScript returns the first human-only rule of a script: a built-in script rule, else
// the first literal rule that the raise list names.
func humanOnlyScript(code string, pats []Pattern) (Pattern, bool) {
	if pat, ok := MatchHumanOnlyScript(code); ok {
		return pat, true
	}
	return firstRaised(pats)
}

// cronScriptBlocked returns the block text for a script with no literal match
// in a cron run. It names the scripts folder when scriptsDir is set.
func cronScriptBlocked(scriptsDir string) string {
	where := "the scripts folder of the data folder"
	if scriptsDir != "" {
		where = scriptsDir + "/"
	}
	return "BLOCKED: execute_code runs Python on the host, and cron jobs run without a user present to approve it. " +
		"Ask the user to move the code to a cron script in " + where + ", or to set approvals.cron_mode: approve in config.yaml. " +
		blockSentence
}

// scriptMax returns the longest script, in runes, that goes to the judge.
func (g *Gate) scriptMax() int {
	if g.SmartScriptMaxChars > 0 {
		return g.SmartScriptMaxChars
	}
	return SmartScriptMaxChars
}
