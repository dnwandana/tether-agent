package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/dnwandana/tether-agent/internal/cron"
	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/media"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/telegram"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// alertScriptMax is the largest script file that the alert of a changed script sends.
const alertScriptMax = 1 << 20

// AddTelegram checks the bot token with getMe, builds the Telegram channel, and adds it to
// the gateway. A network error or a 5xx answer of getMe gets a retry with no limit. Only a
// bad token stops the start. It also gives the cron deliverer its send function, its home channel,
// and the target rule of telegram.allowed_chats.
// Only the gateway role calls it: the chat role never polls Telegram.
func (a *App) AddTelegram(ctx context.Context) (*telegram.Channel, error) {
	cfg := a.Cfg.Telegram
	if strings.TrimSpace(cfg.BotToken) == "" {
		return nil, errors.New("telegram: telegram.enabled is true, but no bot token is set. " +
			"Set telegram.bot_token in config.yaml, or set TELEGRAM_BOT_TOKEN in .env")
	}
	// One pace for all chats keeps the sends and edits of each chat inside the Telegram limits.
	c := &telegram.Client{Token: cfg.BotToken, BaseURL: a.telegramBaseURL, Log: a.Log, Pace: telegram.NewChatPace(),
		CallTimeout:   time.Duration(cfg.APITimeoutS) * time.Second,
		UploadTimeout: time.Duration(cfg.UploadTimeoutS) * time.Second}
	me, err := c.GetMeRetry(ctx, a.getMeWait)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("telegram: the gateway stopped before the bot token check (getMe) worked: %w", err)
		}
		return nil, fmt.Errorf("telegram: the bot token check (getMe) failed, so check telegram.bot_token: %w", err)
	}
	ffmpeg, _ := exec.LookPath("ffmpeg")
	// Static stickers go to the vision model. Nil Describe gives the fallback note.
	describe := a.stickerDescriber()
	var cronChats func(ctx context.Context) ([]string, error)
	if a.Cron != nil {
		// The migration log reads the cron jobs only when a chat moves, not at start.
		cronChats = func(ctx context.Context) ([]string, error) {
			jobs, err := a.Cron.List(ctx)
			if err != nil {
				return nil, err
			}
			return cronChatIDs(jobs), nil
		}
	}
	var heldCards *telegram.HeldCards
	if a.Sched != nil {
		a.titles = telegram.NewChatTitles(c, a.DB)
		a.titles.Log = a.Log
		a.heldCards = &telegram.HeldCards{C: c, Log: a.Log, Jobs: a.Cron, Send: a.sendHeld,
			OnResolved: a.publishHeld}
		heldCards = a.heldCards
	}
	ch, err := telegram.NewChannel(telegram.ChannelDeps{
		Cfg:  cfg,
		C:    c,
		DB:   a.DB,
		Pair: &telegram.Pairing{DB: a.DB, CodeTTL: time.Duration(cfg.PairingCodeTTLS) * time.Second},
		Inbox: &telegram.Inbox{
			C:        c,
			MediaDir: a.Agent.MediaInbox,
			// Voice notes go to the speech-to-text backend.
			Transcribe: a.Media.TranscribeFunc(),
			Describe:   describe,
			Stickers:   &telegram.KVStickers{DB: a.DB, Log: a.Log},
			Log:        a.Log,

			RichMediaLimit:     time.Duration(cfg.RichMediaTimeoutS) * time.Second,
			InlineTextMaxBytes: cfg.InlineTextMaxBytes,
			DescribeTimeout:    time.Duration(cfg.StickerDescribeTimeoutS) * time.Second,
		},
		Out: &telegram.Sender{C: c, ConvertVoice: telegram.FFmpegToOpusWithin(ffmpeg,
			time.Duration(cfg.VoiceConvertTimeoutS)*time.Second)},
		ToolPreviewChars: a.Cfg.Agent.ToolPreviewChars,
		// Media sets the local files that an answer can send (a port of Hermes
		// validate_media_delivery_path). The gateway.media_* keys set the policy.
		// A set TETHER_MEDIA_* variable wins. A nil policy sends no file.
		Media: media.NewPolicy(media.PolicyConfig{
			DataDir:      a.DataDir,
			Lookup:       security.EnvLookup(a.DotEnv.Snapshot()),
			Log:          a.Log,
			Strict:       a.Cfg.Gateway.MediaDeliveryStrict,
			AllowDirs:    a.Cfg.Gateway.MediaAllowDirs,
			TrustRecent:  a.Cfg.Gateway.MediaTrustRecentFiles,
			TrustRecentS: a.Cfg.Gateway.MediaTrustRecentS,
		}),
		Bot: me,
		Log: a.Log,
		// The approval message shows the wait of the gate. Zero config means the gate default.
		UI:         &telegram.Interactions{C: c, Log: a.Log, ApprovalTimeout: approvalWait(a.Cfg.Approvals.TimeoutS)},
		CronChats:  cronChats,
		SaveSecret: a.SaveSecret,
		Secrets:    &telegram.SecretCards{C: c, DB: a.DB, Log: a.Log},
		Outbound:   a.channelOutbound(),
		Partial:    a.Redactor.PartialExact,
		Redact:     a.Redactor.Redact,
		HeldCards:  heldCards,
		MoveModes:  a.Gate.MoveModeScopes,
		PrivateChat: func(chat int64) bool {
			return a.isPrivateTarget(context.Background(), cron.Target{Source: "telegram", ChatID: strconv.FormatInt(chat, 10)})
		},
		ChatSeen: func(c telegram.Chat, threadID int, topic string, exact bool) {
			if t := a.titles; t != nil {
				t.Put(c, threadID, topic, exact)
			}
		},
	})
	if err != nil {
		return nil, err
	}
	a.Telegram = ch
	a.Agent.ChatInfo = telegram.ChatInfo(cfg, me)
	// A group or topic session that members can read gets no bound-secrets entry.
	ownerOf := telegram.OwnerOf(cfg, func(uid string) bool {
		return ch.Pair.IsApproved(context.Background(), "telegram", uid)
	})
	a.Agent.SharedSession = func(s *sessions.Session) bool {
		_, shared := ownerOf(s)
		return shared
	}
	a.Gateway().Channels[ch.Name()] = ch
	// isOwner reads the lists and the pairing table, as the authorization of a message does.
	isOwner := func(ctx context.Context, userID string, group bool) (bool, error) {
		kind := telegram.KindDM
		if group {
			kind = telegram.KindGroup
		}
		var qerr error
		ok := telegram.IsOwner(cfg, telegram.Normalized{UserID: userID, Kind: kind}, func(id string) bool {
			approved, err := ch.Pair.Approved(ctx, "telegram", id)
			qerr = err
			return approved
		})
		if qerr != nil {
			return false, qerr
		}
		return ok, nil
	}
	// A limit wait starts with no owner present. OwnerOf cannot see a pairing that is gone.
	a.Gateway().Deps.LimitOwner = func(ctx context.Context, sess *sessions.Session, userID string) (bool, error) {
		if sess == nil || sess.Source != "telegram" {
			return true, nil
		}
		// Telegram gives a group a chat id below 0.
		group := strings.HasPrefix(sess.ChatID, "-")
		if userID == "" {
			if group {
				return false, nil
			}
			userID = sess.ChatID
		}
		return isOwner(ctx, userID, group)
	}
	if a.Sched != nil {
		a.Sched.Deliver.Send = func(ctx context.Context, to cron.Target, text string, files []string, noSound bool) error {
			return ch.Send(ctx, gateway.Target{Source: "telegram", ChatID: to.ChatID, ThreadID: to.ThreadID},
				gateway.Outbound{Text: text, Files: files, NoSound: noSound})
		}
		a.Sched.Deliver.OwnerHome = func(ctx context.Context) (cron.Target, bool) {
			id, ok := ch.HomeOwnerChat(ctx)
			if !ok {
				return cron.Target{}, false
			}
			return cron.Target{Source: "telegram", ChatID: strconv.FormatInt(id, 10)}, true
		}
		a.Sched.Deliver.TargetAllowed = a.cronTargetAllowed
		a.Sched.Deliver.OwnerFor = func(ctx context.Context, userID string) (cron.Target, bool) {
			// OwnerChat falls back to HomeOwnerChat when the user has no private chat of an owner.
			id, ok := ch.OwnerChat(ctx, userID)
			if !ok {
				return cron.Target{}, false
			}
			return cron.Target{Source: "telegram", ChatID: strconv.FormatInt(id, 10)}, true
		}
		a.Sched.Deliver.RefusedNote = func(ctx context.Context, j cron.Job, t cron.Target) string {
			name := j.Name
			if name == "" {
				name = j.ID
			}
			title := a.cronTargetInfo(ctx, t).Title
			if title == "" {
				title = t.ChatID
			}
			// The note escapes the values, so the exact-match redactor must run before it.
			return cronRefusedNote(a.Redactor.Redact(name), a.Redactor.Redact(title))
		}
		a.Sched.Deliver.Home = func(ctx context.Context, forCron bool) (cron.Target, bool) {
			t, ok := telegram.HomeTarget(ctx, a.DB, a.Cfg.Telegram, forCron)
			return cron.Target(t), ok
		}
		a.Sched.IsOwner = isOwner
		a.Sched.OwnerAlert = func(ctx context.Context, j cron.Job, reason, text, scriptPath string) {
			err := ch.SendOwnerReply(ctx, gateway.Reply{Text: gateway.EscapeMarkdown(text), Buttons: gateway.JobAlertButtons(j.ID)})
			if err != nil {
				a.Log.Warn("cron: owner alert not sent", "job", j.ID, "reason", reason, "err", err)
				return
			}
			if reason != cron.PauseScript || scriptPath == "" {
				return
			}
			data, ok := readAlertScript(scriptPath)
			if !ok {
				return
			}
			if err := ch.SendOwnerDocument(ctx, filepath.Base(scriptPath), data, ""); err != nil {
				a.Log.Warn("cron: owner alert file not sent", "job", j.ID, "reason", reason, "err", err)
			}
		}
	}
	a.Log.Info("telegram bot checked", "bot", me.Username)
	return ch, nil
}

// readAlertScript reads the script file for the alert of a changed script. It returns false
// for a file that it cannot read and for a file above alertScriptMax. The read has a limit,
// because the file can grow after the size check.
func readAlertScript(path string) ([]byte, bool) {
	// A fast path: a file that is already too large is not opened.
	info, err := os.Stat(path)
	if err != nil || info.Size() > alertScriptMax {
		return nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, alertScriptMax+1))
	if err != nil || len(data) > alertScriptMax {
		return nil, false
	}
	return data, true
}

// stickerDescriber returns the function that describes a static sticker with the vision
// model. The call has no session, so its usage goes to the aux session with no parent.
// It returns nil when no vision provider exists.
func (a *App) stickerDescriber() func(ctx context.Context, path, prompt string) (string, error) {
	vp, ok := tools.VisionProvider(a.Cfg, a.Providers)
	if !ok {
		return nil
	}
	return func(ctx context.Context, path, prompt string) (string, error) {
		return tools.DescribeImageWithin(ctx, vp, path, prompt, a.recordUsage, int64(a.Cfg.Media.VisionMaxBytes))
	}
}

// cronChatIDs returns the Telegram chat ids of jobs. A deliver of "telegram:<chat>[:<thread>]"
// gives <chat>. A deliver of "" or "origin" gives the origin chat of a Telegram job.
func cronChatIDs(jobs []cron.Job) []string {
	var ids []string
	for _, j := range jobs {
		if t, ok := cron.ParseDeliver(j.Deliver); ok {
			ids = append(ids, t.ChatID)
			continue
		}
		switch {
		case (j.Deliver == "" || j.Deliver == "origin") && j.Origin.Source == "telegram" && j.Origin.ChatID != "":
			ids = append(ids, j.Origin.ChatID)
		}
	}
	return ids
}
