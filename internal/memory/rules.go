package memory

import "errors"

// The refusal texts of the memory rules. The order of the rules in RulesFor is the order of
// these texts.
var (
	//lint:ignore ST1005 the text is a fixed message for the model with full sentences.
	errRuleOwnerOnly = errors.New("Owner rules come only from the owner's words in a chat turn.")
	//lint:ignore ST1005 the text is a fixed message for the model with full sentences.
	errRuleTidy = errors.New("In a memory tidy, a rule comes only from a move of an owner rule from a note.")
	//lint:ignore ST1005 the text is a fixed message for the model with full sentences.
	errCronMove = errors.New("A cron run cannot move memory entries.")
	errMoveTo   = errors.New(`to must be "note" or "file" for move`)
)

// Rules is the result of RulesFor: what a write may do and what the write must prove.
type Rules struct {
	// Allowed is nil, or the refusal of the write.
	Allowed error
	// QuoteRequired is true when the write needs a valid quote of the owner.
	QuoteRequired bool
	// QuoteOptional is true when a quote can lift the block check of the write.
	QuoteOptional bool
	// SkipBlock is true when the write does not check the list of blocked texts.
	SkipBlock bool
}

// RulesFor returns the rules for a write from source to target. The arguments to, quoteOK,
// and hasQuote are the "to" field of a move, the result of the quote check, and whether the
// write has a quote.
func RulesFor(source, target, action, to string, quoteOK, hasQuote bool) Rules {
	toFile := action == ActionMove && to == "file"
	writes := action == ActionAdd || action == ActionReplace || toFile
	var r Rules
	switch {
	case target == TargetRule && (source == SourceReview || source == SourceCron):
		r.Allowed = errRuleOwnerOnly
	case target == TargetRule && source == SourceTidy && !toFile:
		r.Allowed = errRuleTidy
	case action == ActionMove && source == SourceCron:
		r.Allowed = errCronMove
	case action == ActionMove && to != "note" && to != "file":
		r.Allowed = errMoveTo
	}
	r.QuoteRequired = ((source == SourceReview || source == SourceTidy) && target == TargetUser && writes) ||
		(source == SourceChat && target == TargetRule && writes) ||
		(source == SourceTidy && target == TargetRule && toFile)
	r.QuoteOptional = source == SourceChat && hasQuote && action != ActionRemove
	r.SkipBlock = (action != ActionAdd && action != ActionReplace) ||
		source == SourceOwner || (source == SourceChat && quoteOK)
	return r
}
