package telegram

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// tgRenderer shows one turn in a Telegram chat. The status message shows the tool lines,
// the streamer shows the answer, and the files of the answer go out after the text.
type tgRenderer struct {
	ch       *Channel
	ctx      context.Context
	key      string // the session key of the turn
	chatID   int64
	threadID string
	status   *Status
	stream   *Streamer
	// userID is the Telegram user ID of the sender. The command buttons of a reply carry it.
	userID string
	// editMsgID is the message of the pressed button, or 0. A reply with Edit set replaces
	// that message.
	editMsgID int

	// handoff releases the typing action of the inbound message, when the turn takes it
	// over. It can be nil.
	handoff func()

	// drainCtx limits the wait of an answer message for the send queue. r.ctx has no
	// cancel, so stopDrain ends drainCtx at a /stop and after the Drain in Done.
	drainCtx  context.Context
	stopDrain context.CancelFunc

	mu sync.Mutex
	// sessionID is the session of the turn, for the handle values of the outbound scan.
	sessionID string
	// chatTitle is the title of the chat of the inbound message, for the owner note.
	chatTitle string
	// fullClean is the full clean text of the answer that the scan read, for the owner note.
	fullClean string
	// findings are the findings of the full answer, for the owner note.
	findings []security.Finding
	// heldFiles are the files of the answer that were not sent, because they have a finding.
	heldFiles []string
	// stopTyping ends the typing loop of the turn. It is set at the first event of the turn.
	stopTyping func()
	done       bool
	// cur is the streamed text of the open segment, and prev is the text of the closed
	// segment before it.
	cur, prev strings.Builder
}

var (
	_ gateway.Renderer      = (*tgRenderer)(nil)
	_ gateway.ReplyRenderer = (*tgRenderer)(nil)
	_ agent.PlanSink        = (*tgRenderer)(nil)
	_ agent.TailSink        = (*tgRenderer)(nil)
	_ agent.TimeSink        = (*tgRenderer)(nil)
)

func (ch *Channel) newRenderer(ctx context.Context, chatID int64, threadID string, isDM bool) *tgRenderer {
	rctx := context.WithoutCancel(ctx)
	st := &Status{C: ch.C, ChatID: chatID, ThreadID: threadID, Mode: ch.Cfg.ToolProgress,
		Cleanup: ch.Cfg.CleanupProgress, Log: ch.Log, Interval: ch.statusInterval(),
		PreviewChars: ch.ToolPreviewChars}
	sm := &Streamer{C: ch.C, ChatID: chatID, ThreadID: threadID, IsDM: isDM, Cfg: ch.Cfg.Streaming,
		OnFirstMessage: st.Reset, Log: ch.Log}
	r := &tgRenderer{ch: ch, ctx: rctx, chatID: chatID, threadID: threadID, status: st, stream: sm}
	// The time and the tail of a long tool call update each 10 s in a private chat. All topics of a
	// group share one Telegram budget, so a group gets each 20 s.
	st.TailEvery = 10 * time.Second
	if !isDM {
		st.TailEvery = 20 * time.Second
	}
	if ch.Redact != nil {
		// The group mask runs before the cut at 80 runes, so a value that crosses the cut
		// is masked. maskOut changes nothing in a private chat.
		st.TailLines = func(raw []byte, mid bool) []string {
			return TailText(raw, mid, ch.Redact, r.maskOut, ch.Partial)
		}
	}
	if o := ch.scanner(); o.active(chatID) {
		sm.Mask = func(t string) (string, []security.Finding) { return ch.Outbound(r.session(), chatID, t) }
		sm.Partial = ch.Partial
	}
	r.drainCtx, r.stopDrain = context.WithCancel(rctx)
	sm.BeforeNewMessage = func(context.Context) { st.Drain(r.drainCtx) }
	return r
}

// SetSession keeps the session id of the turn for the outbound scan.
func (r *tgRenderer) SetSession(id string) {
	r.mu.Lock()
	r.sessionID = id
	r.mu.Unlock()
}

func (r *tgRenderer) session() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sessionID
}

// maskOut masks a preview text of the turn. It changes nothing in a private chat.
func (r *tgRenderer) maskOut(text string) string {
	o := r.ch.scanner()
	return o.mask(r.session(), r.chatID, text)
}

// Tail shows the elapsed time and the last output lines of a running terminal call of the
// main agent in the status message. The agent calls it only for a sink that implements
// agent.TailSink.
func (r *tgRenderer) Tail(read func() ([]byte, bool)) (stop func()) {
	return r.status.StartTail(r.ctx, Source{}, "terminal", read)
}

// ToolTime shows the elapsed time of a running tool call of the main agent on the line of
// its tool. It shows no output lines. The agent calls it only for a sink that implements
// agent.TimeSink.
func (r *tgRenderer) ToolTime(tool string) (stop func()) {
	return r.status.StartTail(r.ctx, Source{}, tool, nil)
}

// TurnContext ends the wait of an answer message for the send queue when ctx ends, for
// example at a /stop.
func (r *tgRenderer) TurnContext(ctx context.Context) {
	context.AfterFunc(ctx, r.stopDrain)
}

// begin starts the typing loop at the first event of the turn. A renderer that only sends
// an ack never starts it.
func (r *tgRenderer) begin() bool {
	r.mu.Lock()
	if r.done {
		r.mu.Unlock()
		return false
	}
	first := r.stopTyping == nil
	if first {
		r.stopTyping = r.ch.startTyping(r.ctx, r.chatID, r.threadID)
	}
	r.mu.Unlock()
	if first {
		r.ch.setActive(r)
		if r.handoff != nil {
			r.handoff()
		}
	}
	return true
}

func (r *tgRenderer) Delta(text string) {
	if !r.begin() {
		return
	}
	r.mu.Lock()
	r.cur.WriteString(text)
	r.mu.Unlock()
	r.stream.Delta(r.ctx, text)
}

func (r *tgRenderer) ToolStart(name, preview string) {
	if r.begin() {
		r.status.Add(r.ctx, Source{}, name, r.maskOut(preview), "")
	}
}

// GoalLine shows the goal line of a goal turn at the start of the turn.
func (r *tgRenderer) GoalLine(line string) {
	if r.begin() {
		r.status.SetGoalLine(r.ctx, r.maskOut(line))
	}
}

// Plan sends the plan message after a todo_list call of the main agent.
func (r *tgRenderer) Plan(before, after []tools.TodoItem) {
	if r.begin() {
		r.status.SetPlan(r.ctx, r.maskPlan(before), r.maskPlan(after))
	}
}

// maskPlan returns a copy of the plan items with the content masked.
func (r *tgRenderer) maskPlan(items []tools.TodoItem) []tools.TodoItem {
	if o := r.ch.scanner(); !o.active(r.chatID) || len(items) == 0 {
		return items
	}
	out := make([]tools.TodoItem, len(items))
	for i, it := range items {
		it.Content = r.maskOut(it.Content)
		out[i] = it
	}
	return out
}

func (r *tgRenderer) ToolEnd(string, bool) {}

func (r *tgRenderer) Boundary() {
	if !r.begin() {
		return
	}
	r.mu.Lock()
	if r.cur.Len() > 0 {
		r.prev.Reset()
		r.prev.WriteString(r.cur.String())
		r.cur.Reset()
	}
	r.mu.Unlock()
	r.stream.Boundary(r.ctx)
}

// Notice sends a status text as its own message.
func (r *tgRenderer) Notice(text string) {
	r.begin()
	r.Ack(text)
}

// Ack sends text at once as its own message.
func (r *tgRenderer) Ack(text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	text = r.maskOut(text)
	if _, err := r.ch.sendText(r.ctx, r.chatID, r.threadID, text, sendOpts{class: paceReply}); err != nil {
		r.ch.logger().Warn("telegram: cannot send the reply", "chat", r.chatID, "err", err.Error())
	}
}

// AckReply sends a command reply with its buttons. A reply with Edit set replaces the
// message of the pressed button, when there is one. Rich goes as a rich message, and Text is
// the fallback when Telegram refuses it. A reply with Silent set goes out with no sound. An
// edit ignores Silent.
func (r *tgRenderer) AckReply(rep gateway.Reply) {
	rep.Text, rep.Rich = r.maskOut(rep.Text), r.maskOut(rep.Rich)
	kb := cmdKeyboard(r.userID, rep.Buttons)
	if rep.Edit && r.editMsgID > 0 && r.editReply(rep, kb) {
		return
	}
	if rep.Rich != "" {
		p := SendRichMessageParams{ChatID: r.chatID, RichMessage: InputRichMessage{Markdown: rep.Rich}, ReplyMarkup: kb}
		if id, ok := ThreadParam(r.threadID, false); ok {
			p.MessageThreadID = id
		}
		_, err := replyClient(r.ch.C).SendRichMessage(r.ctx, p)
		if err == nil {
			return
		}
		r.ch.richFailure(err)
	}
	if strings.TrimSpace(rep.Text) == "" {
		return
	}
	if _, err := r.ch.sendText(r.ctx, r.chatID, r.threadID, rep.Text, sendOpts{keyboard: kb, class: paceReply, noSound: rep.Silent}); err != nil {
		r.ch.logger().Warn("telegram: cannot send the reply", "chat", r.chatID, "err", err.Error())
	}
}

// AckReplyHandle sends a busy ack with its buttons and returns a handle to edit it later. A
// reply with Rich or Edit set, or with no text, goes through AckReply and has no handle. A
// failed send has no handle.
func (r *tgRenderer) AckReplyHandle(rep gateway.Reply) gateway.AckHandle {
	rep.Text = r.maskOut(rep.Text)
	if rep.Rich != "" || rep.Edit || strings.TrimSpace(rep.Text) == "" {
		r.AckReply(rep)
		return nil
	}
	// An ack has one part, so sendText returns the ID of the ack message.
	id, err := r.ch.sendText(r.ctx, r.chatID, r.threadID, rep.Text, sendOpts{keyboard: cmdKeyboard(r.userID, rep.Buttons), class: paceReply})
	if err != nil {
		r.ch.logger().Warn("telegram: cannot send the reply", "chat", r.chatID, "err", err.Error())
		return nil
	}
	return &tgAckHandle{ch: r.ch, chatID: r.chatID, threadID: r.threadID, msgID: id, done: make(chan struct{})}
}

// ackEditTimeout is the limit of one busy ack edit. It also ends the 429 retry of the client.
const ackEditTimeout = 10 * time.Second

// tgAckHandle edits a busy ack that tgRenderer sent.
type tgAckHandle struct {
	ch       *Channel
	chatID   int64
	threadID string
	msgID    int
	once     sync.Once
	done     chan struct{}
}

func (h *tgAckHandle) MsgID() int { return h.msgID }

// Close edits the ack in a goroutine with a limit of ackEditTimeout. The edit has no
// keyboard, so the button goes away.
func (h *tgAckHandle) Close(text string) <-chan struct{} {
	h.once.Do(func() {
		if strings.TrimSpace(text) == "" {
			close(h.done)
			return
		}
		go func() {
			defer close(h.done)
			ctx, cancel := context.WithTimeout(context.Background(), ackEditTimeout)
			defer cancel()
			p := EditMessageTextParams{ChatID: h.chatID, MessageID: h.msgID}
			md := ToMarkdownV2(text)
			steps := []editStep{
				{md, "MarkdownV2", "ack_close"},
				{StripMarkdownV2(md), "", "ack_close_plain"},
			}
			log := h.ch.logger()
			if h.threadID != "" {
				log = log.With("thread", h.threadID)
			}
			err := editMDV2(ctx, func() *Client { return h.ch.C }, p, steps, log)
			if err != nil {
				h.ch.logger().Info("telegram: cannot edit the busy reply", "chat", h.chatID, "message", h.msgID, "err", err.Error())
			}
		}()
	})
	return h.done
}

// editReply replaces the message of the pressed button with rep. An edit to the same text
// is a success. It returns false when Telegram refuses the edit, for example because the
// message is too old. Then the caller sends a new message.
func (r *tgRenderer) editReply(rep gateway.Reply, kb *InlineKeyboardMarkup) bool {
	p := EditMessageTextParams{ChatID: r.chatID, MessageID: r.editMsgID, ReplyMarkup: kb}
	var richErr error
	if rep.Rich != "" {
		p.RichMessage = &InputRichMessage{Markdown: rep.Rich}
		_, err := r.ch.C.EditMessageText(r.ctx, p)
		if err == nil || isNotModified(err) {
			return true
		}
		richErr, p.RichMessage = err, nil
	}
	if strings.TrimSpace(rep.Text) == "" {
		return false
	}
	parts := finalParts(rep.Text)
	if len(parts) > 1 {
		// One message cannot hold the text.
		return false
	}
	steps := []editStep{
		{parts[0], "MarkdownV2", "edit_reply"},
		{StripMarkdownV2(parts[0]), "", "edit_reply_plain"},
	}
	log := r.ch.logger()
	if r.threadID != "" {
		log = log.With("thread", r.threadID)
	}
	err := editMDV2(r.ctx, func() *Client { return r.ch.C }, p, steps, log)
	if err != nil {
		r.ch.logger().Debug("telegram: cannot edit the reply, send a new message", "chat", r.chatID, "err", err.Error())
		return false
	}
	// The text edit worked, so the rich edit failed because of the rich message.
	if richErr != nil {
		r.ch.richFailure(richErr)
	}
	return true
}

// richFailure logs a failed rich message. Only the first failure logs at the warn level, so
// a Bot API server without rich messages does not fill the log.
func (ch *Channel) richFailure(err error) {
	if ch.richFailed.CompareAndSwap(false, true) {
		ch.logger().Warn("telegram: the rich message failed, send the text reply", "err", err.Error())
		return
	}
	ch.logger().Debug("telegram: the rich message failed, send the text reply", "err", err.Error())
}

// Done stops the typing loop, sends the final text, closes the status message, and sends
// the files of the answer. A paused end shows only the partial text, with no error part. A
// silent end sends no text and, as after a cancel, does not wait for the status queue.
func (r *tgRenderer) Done(final string, err error) {
	r.mu.Lock()
	if r.done {
		r.mu.Unlock()
		return
	}
	r.done = true
	stop := r.stopTyping
	cur, prev := r.cur.String(), r.prev.String()
	r.mu.Unlock()
	r.ch.clearActive(r)
	silent := gateway.SilentEnd(err)
	if silent {
		final = ""
	}
	// Stop the typing action first, so it does not show again after the answer.
	if r.handoff != nil {
		r.handoff()
	}
	if stop != nil {
		stop()
	}
	// After a tool round with no new text, the final can be the text of the closed segment,
	// which the chat shows already.
	full := final
	if full == "" {
		full = cur
	}
	if cur == "" && prev != "" {
		if rest, ok := strings.CutPrefix(final, prev); ok {
			final = strings.TrimSpace(rest)
		}
	}
	if final == "" {
		final = cur
	}
	clean, files := r.ch.Media.ExtractMedia(final)
	// send is the text for Finish. A stream with a mask masks the final text itself, and it
	// must get the raw text: the closed messages hold raw text in the committed part, so a
	// masked final text does not start with it and the stream sends the full answer again.
	send := clean
	if o := r.ch.scanner(); o.active(r.chatID) {
		sid := r.session()
		// The findings cover the full answer, and the send covers the open segment.
		fullClean := clean
		if full != final {
			fullClean, _ = r.ch.Media.ExtractMedia(full)
		}
		// A stream with a mask does not use p.text, so the plan scans the full answer only.
		scanSend := clean
		if r.stream.Mask != nil {
			scanSend = fullClean
		}
		p := o.plan(sid, r.chatID, fullClean, scanSend)
		var held []string
		files, held = r.ch.heldByScan(sid, r.chatID, files)
		if r.stream.Mask == nil {
			send = p.text
		}
		r.mu.Lock()
		r.findings, r.heldFiles, r.fullClean = p.findings, held, fullClean
		r.mu.Unlock()
	}
	if err != nil && !errors.Is(err, context.Canceled) && !gateway.PausedEnd(err) && !silent {
		send = strings.TrimSpace(send + "\n\nerror: " + r.errorText(err))
	}
	// A plan message that waits goes out above the answer. With the cleanup,
	// the messages that Close deletes do not go out.
	r.status.DropCleanupEntries(err == nil)
	if !errors.Is(err, context.Canceled) && !silent {
		r.status.Drain(r.ctx)
	}
	// The answer waits for the queue one time only, and not at all after a /stop.
	r.stopDrain()
	// An empty text makes the streamer use the streamed text without the media tags.
	ferr := r.stream.Finish(r.ctx, send)
	if ferr != nil {
		r.ch.logger().Warn("telegram: cannot send the answer", "chat", r.chatID, "err", ferr.Error())
	}
	r.status.Close(r.ctx, err == nil)
	if len(files) > 0 && r.ch.Out != nil {
		if serr := r.ch.Out.SendFiles(r.ctx, r.chatID, r.threadID, files); serr != nil {
			r.ch.logger().Warn("telegram: cannot send the files of the answer", "chat", r.chatID, "err", serr.Error())
		}
	}
	// A note for an answer that never went out gives a false "post" button.
	if ferr != nil {
		return
	}
	r.mu.Lock()
	found, held, orig := r.findings, r.heldFiles, r.fullClean
	r.mu.Unlock()
	r.ch.noteOwner(r.ctx, r.userID, r.chatID, r.threadID, r.chatTitle, orig, found, held, false)
}

// Progress adds the line of one tool call of a delegate_task child to the status message of
// the running turn of the session key. batch and child are the source of the call, so that
// each child of each batch gets its own lines. With no running turn, it does nothing.
func (ch *Channel) Progress(key string, batch uint64, child, tool, preview string) {
	ch.activeMu.Lock()
	r := ch.active[key]
	ch.activeMu.Unlock()
	if r != nil {
		r.status.Add(r.ctx, Source{Batch: batch, Child: child}, tool, r.maskOut(preview), "")
	}
}

// ChildTime shows the elapsed time of a tool call of a delegate_task child on the line of
// its tool in the status message of the running turn of the session key. batch and child
// are the source of the call, and tool is the name of the tool. With no running turn, it does nothing. The caller calls stop when
// the call ends.
func (ch *Channel) ChildTime(key string, batch uint64, child, tool string) (stop func()) {
	ch.activeMu.Lock()
	r := ch.active[key]
	ch.activeMu.Unlock()
	if r == nil {
		return func() {}
	}
	return r.status.StartTail(r.ctx, Source{Batch: batch, Child: child}, tool, nil)
}

func (ch *Channel) setActive(r *tgRenderer) {
	if r.key == "" {
		return
	}
	ch.activeMu.Lock()
	defer ch.activeMu.Unlock()
	if ch.active == nil {
		ch.active = map[string]*tgRenderer{}
	}
	ch.active[r.key] = r
}

func (ch *Channel) clearActive(r *tgRenderer) {
	ch.activeMu.Lock()
	defer ch.activeMu.Unlock()
	if ch.active[r.key] == r {
		delete(ch.active, r.key)
	}
}

// errorText returns the error text of a failed turn. A reply text of Tether Agent keeps its
// Markdown. A private chat gets the raw error, redacted, and a group gets a short cause with
// no part of the remote body. The text is then masked and escaped as user text. The mask of a
// group matches exact values, so it runs before the escape adds a backslash to a value.
func (r *tgRenderer) errorText(err error) string {
	if text, ok := gateway.ReplyText(err); ok {
		return text
	}
	group := gateway.IsGroupChat("telegram", strconv.FormatInt(r.chatID, 10))
	return gateway.EscapeMarkdown(r.maskOut(gateway.RawErrorText(err, r.ch.Redact, group)))
}
