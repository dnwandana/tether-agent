package ctxmgr

import (
	"strings"

	"github.com/dnwandana/tether-agent/internal/provider"
)

// minHeadings is the number of heading lines of a usable summary. One heading is not enough,
// because a script with a "# comment" line has the same form.
const minHeadings = 3

// UsableSummary reports whether text has the form of a compaction summary: minHeadings heading
// lines or more, in any language. The task list snapshot does not count.
func UsableSummary(text string) bool {
	count := 0
	for line := range strings.SplitSeq(StripTodoSnapshot(text), "\n") {
		if headingLine(line) {
			count++
			if count == minHeadings {
				return true
			}
		}
	}
	return false
}

// headingLine reports whether line is a Markdown heading, or a line that is fully bold with an
// optional colon after it.
func headingLine(line string) bool {
	rest := strings.TrimLeft(line, "#")
	if level := len(line) - len(rest); level >= 1 && level <= 6 {
		return (strings.HasPrefix(rest, " ") || strings.HasPrefix(rest, "\t")) && strings.TrimSpace(rest) != ""
	}
	bold := strings.TrimSuffix(strings.TrimSpace(line), ":")
	inner, ok := strings.CutPrefix(bold, "**")
	if !ok {
		return false
	}
	inner, ok = strings.CutSuffix(inner, "**")
	return ok && strings.TrimSpace(inner) != "" && !strings.Contains(inner, "**")
}

// summaryCause is the fixed text of one cause of a failed compaction. The user sees it.
type summaryCause string

func (c summaryCause) Error() string { return string(c) }

// The causes of a refused summary.
const (
	causeOutputLimit summaryCause = "the summary reached the output limit"
	causeBlocked     summaryCause = "the provider blocked the summary"
	causeEmpty       summaryCause = "the model sent an empty summary"
	causeNoHeadings  summaryCause = "the summary has no headings"
)

// checkSummary returns the trimmed summary text of res, or the summaryCause that refuses it.
// limit is the output limit of the call that gave res. A limit of 0 or less skips the check of
// the token count. The limit comes first, because a cut summary can also be empty.
func checkSummary(res provider.Result, limit int) (string, error) {
	text := strings.TrimSpace(res.Text)
	switch {
	case res.FinishReason == "length" || (limit > 0 && res.Usage.OutputTokens >= limit):
		return "", causeOutputLimit
	case res.FinishReason == "content_filter":
		return "", causeBlocked
	case text == "":
		return "", causeEmpty
	case !UsableSummary(text):
		return "", causeNoHeadings
	}
	return text, nil
}
