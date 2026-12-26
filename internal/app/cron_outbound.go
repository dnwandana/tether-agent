package app

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/dnwandana/tether-agent/internal/cron"
	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/telegram"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// heldExpiry is the age at which a held row ends.
const heldExpiry = 24 * time.Hour

// errNoOwnerChat means that no private chat of an owner exists for a card or a note.
var errNoOwnerChat = errors.New("no private chat of an owner exists")

// isPrivateTarget reports whether a send to t stays with the owner. A target with no source is
// not private, so the delivery scan covers it.
func (a *App) isPrivateTarget(ctx context.Context, t cron.Target) bool {
	ch := a.ownerChannel()
	return security.IsPrivateTarget(t.Source, t.ChatID, func(id int64) bool {
		return ch.IsOwnerPrivateChat(ctx, id)
	}, a.Cfg.Outbound.PrivateChats)
}

// ownerChannel returns the Telegram channel for the owner rules. The chat role has no channel,
// so it gets a channel with only the config and the database.
func (a *App) ownerChannel() *telegram.Channel {
	if a.Telegram != nil {
		return a.Telegram
	}
	// The literal needs only the owner check. It never handles a button press, so it does not
	// need the hooks of telegram.NewChannel.
	return &telegram.Channel{Cfg: a.Cfg.Telegram, DB: a.DB, Pair: &telegram.Pairing{DB: a.DB}}
}

// deliveryScan returns the scan of a delivery to a target that is not private, or nil when
// outbound.scan is false.
func (a *App) deliveryScan() func(text string, handles []string) (string, []security.Finding) {
	if !a.Cfg.Outbound.Scan {
		return nil
	}
	return func(text string, handles []string) (string, []security.Finding) {
		found := security.Scan(text, a.Redactor, handles)
		return security.RedactFindings(text, found), found
	}
}

// channelOutbound returns the scan of the Telegram channel, or nil when outbound.scan is false.
func (a *App) channelOutbound() func(sid string, chat int64, text string) (string, []security.Finding) {
	if !a.Cfg.Outbound.Scan {
		return nil
	}
	return func(sid string, _ int64, text string) (string, []security.Finding) {
		var handles []string
		if a.Agent != nil && a.Agent.Handles != nil {
			handles = a.Agent.Handles.Values(sid)
		}
		found := security.Scan(text, a.Redactor, handles)
		return security.RedactFindings(text, found), found
	}
}

// kindMemberChat is the kind of a private chat with no known owner.
const kindMemberChat = "private chat of a member"

// targetInfo returns the kind and the title of t. A failed getChat gives the chat id as the title.
func targetInfo(ctx context.Context, t cron.Target, c *telegram.ChatTitles) cron.TargetInfo {
	info := cron.TargetInfo{Title: t.ChatID}
	id, err := strconv.ParseInt(t.ChatID, 10, 64)
	switch {
	case t.ThreadID != "":
		info.Kind = "topic"
	case err == nil && id > 0:
		info.Kind = kindMemberChat
	default:
		info.Kind = "group"
	}
	if err != nil || c == nil || c.C == nil || t.Source != "telegram" {
		return info
	}
	chat, ok := c.Get(ctx, id)
	if !ok {
		return info
	}
	if t.ThreadID == "" {
		switch chat.Type {
		case "private":
			info.Kind = kindMemberChat
		case "channel":
			info.Kind = "channel"
		default:
			info.Kind = "group"
		}
	}
	for _, s := range []string{chat.Title, chat.FirstName, chat.Username} {
		if s != "" {
			info.Title = s
			break
		}
	}
	return info
}

// cronTargetInfo is targetInfo with the client of the Telegram channel and a cache of 1 h.
// It names the private chat of an owner as such. A delivery reads no info for that chat, so
// only the card of a new delivery target shows this kind.
func (a *App) cronTargetInfo(ctx context.Context, t cron.Target) cron.TargetInfo {
	info := targetInfo(ctx, t, a.titles)
	if id, err := strconv.ParseInt(t.ChatID, 10, 64); err == nil && t.Source == "telegram" &&
		info.Kind == kindMemberChat && a.ownerChannel().IsOwnerPrivateChat(ctx, id) {
		info.Kind = "private chat of an owner"
	}
	return info
}

// cronNoteText returns the owner note of a delivery that the scan masked.
func cronNoteText(n cron.Note) string {
	title := n.TargetTitle
	if title == "" {
		title = n.Target.ChatID
	}
	noun := "items"
	if len(n.Findings) == 1 {
		noun = "item"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "🛡️ Job \"%s\": I masked %d %s in the delivery to \"%s\":", n.Job.Name, len(n.Findings), noun, title)
	for _, f := range n.Findings {
		b.WriteString("\n• ")
		if strings.HasPrefix(f.Label, "[") && strings.HasSuffix(f.Label, "]") {
			b.WriteString(strings.TrimSuffix(strings.TrimPrefix(f.Label, "["), "]"))
		} else {
			b.WriteString(f.Kind)
			b.WriteString(" ")
			b.WriteString(f.Label)
		}
	}
	return b.String()
}

// ownerChatFor returns the owner chat for a card or a note. It logs a warning that names the job
// when no chat exists.
func (a *App) ownerChatFor(ctx context.Context, job string) (int64, error) {
	if a.Telegram != nil {
		if id, ok := a.Telegram.HomeOwnerChat(ctx); ok {
			return id, nil
		}
	}
	a.Log.Warn("cron: no private chat of an owner exists, so the delivery of the job is blocked", "job", job)
	return 0, fmt.Errorf("cron: job %s: %w", job, errNoOwnerChat)
}

// sendCronNote sends the note to the owner's private chat, with the button that posts the original.
func (a *App) sendCronNote(ctx context.Context, n cron.Note) error {
	chat, err := a.ownerChatFor(ctx, n.Job.Name)
	if err != nil {
		return err
	}
	p := telegram.SendMessageParams{ChatID: chat, Text: cronNoteText(n), DisableNotification: n.NoSound}
	if n.HeldID != "" {
		p.ReplyMarkup = &telegram.InlineKeyboardMarkup{InlineKeyboard: [][]telegram.InlineKeyboardButton{
			{{Text: "✅ Post the full text there", CallbackData: "hs:" + n.HeldID + ":s"}}}}
	}
	m, err := a.Telegram.C.SendMessage(ctx, p)
	if err != nil {
		return fmt.Errorf("cron: send the note of job %s: %w", n.Job.Name, err)
	}
	if n.HeldID != "" {
		return a.Sched.Deliver.Held.SetCard(ctx, n.HeldID, strconv.FormatInt(chat, 10), m.MessageID)
	}
	return nil
}

// holdDelivery posts the held card to the owner's private chat and saves the card id in the row.
func (a *App) holdDelivery(ctx context.Context, h cron.HeldSend, card cron.HeldCardInfo) error {
	chat, err := a.ownerChatFor(ctx, card.JobName)
	if err != nil {
		return err
	}
	id, err := a.heldCards.Post(ctx, chat, telegram.HeldCard{ID: h.ID, JobName: card.JobName,
		TargetTitle: card.TargetTitle, TargetKind: card.TargetKind, Reason: card.Reason, Text: h.Text,
		Sources: card.Sources, Kind: "hold"})
	if err != nil {
		return fmt.Errorf("cron: post the held card of job %s: %w", card.JobName, err)
	}
	if err := a.Sched.Deliver.Held.SetCard(ctx, h.ID, strconv.FormatInt(chat, 10), id); err != nil {
		return err
	}
	a.publishHeld(h.ID)
	return nil
}

// errHeldTelegramOff is the answer of a dashboard Post when Telegram is off.
//
//lint:ignore ST1005 The dashboard shows this text to the owner as it is.
var errHeldTelegramOff = errors.New("Telegram is off, so the text cannot be posted. Drop it, or turn Telegram on.")

// editHeldCard replaces the text of the Telegram card of h with result and removes the
// buttons. It does nothing when Telegram is off or the row has no card.
func (a *App) editHeldCard(h cron.HeldSend, result string) {
	if h.CardMsgID == 0 || a.Telegram == nil {
		return
	}
	chat, err := strconv.ParseInt(h.CardChat, 10, 64)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := a.Telegram.C.EditMessageText(ctx, telegram.EditMessageTextParams{
		ChatID: chat, MessageID: h.CardMsgID, Text: result}); err != nil {
		a.Log.Warn("cron: cannot edit the card of a held send", "job", h.JobID, "err", err.Error())
	}
}

// resolveHeld posts or drops a held send for the dashboard. It skips the card-chat check of
// the Telegram tap, and it edits the Telegram card of the row.
func (a *App) resolveHeld(ctx context.Context, id, action string) (string, error) {
	if action == "post" && a.Telegram == nil {
		return "", errHeldTelegramOff
	}
	result, err := cron.ResolveHeld(ctx, a.Cron, id, action, a.sendHeld, a.editHeldCard)
	if result != "" {
		a.publishHeld(id)
	}
	return result, err
}

// publishHeld tells the open dashboard pages that the held send id changed. It does
// nothing when the dashboard is off.
func (a *App) publishHeld(id string) {
	a.publishDashboard("held", map[string]any{"id": id})
}

// cronTargetAllowed reports whether a cron output can go to t for a job whose origin chat is
// originChat. It refuses only an origin group that a non-empty telegram.allowed_chats does not
// hold. With telegram.guest_mode, the inbound gate still serves such a group, so the rule
// permits it. With no Telegram channel, it permits each target.
func (a *App) cronTargetAllowed(t cron.Target, originChat string) bool {
	if a.Telegram == nil {
		return true
	}
	if t.Source != "telegram" {
		return true
	}
	if id, err := strconv.ParseInt(t.ChatID, 10, 64); err != nil || id >= 0 {
		return true
	}
	if t.ChatID != originChat {
		return true
	}
	if a.Telegram.Cfg.GuestMode {
		return true
	}
	return telegram.ChatAllowed(a.Telegram.Cfg, t.ChatID)
}

// sendHeld sends a held row to its target. A row of kind "original" skips the channel scan.
// A row whose target the cron target rule refuses is refused for good, with cron.HeldRefused.
func (a *App) sendHeld(ctx context.Context, h cron.HeldSend) error {
	src, rest, _ := strings.Cut(h.Target, ":")
	chat, thread, _ := strings.Cut(rest, ":")
	t := cron.Target{Source: src, ChatID: chat, ThreadID: thread}
	origin := chat
	if j, err := a.Cron.Get(ctx, h.JobID); err == nil {
		origin = j.Origin.ChatID
	}
	if !a.cronTargetAllowed(t, origin) {
		title := h.TargetTitle
		if title == "" {
			title = chat
		}
		return cron.HeldRefused(heldRefusedText(title))
	}
	return a.Telegram.Send(ctx, gateway.Target{Source: src, ChatID: chat, ThreadID: thread},
		gateway.Outbound{Text: h.Text, Raw: h.Kind == "original"})
}

// logDeliveryDecision writes the model_guard decision of a delivery to approval_log.
func (a *App) logDeliveryDecision(ctx context.Context, j cron.Job, decision, reason string) {
	a.Gate.RecordDecision(ctx, security.ApprovalRequest{Kind: "cron", Tool: "cron_delivery", Command: reason,
		JobName: j.Name, LogScope: jobLogScope(j)}, decision, "model-guard", "")
}

// jobLogScope returns the log scope of the origin chat of the job j, or "" when the job has no origin chat.
func jobLogScope(j cron.Job) string {
	if j.Origin.Source == "telegram" && j.Origin.ChatID != "" {
		return gateway.ScopeFor("telegram", j.Origin.ChatID, j.Origin.ThreadID)
	}
	return ""
}

// tickTask is one named task of the scheduler tick.
type tickTask struct {
	name string
	run  func(ctx context.Context)
}

// newTickTasks returns the tasks of the tick in run order. The weekly copy comes first, so a
// failed claim of the held sends cannot skip it.
func (a *App) newTickTasks() []tickTask {
	skillScan := &throttle{every: skillScanEvery}
	disk := &throttle{every: diskNoticeEvery}
	return []tickTask{
		{"snapshot", func(ctx context.Context) {
			a.startWeeklySnapshot(ctx, time.Now(), func() bool { return len(a.Gateway().BusyKeys()) > 0 })
		}},
		{"learn", a.sweepLearn},
		{"curator", func(ctx context.Context) { a.curatorTick(ctx, a.now()) }},
		{"skillscan", func(ctx context.Context) { a.skillScanTick(ctx, skillScan) }},
		{"ckprune", a.pruneCheckpoints},
		{"held", a.sweepHeldSends},
		{"limitwaits", func(ctx context.Context) { a.Gateway().ContinueLimits(ctx, a.now()) }},
		{"disk", func(context.Context) { a.disk.job.start(disk, a.now(), a.checkDiskSpace) }},
	}
}

// tick runs each task of a.tickTasks in order. A panic in one task is logged and does not
// stop the next task.
func (a *App) tick(ctx context.Context) {
	for _, k := range a.tickTasks {
		func() {
			defer func() {
				if r := recover(); r != nil {
					a.Log.Error("cron: a tick task failed", "task", k.name, "panic", r)
				}
			}()
			k.run(ctx)
		}()
	}
}

// sweepHeldSends ends each held send older than 24 h and edits its card to "Expired.".
func (a *App) sweepHeldSends(ctx context.Context) {
	held := a.Sched.Deliver.Held
	rows, err := held.ClaimExpired(ctx, time.Now().Add(-heldExpiry))
	if err != nil {
		a.Log.Warn("cron: cannot sweep the held sends", "err", err.Error())
		return
	}
	for _, h := range rows {
		if h.Kind == "hold" && h.RunID != 0 {
			if err := a.Cron.UpdateRunDelivery(ctx, h.RunID, cron.DeliveryExpired); err != nil {
				a.Log.Warn("cron: cannot mark the run of an expired held send", "job", h.JobID, "err", err.Error())
			}
		}
		a.editHeldCard(h, "Expired.")
	}
}

// draftPrivateTarget reports whether the deliver value of a cronjob call stays with the owner.
func (a *App) draftPrivateTarget(ctx context.Context, env *tools.Env, deliver string) bool {
	switch d := strings.TrimSpace(deliver); {
	case d == "local":
		return true
	case strings.HasPrefix(d, "telegram:"):
		t, ok := cron.ParseDeliver(d)
		return ok && a.Cron.IsPrivate(ctx, t)
	}
	// An empty value and "origin" use the chat of the session. The run checks the home target again.
	if env != nil && env.Channel == "telegram" {
		sess, err := a.Store.Get(ctx, env.SessionID)
		if err != nil || sess == nil {
			return false
		}
		return a.Cron.IsPrivate(ctx, cron.Target{Source: "telegram", ChatID: sess.ChatID, ThreadID: sess.ThreadID})
	}
	src := ""
	if env != nil {
		src = env.Channel
	}
	// A call with no channel counts as local, as before.
	if src == "" {
		src = "local"
	}
	return a.Cron.IsPrivate(ctx, cron.Target{Source: src})
}
