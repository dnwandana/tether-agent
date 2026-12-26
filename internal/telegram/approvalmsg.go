package telegram

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/security"
)

// approvalHeader is the first line of an approval message after the answer. Title is
// bold. Detail follows a middle dot, and an empty Detail has no dot.
type approvalHeader struct{ Emoji, Title, Detail string }

// splitHeader cuts a result text into the emoji, the bold title, and the detail after the
// first " · ". A text with no " · " has no detail.
func splitHeader(s string) approvalHeader {
	emoji, rest, _ := strings.Cut(s, " ")
	title, detail, _ := strings.Cut(rest, " · ")
	return approvalHeader{emoji, title, detail}
}

// headerFor returns the header for the answer s. A timeout names the wait in whole
// minutes when timeout is above zero.
func headerFor(s security.Scope, timeout time.Duration) approvalHeader {
	return splitHeader(gateway.CardResultHeader(gateway.CardResult{Kind: "approval", Scope: string(s), Wait: timeout}))
}

// resultHeader returns the header after the answer s. The kind comes from
// gateway.CardKind and selects the titles of the card.
func resultHeader(kind string, s security.Scope, timeout time.Duration) approvalHeader {
	return splitHeader(gateway.CardResultHeader(gateway.CardResult{Kind: kind, Scope: string(s), Wait: timeout}))
}

// stoppedHeader returns the header of a prompt that the stop of the turn ended. It has its
// own text and is not a deny.
func stoppedHeader() approvalHeader {
	return splitHeader(gateway.CardResultHeader(gateway.CardResult{Stopped: true}))
}

// approvalKeyboard returns the buttons of the approval prompt id: "❌ Deny" alone on the
// first row, and the permitted allow answers on the second row. NoAlways of req removes
// "✅ Always". NoSession keeps only "✅ Once". A pin request has only "✅ Allow this program".
// A script card has only "✅ Allow this script", and a draft card and a target card have only
// "✅ Allow". Each has the answer once, after "❌ Deny" alone on the first row. A request with
// findings has "✅ Send redacted" first on the second row.
func approvalKeyboard(id string, req security.ApprovalRequest) *InlineKeyboardMarkup {
	btn := func(text, arg string) InlineKeyboardButton {
		return InlineKeyboardButton{Text: text, CallbackData: callbackData(approvalPrefix, id, arg)}
	}
	if req.PinName != "" {
		return &InlineKeyboardMarkup{InlineKeyboard: [][]InlineKeyboardButton{
			{btn("❌ Deny", "deny")}, {btn("✅ Allow this program", "once")}}}
	}
	switch req.JobCard {
	case security.JobCardScript:
		return &InlineKeyboardMarkup{InlineKeyboard: [][]InlineKeyboardButton{
			{btn("❌ Deny", "deny")}, {btn("✅ Allow this script", "once")}}}
	case security.JobCardDraft, security.JobCardTarget:
		return &InlineKeyboardMarkup{InlineKeyboard: [][]InlineKeyboardButton{
			{btn("❌ Deny", "deny")}, {btn("✅ Allow", "once")}}}
	}
	var allow []InlineKeyboardButton
	if len(req.Findings) > 0 {
		allow = append(allow, btn("✅ Send redacted", "r"))
	}
	allow = append(allow, btn("✅ Once", "once"))
	if !req.NoSession {
		allow = append(allow, btn("✅ Session", "session"))
		if !req.NoAlways {
			allow = append(allow, btn("✅ Always", "always"))
		}
	}
	return &InlineKeyboardMarkup{InlineKeyboard: [][]InlineKeyboardButton{{btn("❌ Deny", "deny")}, allow}}
}

// format returns the header with title between the marks open and close. esc
// escapes the title and the detail.
func (h approvalHeader) format(mark string, esc func(string) string) string {
	s := h.Emoji + " " + mark + esc(h.Title) + mark
	if h.Detail != "" {
		s += " · " + esc(h.Detail)
	}
	return s
}

// markdown returns the header in common Markdown, for the /approve and /deny replies.
func (h approvalHeader) markdown() string {
	return h.format("**", func(s string) string { return s })
}

// mdv2 returns the header in MarkdownV2.
func (h approvalHeader) mdv2() string {
	return h.format("*", escapeMDV2)
}

// plain returns the header with no markup, for the button pop-up and the plain fallback.
func (h approvalHeader) plain() string {
	return h.format("", func(s string) string { return s })
}

// escapePre escapes s for a MarkdownV2 pre block or code span: only "\" and "`".
func escapePre(s string) string {
	var b strings.Builder
	b.Grow(len(s) + len(s)/8)
	for _, r := range s {
		if r == '\\' || r == '`' {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// findingItems returns the labels of f without the outer brackets, joined with ", ".
func findingItems(f []security.Finding) string {
	items := make([]string, len(f))
	for i, x := range f {
		items[i] = strings.TrimSuffix(strings.TrimPrefix(x.Label, "["), "]")
	}
	return strings.Join(items, ", ")
}

// cutNote is the line that tells the owner that the card shows a part of the text.
const cutNote = "The card shows a part. The full text is in the file above."

// moreLine returns the last line of a cut command.
func moreLine(n int) string { return fmt.Sprintf("… (+%d lines)", n) }

// fitLines splits cmd into lines and returns the lines that fit in budget UTF-16 units.
// A line costs UTF16Len(esc(line)) + perLine. The kept text also stays within
// maxCommandPreview runes. When lines do not fit, the last returned line is moreLine with
// the number of lines that it left out. When the first line does not fit, it cuts that
// line at a rune and adds "…". The result cut is false only when lines holds each line
// of cmd.
func fitLines(cmd string, esc func(string) string, perLine, budget int) (lines []string, cut bool) {
	lines = strings.Split(strings.TrimRight(cmd, "\n"), "\n")
	cost := func(s string) int { return UTF16Len(esc(s)) + perLine }
	used, runes, k := 0, 0, 0
	for k < len(lines) {
		c, r := cost(lines[k]), utf8.RuneCountInString(lines[k])+1
		if used+c > budget || runes+r > maxCommandPreview+1 {
			break
		}
		used, runes, k = used+c, runes+r, k+1
	}
	if k == len(lines) {
		return lines, false
	}
	// Make room for the marker line.
	for k > 0 && used+cost(moreLine(len(lines)-k)) > budget {
		k--
		used -= cost(lines[k])
	}
	if k > 0 {
		return append(lines[:k:k], moreLine(len(lines)-k)), true
	}
	room := budget
	var tail []string
	if len(lines) > 1 {
		tail = []string{moreLine(len(lines) - 1)}
		room -= cost(tail[0])
	}
	rs := []rune(lines[0])
	n := min(len(rs), maxCommandPreview-1)
	for n > 0 && cost(string(rs[:n])+"…") > room {
		n--
	}
	return append([]string{string(rs[:n]) + "…"}, tail...), true
}

// promptHeader returns the first line of the approval prompt as MarkdownV2 and as plain text.
func promptHeader(req security.ApprovalRequest) (mdv2, plain string) {
	switch {
	case req.HumanOnly:
		return "🔒 *Human\\-only action*", "🔒 Human-only action"
	case req.Class == "send":
		return "📤 *Send on your behalf?*", "📤 Send on your behalf?"
	}
	return "🛡 *Approval needed*", "🛡 Approval needed"
}

// The lines of the block notice of auto mode.
const (
	blockNoticeTitle = "Auto mode blocked a command"
	blockNoticeHint  = "The agent goes on with the other steps. To permit this command, send a message that names it."
	blockNoticeMore  = "More blocks can follow. Send /approvals log for the list."
)

// buildBlockNotice returns the notice of one block of auto mode as MarkdownV2 and as plain
// text. The reason is one block quotation line, and the command is one code span.
func buildBlockNotice(n security.AutoBlock) (mdv2, plain string) {
	reason := strings.Join(strings.Fields(security.ShowHidden(n.Reason)), " ")
	preview := strings.Join(strings.Fields(security.ShowHidden(n.Preview)), " ")
	childMD, childPlain := "", ""
	if n.Req.ChildName != "" {
		child := "(from subagent " + n.Req.ChildName + ")"
		childMD = " " + escapeMDV2(child)
		childPlain = " " + child
	}
	md := []string{
		"🚫 *" + blockNoticeTitle + "*" + childMD,
		">Reason: " + escapeMDV2(reason),
		"`" + escapePre(preview) + "`",
		"_" + escapeMDV2(blockNoticeHint) + "_",
	}
	pl := []string{
		"🚫 " + blockNoticeTitle + childPlain,
		"Reason: " + reason,
		preview,
		blockNoticeHint,
	}
	if n.Last {
		md = append(md, escapeMDV2(blockNoticeMore))
		pl = append(pl, blockNoticeMore)
	}
	return cutMarkdownV2(strings.Join(md, "\n"), maxMessageLen),
		cutUTF16(strings.Join(pl, "\n"), maxMessageLen)
}

// buildApprovalPrompt returns the approval prompt as MarkdownV2 and as plain text. The
// command is cut first, so the timeout line stays. cut is true when the prompt shows a
// part of the command. A cut prompt has the line cutNote after the code block.
func buildApprovalPrompt(req security.ApprovalRequest, timeout time.Duration) (mdv2, plain string, cut bool) {
	if req.PinName != "" {
		return buildPinPrompt(req, timeout)
	}
	pattern := security.ShowHidden(gateway.ApprovalFlagged(req))
	hdMD, hdPlain := promptHeader(req)
	child := ""
	if req.ChildName != "" {
		child = "(from subagent " + req.ChildName + ")"
	}
	wait := ""
	if timeout > 0 {
		wait = formatWait(timeout)
	}

	var head strings.Builder
	head.WriteString(hdMD)
	head.WriteString("\n")
	if req.Summary != "" {
		head.WriteString(escapeMDV2(req.Summary))
		head.WriteString("\n")
	}
	head.WriteString("_Flagged: ")
	head.WriteString(escapeMDV2(pattern))
	head.WriteString("_")
	if child != "" {
		head.WriteString(" ")
		head.WriteString(escapeMDV2(child))
	}
	secretLines := gateway.ApprovalSecretLines(req)
	for i := range secretLines {
		secretLines[i] = security.ShowHidden(secretLines[i])
		head.WriteString("\n")
		head.WriteString(escapeMDV2(secretLines[i]))
	}
	head.WriteString("\n```\n")
	found := ""
	tailEnd := ""
	if len(req.Findings) > 0 {
		found = "⚠️ Found: " + findingItems(req.Findings)
		tailEnd += "\n" + escapeMDV2(found)
	}
	if wait != "" {
		tailEnd += "\n_No answer in " + escapeMDV2(wait) + " \\= deny\\._"
	}
	tail := "\n```" + tailEnd

	text := security.ShowHidden(req.Command)
	budget := maxMessageLen - UTF16Len(head.String()) - UTF16Len(tail)
	lines, cut := fitLines(text, escapePre, 1, budget)
	if cut {
		// The note is one more line after the code block, so the text gets less room.
		note := "\n" + escapeMDV2(cutNote)
		lines, _ = fitLines(text, escapePre, 1, budget-UTF16Len(note))
		tail = "\n```" + note + tailEnd
	}
	esc := make([]string, len(lines))
	for i, l := range lines {
		esc[i] = escapePre(l)
	}
	mdv2 = head.String() + strings.Join(esc, "\n") + tail

	parts := []string{hdPlain}
	if req.Summary != "" {
		parts = append(parts, req.Summary)
	}
	flagged := "Flagged: " + pattern
	if child != "" {
		flagged += " " + child
	}
	parts = append(parts, flagged)
	parts = append(parts, secretLines...)
	parts = append(parts, lines...)
	if cut {
		parts = append(parts, cutNote)
	}
	if found != "" {
		parts = append(parts, found)
	}
	if wait != "" {
		parts = append(parts, "No answer in "+wait+" = deny.")
	}
	return mdv2, cutUTF16(strings.Join(parts, "\n"), maxMessageLen), cut
}

// buildPinPrompt returns the prompt of a pin request as MarkdownV2 and as plain text.
// cut is true when the prompt shows a part of the command.
func buildPinPrompt(req security.ApprovalRequest, timeout time.Duration) (mdv2, plain string, cut bool) {
	question := security.ShowHidden(gateway.PinQuestion(req))
	path := security.ShowHidden(req.PinPath)
	hash := gateway.ShortHash(req.PinHash)
	path2 := security.ShowHidden(req.PinPath2)
	hash2 := gateway.ShortHash(req.PinHash2)
	child := ""
	if req.ChildName != "" {
		child = "(from subagent " + req.ChildName + ")"
	}
	var head strings.Builder
	head.WriteString("🔑 *")
	head.WriteString(escapeMDV2(strings.TrimPrefix(question, "🔑 ")))
	head.WriteString("*")
	if child != "" {
		head.WriteString(" ")
		head.WriteString(escapeMDV2(child))
	}
	head.WriteString("\n`")
	head.WriteString(escapePre(path))
	head.WriteString("`\nsha256 ")
	head.WriteString(escapeMDV2(hash))
	if req.PinPath2 != "" {
		head.WriteString("\nIt runs with this interpreter:\n`")
		head.WriteString(escapePre(path2))
		head.WriteString("`\nsha256 ")
		head.WriteString(escapeMDV2(hash2))
	}
	head.WriteString("\nCommand:\n```\n")
	tailEnd := ""
	wait := ""
	if timeout > 0 {
		wait = formatWait(timeout)
		tailEnd = "\n_No answer in " + escapeMDV2(wait) + " \\= deny\\._"
	}
	tail := "\n```" + tailEnd
	text := security.ShowHidden(req.Command)
	budget := maxMessageLen - UTF16Len(head.String()) - UTF16Len(tail)
	lines, cut := fitLines(text, escapePre, 1, budget)
	if cut {
		// The note is one more line after the code block, so the text gets less room.
		note := "\n" + escapeMDV2(cutNote)
		lines, _ = fitLines(text, escapePre, 1, budget-UTF16Len(note))
		tail = "\n```" + note + tailEnd
	}
	esc := make([]string, len(lines))
	for i, l := range lines {
		esc[i] = escapePre(l)
	}
	mdv2 = head.String() + strings.Join(esc, "\n") + tail

	first := question
	if child != "" {
		first += " " + child
	}
	parts := []string{first, path, "sha256 " + hash}
	if req.PinPath2 != "" {
		parts = append(parts, "It runs with this interpreter:", path2, "sha256 "+hash2)
	}
	parts = append(parts, "Command: "+strings.Join(lines, "\n"))
	if cut {
		parts = append(parts, cutNote)
	}
	if wait != "" {
		parts = append(parts, "No answer in "+wait+" = deny.")
	}
	return mdv2, cutUTF16(strings.Join(parts, "\n"), maxMessageLen), cut
}

// buildApprovalResult returns the approval message after the answer. full has the header,
// the summary, and the command in a closed expandable quote. short has only the header and
// the summary. plain is short with no markup.
func buildApprovalResult(h approvalHeader, req security.ApprovalRequest) (full, short, plain string) {
	sumMD, sumPlain := escapeMDV2(req.Summary), req.Summary
	if req.PinName != "" {
		path := security.ShowHidden(req.PinPath)
		sumMD = escapeMDV2(req.PinName) + ": `" + escapePre(path) + "`"
		sumPlain = req.PinName + ": " + path
	} else if req.Summary == "" {
		_, line, more := req.FallbackParts()
		pattern := security.ShowHidden(gateway.ApprovalSubject(req))
		sumMD, sumPlain = escapeMDV2(pattern), pattern
		if line != "" {
			sumMD += ": `" + escapePre(line) + "`"
			sumPlain += ": " + line
		}
		if more > 0 {
			n := fmt.Sprintf("(+%d lines)", more)
			sumMD += " " + escapeMDV2(n)
			sumPlain += " " + n
		}
	}
	short = h.mdv2() + "\n" + sumMD

	// Each line costs ">" and "\n". The budget also keeps room for the "\n" after
	// short, the "**" of the first line, and the final "||".
	lines, _ := fitLines(security.ShowHidden(req.Command), escapeMDV2, 2, maxMessageLen-UTF16Len(short)-1-4)
	var b strings.Builder
	b.WriteString(short)
	for i, l := range lines {
		if i == 0 {
			b.WriteString("\n**>")
		} else {
			b.WriteString("\n>")
		}
		b.WriteString(escapeMDV2(l))
	}
	b.WriteString("||")
	return b.String(), short, cutUTF16(h.plain()+"\n"+sumPlain, maxMessageLen)
}
