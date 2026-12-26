package security

// The values of ApprovalRequest.JobCard.
const (
	// JobCardScript is the card that binds a cron job to a script.
	JobCardScript = "script"
	// JobCardDraft is the card that removes the draft-only limit of a cron job.
	JobCardDraft = "draft"
	// JobCardTarget is the card that sets a delivery target of a cron job in another chat.
	JobCardTarget = "target"
)

// TypedApproveAnswers reports whether a typed approve, such as /approve, can answer a request.
// all is true for "/approve all". Each UI calls it, so the rule has one copy. A tap-only
// request needs a tap on its card. A human-only request needs its own answer, so "all" does
// not answer it. A deny is not an approve: it answers each request.
func TypedApproveAnswers(humanOnly, tapOnly, all bool) bool {
	return !tapOnly && !(humanOnly && all)
}
