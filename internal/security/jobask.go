package security

import (
	"context"
	"fmt"
)

// The tool, the rules, and the descriptions of the cards of the cronjob tool.
const (
	toolCronJob       = "cronjob"
	ruleCronScript    = "cron_script_binding"
	ruleCronDraft     = "cron_draft_clear"
	ruleCronTarget    = "cron_deliver_target"
	descCronScript    = "schedule a script that runs with no approval"
	descCronDraftFree = "remove the draft-only limit of a job"
	descCronTarget    = "deliver the output of a job to another chat"
)

// AskJobChange asks the owner to allow the agent to bind a job to a script, to remove the
// draft-only limit of a job, or to deliver the output of a job to another chat. req.JobCard
// selects the card. The answers are allow and deny. The request is tap-only, so a typed approve
// does not answer the card. It writes one log row and never reads or writes a grant. A value of
// req.JobCard that is not known gives an error and no prompt.
func (g *Gate) AskJobChange(ctx context.Context, req ApprovalRequest, p Prompter) (bool, error) {
	switch req.JobCard {
	case JobCardScript:
		req.PatternID, req.Description = ruleCronScript, descCronScript
	case JobCardDraft:
		req.PatternID, req.Description = ruleCronDraft, descCronDraftFree
	case JobCardTarget:
		req.PatternID, req.Description = ruleCronTarget, descCronTarget
	default:
		return false, fmt.Errorf("security: unknown job card %q", req.JobCard)
	}
	req.Tool = toolCronJob
	req.NoAlways, req.NoSession, req.TapOnly = true, true, true
	out := g.askOwner(ctx, req, p, askPolicy{maxScope: ScopeOnce, preCheck: func() (Scope, bool) {
		if !req.Member {
			return ScopeDeny, false
		}
		g.record(ctx, req, DecisionBlocked, sourceMember, "")
		return ScopeDeny, true
	}})
	switch out.reason {
	case askNoPrompter:
		return false, ErrNoPrompter
	case askScriptDenied, askStopped:
		return false, out.err
	case askAllowed:
		return true, nil
	}
	return false, nil
}
