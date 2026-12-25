package telegram

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// The callback data prefixes of the buttons.
const (
	approvalPrefix = "ap"
	askPrefix      = "ask"
)

// maxCommandPreview is the longest command in an approval message (Hermes).
const maxCommandPreview = 3800

// maxFullText is the largest text, in bytes, that goes out as a file before a cut card.
const maxFullText = 1 << 20

// The answers to a button press that cannot act.
const (
	resolvedText      = "✔️ This prompt has an answer already."
	notAuthorized     = "⛔ Only the owner can answer this prompt."
	otherUserQuestion = "⛔ This question is for another user."
	wrongChat         = "⛔ This button is for another chat."
	invalidCallback   = "⚠️ This button is too old. Send the command again."
	askDoneButton     = "Done"
	askNoAnswerLabel  = "⏱ No answer."
)

// Interactions shows the approval buttons and the clarify prompts in Telegram chats. It
// keeps the pending prompts until a button press, a text, or the end of the context
// answers them. It is safe for concurrent use.
type Interactions struct {
	C   *Client
	Log *slog.Logger
	// Authorized reports whether the user of a button press may answer. Nil refuses each
	// press. NewChannel sets it to the authorization check of the channel.
	Authorized func(ctx context.Context, cq CallbackQuery) bool
	// Owner reports whether the user of a button press is an owner. Nil refuses each
	// approval tap. NewChannel sets it to the owner check of the channel.
	Owner func(ctx context.Context, cq CallbackQuery) bool
	// ApprovalTimeout is the time that the approval gate waits for an answer. The approval
	// message shows it. Zero leaves out the line about the time.
	ApprovalTimeout time.Duration
	// Mask replaces the sensitive data of a question, of its choices, and of an approval card.
	// sid is the session of the text, or "". Nil shows the texts as they are. NewChannel sets
	// it to the scan of the channel.
	Mask func(sid string, chatID int64, text string) string
	// Secrets sends the secret cards. Nil refuses each AskSecret.
	Secrets *SecretCards
	// OwnerChat returns the owner's private chat for the user of a turn. Nil refuses each AskSecret.
	OwnerChat func(ctx context.Context, userID string) (chatID int64, ok bool)

	mu      sync.Mutex
	pending map[string]*prompt
	seq     int64
}

// prompt is one pending question.
type prompt struct {
	id       string
	kind     string // approvalPrefix or askPrefix
	chatID   int64
	threadID string
	// userID is the user of the turn that made the prompt, or "" when the turn has no
	// user. It does not change after add, so a reader needs no lock.
	userID string
	seq    int64 // the order of creation, for the FIFO of /approve
	msgID  int
	// text and parseMode are the sent text, for the edits of a multi-select keyboard.
	text, parseMode string
	choices         []string
	multi           bool
	picked          []bool
	// free is true for a question with no choices: the next text in the chat answers it.
	free bool
	// noAlways and noSession are the answers that the approval request does not permit.
	noAlways, noSession bool
	// humanOnly is true for a request that needs a tap for each request. /approve all skips it.
	humanOnly bool
	// tapOnly is true for a request that only a tap on its card answers. No typed approve answers it.
	tapOnly bool
	// redacted is true for a request with findings. Only then "Send redacted" is a valid answer.
	redacted bool
	// card is the kind of the card for the result header. It comes from gateway.CardKind.
	card  string
	reply chan promptReply
}

type promptReply struct {
	scope  security.Scope
	answer tools.Answer
}

// ChatUI is the prompt UI of one chat and topic. It implements security.Prompter and
// tools.Asker, so App.NewEnv can give it to the tools of a Telegram session.
type ChatUI struct {
	it       *Interactions
	ChatID   int64
	ThreadID string
	// UserID is the user that For got. A clarify question binds to this user.
	UserID string
}

var (
	_ security.Prompter     = (*ChatUI)(nil)
	_ security.BlockNoticer = (*ChatUI)(nil)
	_ tools.Asker           = (*ChatUI)(nil)
	_ tools.SecretAsker     = (*ChatUI)(nil)
)

// For returns the prompt UI of a chat, a topic, and the user of the turn. The user is ""
// when the turn has no user.
func (it *Interactions) For(chatID int64, threadID, userID string) *ChatUI {
	return &ChatUI{it: it, ChatID: chatID, ThreadID: threadID, UserID: userID}
}

// PromptApproval asks in the chat of the UI.
func (c *ChatUI) PromptApproval(ctx context.Context, req security.ApprovalRequest) (security.Scope, error) {
	return c.it.promptApproval(ctx, c.ChatID, c.ThreadID, c.UserID, req)
}

// NoticeBlock shows one block of auto mode in the chat of the UI.
func (c *ChatUI) NoticeBlock(ctx context.Context, n security.AutoBlock) {
	c.it.noticeBlock(ctx, c.ChatID, c.ThreadID, n)
}

// Ask asks in the chat of the UI.
func (c *ChatUI) Ask(ctx context.Context, q tools.Question) (tools.Answer, error) {
	return c.it.ask(ctx, c.ChatID, c.ThreadID, c.UserID, q)
}

// promptApproval sends the approval message with its buttons and waits for the answer.
// After the answer, the message shows the result and loses its buttons. When ctx ends, it
// returns ScopeTimeout and the context error. When the card shows only a part of the text,
// the full text goes out as a document before the card. When that send fails, no card goes
// out and the result is ScopeDeny. In a chat that the outbound scan covers, the card, the file,
// and the result show the masked text.
func (it *Interactions) promptApproval(ctx context.Context, chatID int64, threadID, userID string, req security.ApprovalRequest) (security.Scope, error) {
	// A group sees the labels of the outbound scan in place of the secret values. req is a
	// copy, so the gate keeps the original request for the grant key and the answer.
	if it.Mask != nil {
		req.Command = it.Mask(req.SessionID, chatID, req.Command)
		req.Summary = it.Mask(req.SessionID, chatID, req.Summary)
		req.Description = it.Mask(req.SessionID, chatID, req.Description)
	}
	mdv2, plain, cut := buildApprovalPrompt(req, it.ApprovalTimeout)
	if cut {
		if err := it.sendFullText(ctx, chatID, threadID, req); err != nil {
			return security.ScopeDeny, err
		}
	}
	// Set the flags before the prompt is in pending, so that a concurrent /approve applies them.
	p := it.add(approvalPrefix, chatID, threadID, func(p *prompt) {
		p.userID = userID
		p.noAlways, p.noSession = req.NoAlways, req.NoSession
		p.humanOnly = req.HumanOnly
		p.tapOnly = req.TapOnly
		p.card = gateway.CardKind(req)
		p.redacted = len(req.Findings) > 0
	})
	kb := approvalKeyboard(p.id, req)
	if err := it.sendMDV2(ctx, p, mdv2, plain, kb); err != nil {
		it.remove(p.id)
		return security.ScopeDeny, fmt.Errorf("telegram approval: %w", err)
	}
	// After the answer, the message keeps the command in a closed quote, so the chat shows
	// what ran.
	ectx := context.WithoutCancel(ctx)
	select {
	case r := <-p.reply:
		it.editResult(ectx, p, resultHeader(p.card, r.scope, it.ApprovalTimeout), req)
		return r.scope, nil
	case <-ctx.Done():
		if !it.remove(p.id) {
			// An answer came at the same time.
			r := <-p.reply
			it.editResult(ectx, p, resultHeader(p.card, r.scope, it.ApprovalTimeout), req)
			return r.scope, nil
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			it.editResult(ectx, p, resultHeader(p.card, security.ScopeTimeout, it.ApprovalTimeout), req)
		} else {
			it.editResult(ectx, p, stoppedHeader(), req)
		}
		return security.ScopeTimeout, ctx.Err()
	}
}

// sendFullText sends the full text of req as a document to the chat and the thread of the card.
func (it *Interactions) sendFullText(ctx context.Context, chatID int64, threadID string, req security.ApprovalRequest) error {
	text := security.ShowHidden(req.Command)
	if len(text) > maxFullText {
		return errors.New("the text is longer than 1 MB, so Telegram cannot show it for an approval")
	}
	name, caption := "command.txt", "The full command of the next request."
	if req.Tool == "execute_code" || req.JobCard == security.JobCardScript {
		name, caption = "script.txt", "The full script of the next request."
	}
	thread, ok := ThreadParam(threadID, false)
	if !ok {
		thread = 0
	}
	if _, err := replyClient(it.C).SendDocumentBytes(ctx, chatID, thread, name, []byte(text), caption); err != nil {
		var ae *APIError
		if chatID > 0 && errors.As(err, &ae) && ae.Code == 403 {
			return ErrNoPrivateChat
		}
		return fmt.Errorf("telegram approval: %w", err)
	}
	return nil
}

// noticeBlock sends the block notice to the chat and the topic of the approval cards. The
// message has no sound, no buttons, and no link preview. It is not a prompt. A failed send
// only logs.
func (it *Interactions) noticeBlock(ctx context.Context, chatID int64, threadID string, n security.AutoBlock) {
	if it.Mask != nil {
		n.Reason = it.Mask(n.Req.SessionID, chatID, n.Reason)
		n.Preview = it.Mask(n.Req.SessionID, chatID, n.Preview)
		// The cut of the preview or the reason can split a card number, and then the scan
		// does not find the rest of it. The full command tells if there is such a number.
		full := strings.Join(strings.Fields(n.Req.Command), " ")
		if it.Mask(n.Req.SessionID, chatID, full) != full {
			n.Reason, n.Preview = security.MaskCutDigits(n.Reason), security.MaskCutDigits(n.Preview)
		}
	}
	mdv2, plain := buildBlockNotice(n)
	params := SendMessageParams{ChatID: chatID, Text: mdv2, ParseMode: "MarkdownV2",
		LinkPreviewOptions: noPreview, DisableNotification: true}
	if id, ok := ThreadParam(threadID, false); ok {
		params.MessageThreadID = id
	}
	if _, _, err := sendMDV2(ctx, func() *Client { return it.C }, params, plain, "block_notice", it.logger()); err != nil {
		it.logger().Warn("telegram: cannot send the block notice", "chat", chatID, "err", err.Error())
	}
}

// ask shows the question with one button for each choice. A multi-select question toggles
// a ✓ mark on each pressed choice and has a Done button. With no choices, the next text in
// the chat is the answer. A Question.Timeout above zero limits the wait.
func (it *Interactions) ask(ctx context.Context, chatID int64, threadID, userID string, q tools.Question) (tools.Answer, error) {
	if q.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, q.Timeout)
		defer cancel()
	}
	if it.Mask != nil {
		q.Text = it.Mask("", chatID, q.Text)
		choices := make([]string, len(q.Choices))
		for i, c := range q.Choices {
			choices[i] = it.Mask("", chatID, c)
		}
		q.Choices = choices
	}
	p := it.add(askPrefix, chatID, threadID, func(p *prompt) { p.userID = userID })
	text := "❓ " + q.Text
	it.mu.Lock()
	p.choices, p.multi, p.free = slices.Clone(q.Choices), q.Multi && len(q.Choices) > 0, len(q.Choices) == 0
	p.picked = make([]bool, len(q.Choices))
	kb := askKeyboard(p)
	it.mu.Unlock()
	if p.free {
		text += "\n\n(Reply with a message.)"
	}
	if err := it.send(ctx, p, text, kb); err != nil {
		it.remove(p.id)
		return tools.Answer{}, fmt.Errorf("telegram ask: %w", err)
	}
	ectx := context.WithoutCancel(ctx)
	select {
	case r := <-p.reply:
		it.edit(ectx, p, text+"\n\n✅ "+answerSummary(r.answer))
		return r.answer, nil
	case <-ctx.Done():
		if !it.remove(p.id) {
			r := <-p.reply
			it.edit(ectx, p, text+"\n\n✅ "+answerSummary(r.answer))
			return r.answer, nil
		}
		it.edit(ectx, p, text+"\n\n"+askNoAnswerLabel)
		return tools.Answer{}, ctx.Err()
	}
}

// HandleCallback handles a button press. It returns false when the data is not of an
// approval or a question. It answers the callback query at once, so the button stops its
// spinner. A press from another chat or from an unauthorized user changes nothing.
func (it *Interactions) HandleCallback(ctx context.Context, cq CallbackQuery) bool {
	t := newTap(ctx, it.C, it.logger(), nil, cq, it.Authorized, it.Owner)
	return it.handleTap(ctx, t)
}

// handleTap does the work of HandleCallback for the tap t. It returns false when the data
// is not of an approval or a question. A nil Authorized refuses the press.
func (it *Interactions) handleTap(ctx context.Context, t *tap) bool {
	kind, id, arg, ok := parseCallback(t.cq.Data)
	if !ok || (kind != approvalPrefix && kind != askPrefix) {
		return false
	}
	cq := t.cq
	it.mu.Lock()
	p := it.pending[id]
	it.mu.Unlock()
	if p == nil || p.kind != kind {
		t.answer(resolvedText)
		return true
	}
	if cq.Message == nil || cq.Message.Chat.ID != p.chatID {
		t.log.Warn("telegram: a button press from another chat was refused", "prompt", id)
		t.answer(wrongChat)
		return true
	}
	if !t.authorized() {
		t.log.Warn("telegram: a button press from an unauthorized user was refused", "user", cq.From.ID)
		t.answer(notAuthorized)
		return true
	}
	if kind == approvalPrefix {
		if !t.requireOwner() {
			return true
		}
		scope, ok := map[string]security.Scope{
			"once": security.ScopeOnce, "session": security.ScopeSession,
			"always": security.ScopeAlways, "deny": security.ScopeDeny,
			"r": security.ScopeRedacted,
		}[arg]
		if !ok {
			t.answer(invalidCallback)
			return true
		}
		it.mu.Lock()
		if scope == security.ScopeRedacted && !p.redacted {
			it.mu.Unlock()
			t.answer(invalidCallback)
			return true
		}
		applied := security.FitScope(scope, p.noAlways, p.noSession)
		it.mu.Unlock()
		// A pop-up shows plain text, so it gets the plain header. deliverLocked applies the
		// same scope rule, so deliver gets the tapped scope.
		t.answer(resultHeader(p.card, applied, it.ApprovalTimeout).plain())
		if !it.deliver(id, promptReply{scope: scope}) {
			t.log.Info("telegram: the approval was answered already", "prompt", id)
		}
		return true
	}
	if p.userID != "" {
		if strconv.FormatInt(cq.From.ID, 10) != p.userID {
			t.answer(otherUserQuestion)
			return true
		}
	} else if !t.requireOwner() {
		return true
	}
	it.askCallback(ctx, p, arg, t.answer)
	return true
}

// askCallback applies a press on a question button.
func (it *Interactions) askCallback(ctx context.Context, p *prompt, arg string, answerCB func(string)) {
	it.mu.Lock()
	if it.pending[p.id] != p {
		it.mu.Unlock()
		answerCB(resolvedText)
		return
	}
	if arg == "done" && p.multi {
		var picked []string
		for i, ok := range p.picked {
			if ok {
				picked = append(picked, p.choices[i])
			}
		}
		it.deliverLocked(p.id, promptReply{answer: tools.Answer{Choices: picked}})
		it.mu.Unlock()
		answerCB("")
		return
	}
	i, err := strconv.Atoi(arg)
	if err != nil || i < 0 || i >= len(p.choices) {
		it.mu.Unlock()
		answerCB(invalidCallback)
		return
	}
	if !p.multi {
		it.deliverLocked(p.id, promptReply{answer: tools.Answer{Choices: []string{p.choices[i]}}})
		it.mu.Unlock()
		answerCB("")
		return
	}
	p.picked[i] = !p.picked[i]
	kb := askKeyboard(p)
	params := EditMessageTextParams{ChatID: p.chatID, MessageID: p.msgID, Text: p.text, ParseMode: p.parseMode, ReplyMarkup: kb}
	it.mu.Unlock()
	answerCB("")
	if _, err := it.C.EditMessageText(ctx, params); err != nil && !isNotModified(err) {
		it.logger().Info("telegram: cannot update the choice marks", "err", err.Error())
	}
}

// ResolveApprovals answers the pending approvals of a chat and a topic with scope, for the /approve and
// /deny text fallbacks. It answers the oldest one, or all of them with all. It returns the
// number of answered approvals.
func (it *Interactions) ResolveApprovals(chatID int64, threadID string, scope security.Scope, all bool) int {
	n, _, _, _ := it.resolveApprovals(chatID, threadID, scope, all)
	return n
}

// resolveApprovals does the work of ResolveApprovals. It also returns the scope that the
// last answered approval got after security.FitScope. With no pending approval, applied is scope.
// An approve never answers a tap-only prompt. It counts each such prompt in taps. An
// /approve all leaves each human-only prompt open and counts it in waiting. A deny answers
// all prompts, also the tap-only prompts.
func (it *Interactions) resolveApprovals(chatID int64, threadID string, scope security.Scope, all bool) (n int, applied security.Scope, waiting, taps int) {
	applied = scope
	it.mu.Lock()
	defer it.mu.Unlock()
	var list []*prompt
	for _, p := range it.pending {
		if p.kind == approvalPrefix && p.chatID == chatID && p.threadID == threadID {
			list = append(list, p)
		}
	}
	if scope != security.ScopeDeny {
		kept := list[:0]
		for _, p := range list {
			switch {
			case security.TypedApproveAnswers(p.humanOnly, p.tapOnly, all):
				kept = append(kept, p)
			case p.tapOnly:
				taps++
			default:
				waiting++
			}
		}
		list = kept
	}
	slices.SortFunc(list, func(a, b *prompt) int { return int(a.seq - b.seq) })
	if !all && len(list) > 1 {
		list = list[:1]
	}
	for _, p := range list {
		applied = security.FitScope(scope, p.noAlways, p.noSession)
		it.deliverLocked(p.id, promptReply{scope: scope})
	}
	return len(list), applied, waiting, taps
}

// TakeText gives text to the oldest open question with no choices in the chat and the
// topic. The question must belong to userID, or have no user while owner is true. An empty
// userID matches no user. It returns false when no such question waits, so the text goes on
// as a normal message.
func (it *Interactions) TakeText(chatID int64, threadID, userID string, owner bool, text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	it.mu.Lock()
	defer it.mu.Unlock()
	var oldest *prompt
	for _, p := range it.pending {
		if p.kind == askPrefix && p.free && p.chatID == chatID && p.threadID == threadID &&
			((userID != "" && p.userID == userID) || (p.userID == "" && owner)) &&
			(oldest == nil || p.seq < oldest.seq) {
			oldest = p
		}
	}
	if oldest == nil {
		return false
	}
	return it.deliverLocked(oldest.id, promptReply{answer: tools.Answer{Text: strings.TrimSpace(text)}})
}

// add makes a new pending prompt with a random id of 8 bytes. Each setup function changes the
// prompt under it.mu before the prompt goes into pending, so no reader sees a partial prompt.
func (it *Interactions) add(kind string, chatID int64, threadID string, setup ...func(*prompt)) *prompt {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand does not fail on the supported systems. A time value keeps the id unique.
		copy(b[:], strconv.FormatInt(time.Now().UnixNano(), 16))
	}
	it.mu.Lock()
	defer it.mu.Unlock()
	if it.pending == nil {
		it.pending = map[string]*prompt{}
	}
	it.seq++
	p := &prompt{id: hex.EncodeToString(b[:]), kind: kind, chatID: chatID, threadID: threadID, seq: it.seq,
		reply: make(chan promptReply, 1)}
	for _, f := range setup {
		f(p)
	}
	it.pending[p.id] = p
	return p
}

// remove removes a pending prompt. It returns false when an answer took it first.
func (it *Interactions) remove(id string) bool {
	it.mu.Lock()
	defer it.mu.Unlock()
	if _, ok := it.pending[id]; !ok {
		return false
	}
	delete(it.pending, id)
	return true
}

func (it *Interactions) deliver(id string, r promptReply) bool {
	it.mu.Lock()
	defer it.mu.Unlock()
	return it.deliverLocked(id, r)
}

// deliverLocked gives r to the waiter of the prompt id and removes the prompt. The caller
// holds it.mu. The reply channel has room for one answer, so the send never blocks. For
// an approval, it changes the scope with security.FitScope to a scope that the request permits.
// This is the one place of that change, so a tap, an old button, and /approve agree.
func (it *Interactions) deliverLocked(id string, r promptReply) bool {
	p, ok := it.pending[id]
	if !ok {
		return false
	}
	delete(it.pending, id)
	if p.kind == approvalPrefix {
		r.scope = security.FitScope(r.scope, p.noAlways, p.noSession)
	}
	p.reply <- r
	return true
}

// send sends the prompt message as MarkdownV2, or as plain text when Telegram rejects the
// markup.
func (it *Interactions) send(ctx context.Context, p *prompt, text string, kb *InlineKeyboardMarkup) error {
	return it.sendMDV2(ctx, p, cutMarkdownV2(ToMarkdownV2(text), maxMessageLen), text, kb)
}

// sendMDV2 sends the prompt message as the MarkdownV2 text mdv2. When Telegram rejects the
// markup, it sends plain with no markup.
func (it *Interactions) sendMDV2(ctx context.Context, p *prompt, mdv2, plain string, kb *InlineKeyboardMarkup) error {
	params := SendMessageParams{ChatID: p.chatID, Text: mdv2, ParseMode: "MarkdownV2", ReplyMarkup: kb}
	if p.kind == approvalPrefix {
		// The summary is model text. A link in it must not get a preview card that the
		// site controls.
		params.LinkPreviewOptions = noPreview
	}
	if id, ok := ThreadParam(p.threadID, false); ok {
		params.MessageThreadID = id
	}
	c := replyClient(it.C)
	cut := cutUTF16(plain, maxMessageLen)
	m, fellBack, err := sendMDV2(ctx, func() *Client { return c }, params, cut, "prompt_send", it.promptLogger(p))
	if err != nil {
		return err
	}
	text, mode := mdv2, "MarkdownV2"
	if fellBack {
		text, mode = cut, ""
	}
	it.mu.Lock()
	p.msgID, p.text, p.parseMode = m.MessageID, text, mode
	it.mu.Unlock()
	return nil
}

// promptLogger returns the logger of the prompt p with its thread field.
func (it *Interactions) promptLogger(p *prompt) *slog.Logger {
	if p.threadID == "" {
		return it.logger()
	}
	return it.logger().With("thread", p.threadID)
}

// editResult replaces the approval message with the result and removes its buttons. It
// tries three texts: the full MarkdownV2 text with the command, then the header and the
// summary, then the plain header and summary. Each bad request goes to the next text.
func (it *Interactions) editResult(ctx context.Context, p *prompt, h approvalHeader, req security.ApprovalRequest) {
	it.mu.Lock()
	msgID := p.msgID
	it.mu.Unlock()
	if msgID == 0 {
		return
	}
	full, short, plain := buildApprovalResult(h, req)
	// The params have no ReplyMarkup, so the edit removes the buttons. The quote and the
	// summary can have a link, so the preview stays off.
	params := EditMessageTextParams{ChatID: p.chatID, MessageID: msgID, Text: full, ParseMode: "MarkdownV2", LinkPreviewOptions: noPreview}
	steps := []editStep{
		{full, "MarkdownV2", "prompt_edit"},
		{short, "MarkdownV2", "prompt_edit_short"},
		{plain, "", "prompt_edit_plain"},
	}
	err := editMDV2(ctx, func() *Client { return it.C }, params, steps, it.promptLogger(p))
	if err != nil {
		it.logger().Info("telegram: cannot edit the prompt message", "err", err.Error())
	}
}

// edit replaces the text of the prompt message with plain text and removes its buttons.
func (it *Interactions) edit(ctx context.Context, p *prompt, text string) {
	it.mu.Lock()
	msgID := p.msgID
	it.mu.Unlock()
	if msgID == 0 {
		return
	}
	params := EditMessageTextParams{ChatID: p.chatID, MessageID: msgID, Text: cutUTF16(text, maxMessageLen)}
	if _, err := it.C.EditMessageText(ctx, params); err != nil && !isNotModified(err) {
		it.logger().Info("telegram: cannot edit the prompt message", "err", err.Error())
	}
}

func (it *Interactions) logger() *slog.Logger {
	if it.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return it.Log
}

// askKeyboard returns the buttons of a question: one row for each choice, and Done for a
// multi-select question. The caller holds it.mu.
func askKeyboard(p *prompt) *InlineKeyboardMarkup {
	if len(p.choices) == 0 {
		return nil
	}
	kb := &InlineKeyboardMarkup{}
	for i, c := range p.choices {
		label := c
		if p.multi && p.picked[i] {
			label = "✓ " + c
		}
		kb.InlineKeyboard = append(kb.InlineKeyboard, []InlineKeyboardButton{
			{Text: label, CallbackData: callbackData(askPrefix, p.id, strconv.Itoa(i))}})
	}
	if p.multi {
		kb.InlineKeyboard = append(kb.InlineKeyboard, []InlineKeyboardButton{
			{Text: askDoneButton, CallbackData: callbackData(askPrefix, p.id, "done")}})
	}
	return kb
}

func callbackData(kind, id, arg string) string { return kind + ":" + id + ":" + arg }

// parseCallback splits "<kind>:<id>:<arg>" callback data.
func parseCallback(data string) (kind, id, arg string, ok bool) {
	parts := strings.SplitN(data, ":", 3)
	if len(parts) == 2 && parts[0] == originalPrefix && parts[1] != "" {
		return originalPrefix, parts[1], "", true
	}
	if len(parts) != 3 || (parts[0] != approvalPrefix && parts[0] != askPrefix && parts[0] != heldPrefix && parts[0] != signInPrefix) || parts[1] == "" {
		return "", "", "", false
	}
	return parts[0], parts[1], parts[2], true
}

// formatWait returns a wait as whole minutes ("10 min"), or as seconds ("45 s") under a
// minute.
func formatWait(d time.Duration) string {
	if d < time.Minute {
		return strconv.Itoa(int(d/time.Second)) + " s"
	}
	return strconv.Itoa(int(d/time.Minute)) + " min"
}

// answerSummary returns the answer of a question as one line.
func answerSummary(a tools.Answer) string {
	if len(a.Choices) > 0 {
		return strings.Join(a.Choices, ", ")
	}
	if a.Text == "" {
		return "(nothing selected)"
	}
	return a.Text
}

// resolveReply returns the reply to /approve or /deny that answered n approvals. Waiting is
// the number of human-only prompts that /approve all left open. Taps is the number of
// tap-only prompts that an approve left open. These are Tether Agent texts. The scopes and
// the oldest-first order follow Hermes.
func resolveReply(name string, scope security.Scope, n, waiting, taps int) string {
	var reply string
	if n == 0 && (waiting > 0 || taps > 0) {
		reply = "🔒 **No command was approved**"
	} else {
		reply = resolveAnswered(name, scope, n)
	}
	if waiting > 0 {
		line := "1 human-only request still waits for a tap."
		if waiting > 1 {
			line = fmt.Sprintf("%d human-only requests still wait for a tap.", waiting)
		}
		reply += "\n" + line
	}
	if taps > 0 {
		line := "1 request still waits for a tap on its card."
		if taps > 1 {
			line = fmt.Sprintf("%d requests still wait for a tap on their cards.", taps)
		}
		reply += "\n" + line
	}
	return reply
}

// resolveAnswered returns the reply text for the n answered approvals.
func resolveAnswered(name string, scope security.Scope, n int) string {
	switch {
	case n == 0:
		return noPendingApproval
	case name == "deny" && n == 1:
		return headerFor(security.ScopeDeny, 0).markdown() + "\nThe agent continues without the command."
	case name == "deny":
		h := headerFor(security.ScopeDeny, 0)
		h.Detail = fmt.Sprintf("%d commands", n)
		return h.markdown() + "\nThe agent continues without them."
	case n > 1:
		h := headerFor(security.ScopeOnce, 0)
		h.Detail = fmt.Sprintf("%d commands", n)
		return h.markdown() + "\nThe agent continues."
	}
	return headerFor(scope, 0).markdown() + "\nThe agent continues."
}

// commandCallback runs the action of a command button. The action goes through the gateway
// like a typed command, so the busy rule and the ownership check apply. Only the user who
// sent the command that made the button can tap it.
func (ch *Channel) commandCallback(ctx context.Context, t *tap) bool {
	cq := t.cq
	user, action, ok := decodeCmd(cq.Data)
	if ok && action != "·" && action != "cancel" {
		_, _, ok = gateway.IsCommand(action)
	}
	if !ok || cq.Message == nil {
		t.answer(invalidCallback)
		return true
	}
	if !t.authorized() {
		t.answer(notAuthorized)
		return true
	}
	if user != strconv.FormatInt(cq.From.ID, 10) {
		t.answer(otherUser)
		return true
	}
	t.answer("")
	msg := cq.Message
	n := Normalize(Message{Chat: msg.Chat, MessageThreadID: msg.MessageThreadID,
		IsTopicMessage: msg.IsTopicMessage, From: &cq.From})
	newRenderer := func() *tgRenderer {
		r := ch.newRenderer(ctx, msg.Chat.ID, n.ThreadID, n.Kind == KindDM)
		r.key, r.userID, r.editMsgID = ch.sessionKey(n), n.UserID, msg.MessageID
		return r
	}
	switch action {
	case "·":
		return true
	case "cancel":
		newRenderer().AckReply(gateway.Reply{Text: "Not deleted.", Edit: true})
		return true
	}
	in := ch.callbackInbound(t, n, action, msg.MessageID)
	t.gw.Submit(ctx, in, func() gateway.Renderer { return newRenderer() }, func(err error) {
		if err != nil && ctx.Err() == nil {
			ch.logger().Warn("telegram: the button command failed", "key", in.Key, "err", err.Error())
		}
	})
	return true
}

// tap is one button press. kind and rest are the two parts of the callback data before and
// after its first ":". The checks of the user run at most one time for each tap.
type tap struct {
	cq         CallbackQuery
	kind, rest string

	ctx     context.Context
	c       *Client
	log     *slog.Logger
	gw      *gateway.Gateway
	authFn  func(ctx context.Context, cq CallbackQuery) bool
	ownerFn func(ctx context.Context, cq CallbackQuery) bool

	authDone, authVal   bool
	ownerDone, ownerVal bool
}

// newTap builds the tap of cq. A data value with no ":" has an empty kind, so no route
// takes it.
func newTap(ctx context.Context, c *Client, log *slog.Logger, gw *gateway.Gateway, cq CallbackQuery,
	authFn, ownerFn func(ctx context.Context, cq CallbackQuery) bool) *tap {
	t := &tap{cq: cq, ctx: ctx, c: c, log: log, gw: gw, authFn: authFn, ownerFn: ownerFn}
	if kind, rest, ok := strings.Cut(cq.Data, ":"); ok {
		t.kind, t.rest = kind, rest
	}
	return t
}

// answer answers the callback query with text, so the button stops its spinner.
func (t *tap) answer(text string) {
	if err := t.c.AnswerCallbackQuery(t.ctx, t.cq.ID, text, false); err != nil {
		t.log.Debug("telegram: cannot answer the button press", "err", err.Error())
	}
}

// authorized reports whether the user of the press may use the bot. A nil check refuses.
func (t *tap) authorized() bool {
	if !t.authDone {
		t.authDone = true
		t.authVal = t.authFn != nil && t.authFn(t.ctx, t.cq)
	}
	return t.authVal
}

// owner reports whether the user of the press is an owner. A nil check refuses.
func (t *tap) owner() bool {
	if !t.ownerDone {
		t.ownerDone = true
		t.ownerVal = t.ownerFn != nil && t.ownerFn(t.ctx, t.cq)
	}
	return t.ownerVal
}

// requireOwner returns true for an owner. Else it answers notAuthorized and returns false.
func (t *tap) requireOwner() bool {
	if t.owner() {
		return true
	}
	t.log.Warn("telegram: a button press from a user that is not an owner was refused", "user", t.cq.From.ID)
	t.answer(notAuthorized)
	return false
}

// callbackRoutes maps the prefix of the callback data to its handler. A handler returns
// false when it takes no action on the data, and the caller then answers the press.
func (ch *Channel) callbackRoutes() map[string]func(ctx context.Context, t *tap) bool {
	ui := func(ctx context.Context, t *tap) bool { return ch.UI != nil && ch.UI.handleTap(ctx, t) }
	return map[string]func(ctx context.Context, t *tap) bool{
		originalPrefix: ch.outboundCallback,
		heldPrefix:     ch.heldCallback,
		signInPrefix:   ch.signInCallback,
		approvalPrefix: ui,
		askPrefix:      ui,
		cmdPrefix:      ch.commandCallback,
	}
}

// callbackInbound builds the inbound message of a command button. msgID is the message of
// the pressed button. The owner flag comes from the tap, so the owner query runs at most one
// time for a press.
func (ch *Channel) callbackInbound(t *tap, n Normalized, action string, msgID int) gateway.Inbound {
	in := gateway.Inbound{
		Key:         ch.sessionKey(n),
		Source:      "telegram",
		ChatID:      n.ChatID,
		ThreadID:    n.ThreadID,
		UserID:      n.UserID,
		SenderID:    n.UserID,
		UserName:    n.UserName,
		Text:        CanonicalCommand(action),
		IsText:      true,
		Target:      gateway.Target{Source: "telegram", ChatID: n.ChatID, ThreadID: n.ThreadID},
		ButtonMsgID: msgID,
	}
	s := &sender{cfg: ch.Cfg, n: n, pair: ch.pairApproved(t.ctx), ownerFn: t.owner}
	in.Owner, in.Shared = ch.ownerShared(s, n)
	if ch.observeShared(n) {
		in.UserID = ""
	}
	return in
}

// callbackAuthorized reports whether the user who pressed a button may use the bot. A
// button press has no gate, so only the authorization applies (Hermes
// _is_callback_user_authorized).
func (ch *Channel) callbackAuthorized(ctx context.Context, cq CallbackQuery) bool {
	return Authorize(ch.Cfg, callbackNormalized(cq), ch.pairApproved(ctx)) == AuthAllow
}

// callbackOwner reports whether the user who pressed a button is an owner.
func (ch *Channel) callbackOwner(ctx context.Context, cq CallbackQuery) bool {
	return IsOwner(ch.Cfg, callbackNormalized(cq), ch.pairApproved(ctx))
}

// callbackNormalized builds the Normalized form of a button press.
func callbackNormalized(cq CallbackQuery) Normalized {
	n := Normalized{Kind: KindDM, UserID: strconv.FormatInt(cq.From.ID, 10)}
	if cq.Message != nil {
		n = Normalize(Message{Chat: cq.Message.Chat, MessageThreadID: cq.Message.MessageThreadID,
			IsTopicMessage: cq.Message.IsTopicMessage, From: &cq.From})
	}
	return n
}
