package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dnwandana/tether-agent/internal/learn"
	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/memory"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/skills"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// NoteProviderBusy is the notice before the first retry wait of more than 10 s in one model
// call. The values are the entry, the cause, and the wait in seconds.
const NoteProviderBusy = "⏳ `%s` is busy (%s). The next try is in %d s."

// NoteQuotaUsedUp is the notice of a used-up plan quota with a known reset time. The values
// are the entry, the reset time, the next entry, and the model of the next entry.
const NoteQuotaUsedUp = "⚠️ The quota of `%s` is used up. It resets at %s. Until then, the calls go to `%s` (`%s`)."

// NoteQuotaUnknown is the notice of a used-up plan quota with no known reset time. The values
// are the entry, the next entry, the model of the next entry, and the entry again.
const NoteQuotaUnknown = "⚠️ The quota of `%s` is used up. The reset time is not known. The calls go to `%s` (`%s`) until `%s` works again."

// NoteQuotaAlone is the reply of a turn when the quota is used up, no wait starts, and the
// reset time is known. The values are the entry and the reset time.
const NoteQuotaAlone = "⚠️ The quota of `%s` is used up. It resets at %s. Add a fallback entry to keep working until then."

// NoteQuotaAloneUnknown is NoteQuotaAlone with no known reset time. The value is the entry.
const NoteQuotaAloneUnknown = "⚠️ The quota of `%s` is used up. The reset time is not known. Add a fallback entry to keep working until then."

// noticeText returns the text of a chain notice, or "" when the notice has no text.
func noticeText(n provider.Notice, now time.Time) string {
	switch n.Kind {
	case provider.NoticeWait:
		return fmt.Sprintf(NoteProviderBusy, n.Entry, n.Cause, int(n.Wait.Round(time.Second)/time.Second))
	case provider.NoticeQuota:
		switch {
		case n.NextEntry == "":
			return ""
		case n.ResetAt.IsZero():
			return fmt.Sprintf(NoteQuotaUnknown, n.Entry, n.NextEntry, n.NextModel, n.Entry)
		}
		return fmt.Sprintf(NoteQuotaUsedUp, n.Entry, limitwait.ResetText(n.ResetAt, now), n.NextEntry, n.NextModel)
	}
	return ""
}

// LimitReply returns the reply of a turn that failed because of a limit or an account with no
// credit, when no wait starts. A reset time is in the zone of now. A member gets a fixed text
// with no account state. ok is false for a busy limit of an owner turn and for each other
// error, and then the reply keeps the raw error.
func LimitReply(err error, now time.Time, member bool) (text string, ok bool) {
	l, limited := provider.LimitOf(err)
	var noCredit string
	if !limited {
		var found bool
		if noCredit, found = provider.NoCreditOf(err); !found {
			return "", false
		}
	}
	switch {
	case member:
		return limitwait.TextMemberTurn, true
	case !limited:
		return limitwait.NoCreditText(noCredit), true
	case l.Busy:
		return "", false
	case l.ResetAt.IsZero():
		return fmt.Sprintf(NoteQuotaAloneUnknown, l.Entry), true
	}
	return fmt.Sprintf(NoteQuotaAlone, l.Entry, limitwait.ResetText(l.ResetAt, now)), true
}

// liveNotices reports whether the model calls of the turn send notices to the sink. A turn of
// a member sends none, so a pending quota notice waits for a turn of the owner.
func liveNotices(t Turn) bool {
	return t.Sink != nil && !t.Member && turnPolicyOf(&t, t.Session).chatCard
}

// withNotices returns ctx with a notify function that sends the chain notices to sink.
// It returns ctx unchanged when live is false.
func withNotices(ctx context.Context, live bool, sink Sink) context.Context {
	if !live {
		return ctx
	}
	return provider.WithNotify(ctx, func(n provider.Notice) {
		if s := noticeText(n, time.Now()); s != "" {
			sink.Notice(s)
		}
	})
}

// Notice is a change line or a card for the channel. A Notice with ID 0 has no row in the
// notices table, so the channel adds no buttons. The channel adds the buttons from the row.
type Notice struct {
	Text  string
	ID    int64
	Stamp string
	// Line marks an information line with no buttons. It goes out with no sound.
	Line bool
}

// NoticeStore saves a change card as a notices row.
type NoticeStore interface {
	Create(ctx context.Context, sessionKey, text string, items []learn.NoticeItem) (learn.Notice, error)
}

// The limits of a change card.
const (
	// cardMaxItems is the number of changes that one card shows.
	cardMaxItems = 10
	// cardWasMax is the number of runes of an old text that a card shows.
	cardWasMax = 300
)

// cardEscapes holds the characters that a backslash makes literal in a card. It has the
// same characters as markdownEscapes in internal/gateway/markdown.go and mdEscapes in
// internal/telegram/format.go. The agent cannot import gateway.
const cardEscapes = "\\*_`[]|~"

// cardEscape puts a backslash before each Markdown marker character of s.
func cardEscape(s string) string {
	if !strings.ContainsAny(s, cardEscapes) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if strings.IndexByte(cardEscapes, s[i]) >= 0 {
			b.WriteByte('\\')
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// cardSpan returns text as the content of a code span: one line, with each backtick
// written as an apostrophe. It cuts the text at max runes when max is above 0, and it marks
// the hidden runes. An empty text gives "".
func cardSpan(text string, max int) string {
	text = strings.Join(strings.Fields(strings.ReplaceAll(text, "`", "'")), " ")
	if max > 0 {
		if r := []rune(text); len(r) > max {
			text = string(r[:max]) + "…"
		}
	}
	return security.ShowHidden(text)
}

// cardHeader returns the first line of the card of one memory change.
func cardHeader(target, action string) string {
	switch target {
	case memory.TargetRule:
		switch action {
		case memory.ActionAdd, memory.ActionMove:
			return "📌 Rule saved"
		case memory.ActionRemove:
			return "📌 Rule removed"
		}
		return "📌 Rule changed"
	case memory.TargetUser:
		return "💾 User profile updated (" + action + ")"
	}
	if topic, ok := strings.CutPrefix(target, "note:"); ok {
		return "💾 Memory note updated (" + action + "): " + cardEscape(topic)
	}
	return "💾 Memory updated (" + action + ")"
}

// cardBlock returns the header line of one memory change, and the move line of a move to a
// note.
func cardBlock(e memory.Edit) []string {
	if e.Action == memory.ActionMove {
		if topic, ok := strings.CutPrefix(e.Dest, "note:"); ok {
			action := e.Action
			if e.Target == memory.TargetRule {
				action = memory.ActionRemove
			}
			return []string{cardHeader(e.Target, action), "Moved to note " + cardEscape(topic)}
		}
		return []string{cardHeader(e.Dest, e.Action)}
	}
	return []string{cardHeader(e.Target, e.Action)}
}

// cardLines returns the lines of the card of one memory change.
func cardLines(e memory.Edit) []string {
	was, now := cardSpan(e.OldText, cardWasMax), cardSpan(e.NewText, 0)
	block := cardBlock(e)
	lines := []string{block[0]}
	wasLine := func() {
		if was != "" {
			lines = append(lines, "Was: `"+was+"`")
		}
	}
	nowLine := func() {
		if now != "" {
			lines = append(lines, "Now: `"+now+"`")
		}
	}
	switch e.Action {
	case memory.ActionMove:
		if len(block) > 1 {
			wasLine()
			lines = append(lines, block[1])
		} else {
			nowLine()
		}
	case memory.ActionAdd:
		nowLine()
	case memory.ActionRemove:
		wasLine()
	default:
		wasLine()
		nowLine()
	}
	if q := cardSpan(e.Quote, 0); q != "" {
		lines = append(lines, `You said: "`+cardEscape(q)+`"`)
	}
	return lines
}

// CardText returns the text of the full form of a change line or of a card, or "" when
// nothing changed. It skips an expire, an undo, and a redo. It shows the first cardMaxItems
// changes: the memory edits first, then the skill copies. The extra lines go last.
func CardText(edits []memory.Edit, copies []skills.Copy, extra []string) string {
	copies = dropCreatedUpdates(copies)
	var kept []memory.Edit
	for _, e := range edits {
		switch e.Action {
		case "expire", "undo", "redo":
		default:
			kept = append(kept, e)
		}
	}
	total := len(kept) + len(copies)
	shownEdits, shownCopies := kept, copies
	if total > cardMaxItems {
		if len(kept) >= cardMaxItems {
			shownEdits, shownCopies = kept[:cardMaxItems], nil
		} else {
			shownCopies = copies[:cardMaxItems-len(kept)]
		}
	}
	var lines []string
	for _, e := range shownEdits {
		lines = append(lines, cardLines(e)...)
	}
	lines = append(lines, skillLines(shownCopies)...)
	if total > cardMaxItems {
		more := fmt.Sprintf("… and %d more. /memory log", total-cardMaxItems)
		if len(shownCopies) < len(copies) {
			more += " · /skills log"
		}
		lines = append(lines, more)
	}
	lines = append(lines, extra...)
	return strings.Join(lines, "\n")
}

// CardHeaders returns the header form of the change line, or "" when nothing changed. It
// skips an expire, an undo, and a redo. It shows one block for each memory change: the
// header line, and the move line of a move to a note. Identical blocks merge at the place of
// the first, with the count on the header line. The skill lines come last. The cap of
// cardMaxItems applies after the merge.
func CardHeaders(edits []memory.Edit, copies []skills.Copy) string {
	var blocks [][]string
	counts := map[string]int{}
	index := map[string]int{}
	for _, e := range edits {
		switch e.Action {
		case "expire", "undo", "redo":
			continue
		}
		b := cardBlock(e)
		key := strings.Join(b, "\n")
		counts[key]++
		if _, ok := index[key]; !ok {
			index[key] = len(blocks)
			blocks = append(blocks, b)
		}
	}
	var items []string
	for _, b := range blocks {
		lines := slices.Clone(b)
		if n := counts[strings.Join(b, "\n")]; n > 1 {
			lines[0] += fmt.Sprintf(" (%d)", n)
		}
		items = append(items, strings.Join(lines, "\n"))
	}
	items = append(items, skillLines(copies)...)
	if len(items) > cardMaxItems {
		more := len(items) - cardMaxItems
		items = append(items[:cardMaxItems], fmt.Sprintf("… and %d more. /memory log · /skills log", more))
	}
	return strings.Join(items, "\n")
}

// skillLines returns one line for each skill action. It puts the names of one action on
// one line, at the place of the first copy of that action. A skill that the same run created
// shows only in the created line.
func skillLines(copies []skills.Copy) []string {
	type line struct {
		prefix int
		names  []string
	}
	var lines []line
	group := map[int]int{}
	for _, c := range dropCreatedUpdates(copies) {
		p := 1
		switch c.Action {
		case "create":
			p = 0
		case "delete":
			p = 2
		}
		if i, ok := group[p]; ok {
			// Two changes of one skill give one name.
			if name := cardEscape(c.Name); !slices.Contains(lines[i].names, name) {
				lines[i].names = append(lines[i].names, name)
			}
			continue
		}
		group[p] = len(lines)
		lines = append(lines, line{prefix: p, names: []string{cardEscape(c.Name)}})
	}
	out := make([]string, len(lines))
	for i, l := range lines {
		if len(l.names) == 1 {
			out[i] = skillPrefixes[l.prefix].one + l.names[0]
		} else {
			out[i] = skillPrefixes[l.prefix].many + strings.Join(l.names, ", ")
		}
	}
	return out
}

// dropCreatedUpdates returns copies with no update of a skill that the same run created. The
// created line covers that update. A delete stays.
func dropCreatedUpdates(copies []skills.Copy) []skills.Copy {
	created := map[string]bool{}
	for _, c := range copies {
		if c.Action == "create" {
			created[c.Name] = true
		}
	}
	if len(created) == 0 {
		return copies
	}
	var out []skills.Copy
	for _, c := range copies {
		if c.Action != "create" && c.Action != "delete" && created[c.Name] {
			continue
		}
		out = append(out, c)
	}
	return out
}

// heldCall is a memory write that the tool held for the owner.
type heldCall struct {
	Action, Target, Topic, Content, OldText string
	To, Quote                               string
	// Entry is the stored entry that a held write of a memory tidy moves or replaces.
	Entry string
	// Tidy is true for a held write of a memory tidy.
	Tidy bool
}

// heldOf returns the held write of a memory call, when the result says that the tool held it.
func heldOf(c provider.ToolCall, res tools.Result) (heldCall, bool) {
	if c.Name != "memory" || res.IsError || !strings.HasPrefix(res.Text, tools.HeldResultPrefix) {
		return heldCall{}, false
	}
	var h heldCall
	if json.Unmarshal([]byte(c.Args), &struct {
		Action  *string `json:"action"`
		Target  *string `json:"target"`
		Topic   *string `json:"topic"`
		Content *string `json:"content"`
		OldText *string `json:"old_text"`
		To      *string `json:"to"`
		Quote   *string `json:"quote"`
	}{&h.Action, &h.Target, &h.Topic, &h.Content, &h.OldText, &h.To, &h.Quote}) != nil {
		return heldCall{}, false
	}
	return h, true
}

// heldCardText returns the text of the card of one held memory write.
func heldCardText(h heldCall, facts tools.OutsideFacts) string {
	if h.Tidy {
		return tidyCardText(h)
	}
	sources := strings.Join(tools.HoldSources(facts), ", ")
	if len(facts.Hosts) > 0 {
		sources += " " + strings.Join(facts.Hosts, ", ")
	}
	target := h.Target
	if h.Topic != "" {
		target = "note " + h.Topic
	}
	detail := h.Content
	if h.Action == memory.ActionRemove || detail == "" {
		detail = h.OldText
	}
	text := "💾 Memory write held: this turn read outside content (" + sources + ")."
	return text + "\n" + cardEscape(h.Action) + " to " + cardEscape(target) + ": `" + cardSpan(detail, 0) + "`"
}

// tidyCardText returns the text of the card of a held write of a memory tidy. The /memory held
// command builds the same text from the stored row. The card shows the quote of a move only for
// the targets whose quote a check reads.
func tidyCardText(h heldCall) string {
	switch h.Action {
	case memory.ActionAdd:
		return "📌 Memory tidy wants to add this entry to the memory:\n`" + cardSpan(h.Content, 0) + "`"
	case memory.ActionReplace:
		return "📌 Memory tidy wants to change this entry of the memory:\nNow: `" + cardSpan(h.Entry, 0) +
			"`\nAfter: `" + cardSpan(h.Content, 0) + "`"
	}
	entry := h.Entry
	if entry == "" {
		entry = h.OldText
	}
	text := "📌 Memory tidy wants to move this entry of the note " + cardEscape(h.Topic) + " into " +
		tidyFileName(h.Target) + ":\n`" + cardSpan(entry, 0) + "`"
	if q := cardSpan(h.Quote, 0); q != "" && (h.Target == memory.TargetRule || h.Target == memory.TargetUser) {
		text += "\nYour words: \"" + cardEscape(q) + "\""
	}
	return text
}

// tidyFileName returns the name of the memory file of target on a tidy card.
func tidyFileName(target string) string {
	switch target {
	case memory.TargetRule:
		return "the owner rules"
	case memory.TargetUser:
		return "the user profile"
	}
	return "the memory"
}

// cardCaller is the kind of run that sends a change line.
type cardCaller int

const (
	// callerChatTurn is a chat turn. It sends a line with verbose, and with on for a rule write.
	callerChatTurn cardCaller = iota
	// callerReview is a background review. It sends a line with on and verbose.
	callerReview
)

// memoryNotifications returns memory.notifications. An empty value acts as on.
func (a *Agent) memoryNotifications() string {
	if v := a.config().Memory.Notifications; v != "" {
		return v
	}
	return "on"
}

// lineText returns the text of the change line for the caller, or "" when no line goes out.
func (a *Agent) lineText(caller cardCaller, edits []memory.Edit, copies []skills.Copy) string {
	switch mode := a.memoryNotifications(); {
	case mode == "verbose":
		return CardText(edits, copies, nil)
	case mode == "on" && caller == callerReview:
		return CardHeaders(edits, copies)
	case mode == "on" && caller == callerChatTurn && len(edits) > 0:
		return CardText(edits, nil, nil)
	}
	return ""
}

// ruleEdit reports whether the edit writes the owner rules: a change in rules.md, or a move
// into it or out of it.
func ruleEdit(e memory.Edit) bool {
	return e.Target == memory.TargetRule || (e.Action == memory.ActionMove && e.Dest == memory.TargetRule)
}

// sendCard sends the change line of a turn or of a review, by memory.notifications and the kind
// of the caller. A chat turn with on sends only the rule edits. The line has the memory edits
// that refs name and the skill copies. It makes no notices row. It goes to card, or to notify
// when card is nil. The held writes of refs and held send their own cards, with a row, after
// the line. The card of a held remove shows the stored entry of the ref when the ref has one,
// because a remove by ID names no text.
func (a *Agent) sendCard(ctx context.Context, sessionKey string, caller cardCaller, refs []tools.EditRef, copies []skills.Copy,
	held []heldCall, facts tools.OutsideFacts, card func(Notice), notify func(string)) {
	send := func(text string, items []learn.NoticeItem) {
		n := Notice{Text: text}
		if a.Notices != nil {
			row, err := a.Notices.Create(context.WithoutCancel(ctx), sessionKey, text, items)
			if err != nil {
				a.logger().Warn("agent: cannot save the notice", "session", sessionKey, "err", err.Error())
			} else {
				n.ID, n.Stamp = row.ID, row.Stamp
			}
		}
		switch {
		case card != nil:
			card(n)
		case notify != nil:
			notify(text)
		}
	}
	mode := a.memoryNotifications()
	readEdits := mode == "verbose" || mode == "on"
	var edits []memory.Edit
	var heldRefs []tools.EditRef
	for _, ref := range refs {
		switch ref.Kind {
		case "held":
			heldRefs = append(heldRefs, ref)
		case "memory":
			if !readEdits || a.Memory == nil || a.Memory.History == nil {
				continue
			}
			e, err := a.Memory.History.Get(ctx, ref.ID)
			if err != nil {
				a.logger().Warn("agent: cannot read the edit for the card", "edit", ref.ID, "err", err.Error())
				continue
			}
			if mode == "on" && caller == callerChatTurn && !ruleEdit(e) {
				continue
			}
			edits = append(edits, e)
		}
	}
	if text := a.lineText(caller, edits, copies); text != "" {
		switch {
		case card != nil:
			card(Notice{Text: text, Line: true})
		case notify != nil:
			notify(text)
		}
	}
	// The held refs and the held calls have the same order.
	for i, ref := range heldRefs {
		if i >= len(held) {
			break
		}
		h := held[i]
		if h.Action == memory.ActionRemove && ref.Old != "" {
			h.OldText = ref.Old
		}
		send(heldCardText(h, facts), []learn.NoticeItem{{Kind: "held", ID: ref.ID}})
	}
}

// reviewNotice returns the notice for one successful memory or skill write, or "". A memory
// search, a memory read, and a memory write that changed nothing give "".
func reviewNotice(c provider.ToolCall, res tools.Result) string {
	if res.IsError {
		return ""
	}
	var args struct {
		Action  string `json:"action"`
		Target  string `json:"target"`
		Name    string `json:"name"`
		Content string `json:"content"`
		OldText string `json:"old_text"`
	}
	if json.Unmarshal([]byte(c.Args), &args) != nil {
		return ""
	}
	switch c.Name {
	case "memory":
		// Check the action first: the first line of a read result also has "note <topic>".
		if args.Action == "search" || args.Action == "read" {
			return ""
		}
		first, _, _ := strings.Cut(res.Text, "\n")
		if strings.HasPrefix(first, tools.HeldResultPrefix) || strings.HasPrefix(first, "The entry already exists") {
			return ""
		}
		// The args do not show a spill, so the result text gives the note.
		if topic := noteTopic(first); topic != "" {
			return memoryNotePrefix + topic
		}
		// The notice shows the full text, because memory.md and user_profile.md go into
		// the system prompt of later sessions. The user can see what the review saved.
		detail := args.Content
		if args.Action == "remove" {
			detail = args.OldText
		}
		label := "💾 Memory updated"
		if args.Target == "user" {
			label = "💾 User profile updated"
		}
		if args.Action == "remove" {
			return label + " (removed): " + noticeQuote(detail, 0)
		}
		return label + ": " + noticeQuote(detail, 0)
	case "skill_manage":
		name := strings.TrimSpace(args.Name)
		switch args.Action {
		case "create":
			return skillCreatedPrefix + name
		case "delete":
			return skillDeletedPrefix + name
		default:
			return skillUpdatedPrefix + name
		}
	}
	return ""
}

// noticeQuote returns the text of a memory write for its notice, in a code span, for
// example "`VPS = ovh`". The text is one line. It is cut at max runes when max is above 0.
// With max 0 it is not cut, because memory.md and user_profile.md go into the system
// prompt of later sessions, and the user must see all of it. security.ShowHidden shows each
// hidden rune as a mark. An empty text gives "".
func noticeQuote(text string, max int) string {
	text = cardSpan(text, max)
	if text == "" {
		return ""
	}
	return "`" + text + "`"
}

// memoryNotePrefix starts the notice of a memory write that changed a note.
const memoryNotePrefix = "💾 Memory note updated: "

// notePhrase finds the phrase "note <topic>" of a memory result that changed a note.
var notePhrase = regexp.MustCompile(`(?:^|\s)note ([a-z0-9-]+)`)

// noteTopic returns the topic of the phrase "note <topic>" in the first line of text, or "".
// The lines after the first line can name a note that the call did not change.
func noteTopic(text string) string {
	first, _, _ := strings.Cut(text, "\n")
	if m := notePhrase.FindStringSubmatch(first); m != nil {
		return m[1]
	}
	return ""
}

// The prefixes of the skill notices. CardText puts the skill names under them.
const (
	skillCreatedPrefix = "🧩 Skill created: "
	skillUpdatedPrefix = "🧩 Skill updated: "
	skillDeletedPrefix = "🧩 Skill deleted: "
)

// skillPrefixes pairs each singular skill prefix with its plural text.
var skillPrefixes = [...]struct{ one, many string }{
	{skillCreatedPrefix, "🧩 Skills created: "},
	{skillUpdatedPrefix, "🧩 Skills updated: "},
	{skillDeletedPrefix, "🧩 Skills deleted: "},
}

// HoldNotices holds the review change lines until the main answer is delivered. A
// notice that arrives before release waits. release sends the held notices in order, and
// later notices go out at once. The notices keep their order.
func HoldNotices(send func(string)) (notify func(string), release func()) {
	return holdQueue(send)
}

// HoldCards holds the change lines and the held cards like HoldNotices holds the notices.
// Wrap the send function of the channel with it, and call release after the answer.
func HoldCards(send func(Notice)) (card func(Notice), release func()) {
	return holdQueue(send)
}

// holdQueue is the queue of HoldNotices and HoldCards.
func holdQueue[T any](send func(T)) (add func(T), release func()) {
	var (
		mu       sync.Mutex
		sendMu   sync.Mutex
		released bool
		held     []T
	)
	add = func(v T) {
		mu.Lock()
		if !released {
			held = append(held, v)
			mu.Unlock()
			return
		}
		mu.Unlock()
		sendMu.Lock()
		defer sendMu.Unlock()
		send(v)
	}
	release = func() {
		// sendMu is taken first, so an item after the release waits for the held ones.
		sendMu.Lock()
		defer sendMu.Unlock()
		mu.Lock()
		if released {
			mu.Unlock()
			return
		}
		released = true
		out := held
		held = nil
		mu.Unlock()
		for _, v := range out {
			send(v)
		}
	}
	return add, release
}
