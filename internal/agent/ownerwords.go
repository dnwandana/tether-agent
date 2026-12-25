package agent

import (
	"regexp"
	"strings"

	"github.com/dnwandana/tether-agent/internal/ctxmgr"
)

// nowPrefixRe matches the time prefix of nowPrefixFormat.
var nowPrefixRe = regexp.MustCompile(`^\[now: \d{4}-\d{2}-\d{2} \d{2}:\d{2} [+-]\d{2}\] `)

// ownerWordsWholeSkip lists the starts of user rows that hold no owner words at all.
var ownerWordsWholeSkip = []string{
	"[Background delegation ",
	ResumeNote,
	"[Goal set]",
	"[Continuing toward your standing goal",
	LimitNote,
}

// ownerWordsCuts lists the markers that start a block that the program adds to the end of a
// user row: a compaction summary, a skill command, a cron skill block, and a document.
var ownerWordsCuts = []string{
	ctxmgr.SummaryPrefix,
	`[IMPORTANT: The user has invoked the "`,
	"[Skill: ",
	"[Content of ",
}

// OwnerWords returns the words that the owner typed, without the framing blocks that the
// program adds to a user message, also a restore note of /rollback.
func OwnerWords(text string) string {
	text = nowPrefixRe.ReplaceAllString(text, "")
	// A restore note of /rollback goes in front of the owner words. It ends at the first
	// "]\n\n". A text that starts with a system note and has no end holds no owner words.
	if strings.HasPrefix(text, RollbackNotePrefix) {
		i := strings.Index(text, rollbackNoteEnd)
		if i < 0 {
			return ""
		}
		text = text[i+len(rollbackNoteEnd):]
	}
	for _, p := range ownerWordsWholeSkip {
		if strings.HasPrefix(text, p) {
			return ""
		}
	}
	if i := strings.Index(text, ObservedHeader); i >= 0 {
		end := len(text)
		if j := strings.Index(text[i:], CurrentHeader); j >= 0 {
			end = i + j + len(CurrentHeader)
			if end < len(text) && text[end] == '\n' {
				end++
			}
		}
		text = text[:i] + text[end:]
	}
	text = nowPrefixRe.ReplaceAllString(text, "")
	for _, m := range ownerWordsCuts {
		if i := strings.Index(text, m); i >= 0 {
			text = text[:i]
		}
	}
	return strings.TrimSpace(text)
}
