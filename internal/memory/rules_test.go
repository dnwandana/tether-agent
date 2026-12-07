package memory

import (
	"slices"
	"testing"
)

// refRules copies the conditions that the memory tool and the store used before RulesFor.
func refRules(source, target, action, to string, quoteOK, hasQuote bool) Rules {
	toFile := action == ActionMove && to == "file"
	var r Rules
	switch {
	case target == TargetRule && (source == SourceReview || source == SourceCron):
		r.Allowed = errRuleOwnerOnly
	case target == TargetRule && source == SourceTidy && !(action == ActionMove && to == "file"):
		r.Allowed = errRuleTidy
	case action == ActionMove && source == SourceCron:
		r.Allowed = errCronMove
	case action == ActionMove && to != "note" && to != "file":
		r.Allowed = errMoveTo
	}
	required := (source == SourceReview || source == SourceTidy) &&
		target == TargetUser && (action == "add" || action == "replace" || toFile)
	if source == SourceChat && target == TargetRule && (action == "add" || action == "replace" || toFile) {
		required = true
	}
	if source == SourceTidy && target == TargetRule && toFile {
		required = true
	}
	r.QuoteRequired = required
	r.QuoteOptional = source == SourceChat && hasQuote && action != "remove"
	r.SkipBlock = !(action == ActionAdd || action == ActionReplace) ||
		source == SourceOwner || (source == SourceChat && quoteOK)
	return r
}

func TestRulesFor(t *testing.T) {
	sources := []string{SourceChat, SourceReview, SourceTidy, SourceOwner, SourceCron, SourceExpiry}
	targets := []string{TargetMemory, TargetUser, TargetRule}
	actions := []string{ActionAdd, ActionReplace, ActionRemove, ActionMove, ActionArchive}
	tos := []string{"", "note", "file", "x"}
	bools := []bool{false, true}
	for _, source := range sources {
		for _, target := range targets {
			for _, action := range actions {
				for _, to := range tos {
					for _, quoteOK := range bools {
						for _, hasQuote := range bools {
							got := RulesFor(source, target, action, to, quoteOK, hasQuote)
							want := refRules(source, target, action, to, quoteOK, hasQuote)
							if got != want {
								t.Errorf("RulesFor(%q, %q, %q, %q, %v, %v) = %+v, want %+v",
									source, target, action, to, quoteOK, hasQuote, got, want)
							}
						}
					}
				}
			}
		}
	}

	for _, c := range []struct {
		source, target, action, to string
		want                       error
	}{
		{"cron", "rule", "move", "x", errRuleOwnerOnly},
		{"tidy", "rule", "archive", "", errRuleTidy},
		{"cron", "memory", "move", "x", errCronMove},
		{"chat", "memory", "move", "x", errMoveTo},
	} {
		if got := RulesFor(c.source, c.target, c.action, c.to, false, false).Allowed; got != c.want {
			t.Errorf("%s %s %s %s: %v, want %v", c.source, c.target, c.action, c.to, got, c.want)
		}
	}
	if got := RulesFor("owner", "rule", "add", "", false, false); got != (Rules{SkipBlock: true}) {
		t.Errorf("owner rule add: %+v", got)
	}
}

func TestArchiveRecordsMove(t *testing.T) {
	s, h := openHist(t, 2200, 1375, 1000)
	apply(t, s, Op{Action: ActionAdd, Target: TargetMemory, Content: "a1"})
	apply(t, s, Op{Action: ActionArchive, Target: TargetMemory, OldText: "a1", Source: SourceTidy})
	if n := noteOf(t, s, "archive-memory"); !slices.Equal(n.Entries, []string{"a1"}) {
		t.Fatalf("%+v", n)
	}
	if e := h.edits[1]; e.Action != "move" {
		t.Fatalf("%+v", e)
	}
	if got := applyErr(t, s, Op{Action: ActionArchive, Target: TargetMemory, Topic: "x", OldText: "a1", Source: SourceTidy}); got != errTidyTopic {
		t.Fatal(got)
	}
}
