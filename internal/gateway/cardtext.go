package gateway

import (
	"strconv"
	"time"

	"github.com/dnwandana/tether-agent/internal/security"
)

// CardResult describes the answer of an approval card, a pin card, a send card, or a job card.
type CardResult struct {
	// Kind is "approval", "pin", "send", "script", or "draft".
	Kind string
	// Scope is "deny", "once", "session", "always", "redacted", or "timeout".
	Scope string
	// Wait is the time that the card waited. It names the wait of a timeout.
	Wait time.Duration
	// Stopped is true when the turn stopped before an answer came.
	Stopped bool
}

// CardResultHeader returns the result header of r. Telegram, the CLI, and the dashboard
// show this one text. A stopped turn has its own text and never shows the deny text.
func CardResultHeader(r CardResult) string {
	if r.Stopped {
		return "⏹ No answer · the turn stopped"
	}
	if noun := cardNoun(r.Kind); noun != "" {
		switch r.Scope {
		case "once", "session", "always", "redacted":
			return "✅ " + noun + " allowed"
		case "timeout":
			return "⌛ " + noun + " denied · no answer" + cardWait(r.Wait)
		}
		return "❌ " + noun + " denied"
	}
	switch r.Scope {
	case "once":
		return "✅ Approval allowed · once"
	case "session":
		return "✅ Approval allowed · this session"
	case "always":
		return "✅ Approval allowed · always"
	case "redacted":
		return "✅ Sent redacted"
	case "timeout":
		return "⌛ Approval denied · no answer" + cardWait(r.Wait)
	}
	return "❌ Approval denied"
}

// cardNoun returns the noun of the result header for a pin card, a script card, or a draft
// card. Each other kind returns "".
func cardNoun(kind string) string {
	switch kind {
	case "pin":
		return "Program"
	case "script":
		return "Script"
	case "draft":
		return "Change"
	}
	return ""
}

// CardKind returns the kind of the card of req: "pin" for a pin request, "script" for a script
// card, "draft" for a draft card and for a target card, and "approval" for each other request.
// Each renderer selects its texts with it. A target card has the buttons and the noun of a
// draft card, so it has no kind of its own.
func CardKind(req security.ApprovalRequest) string {
	switch {
	case req.PinName != "":
		return "pin"
	case req.JobCard == security.JobCardScript:
		return "script"
	case req.JobCard == security.JobCardDraft, req.JobCard == security.JobCardTarget:
		return "draft"
	}
	return "approval"
}

// cardWait returns " in N min", or " in N s" under one minute. A wait of 0 or less gives "".
func cardWait(d time.Duration) string {
	switch {
	case d <= 0:
		return ""
	case d < time.Minute:
		return " in " + strconv.Itoa(int(d/time.Second)) + " s"
	}
	return " in " + strconv.Itoa(int(d/time.Minute)) + " min"
}
