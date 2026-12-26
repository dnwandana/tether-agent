package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/ctxmgr"
	"github.com/dnwandana/tether-agent/internal/goals"
	"github.com/dnwandana/tether-agent/internal/learn"
	"github.com/dnwandana/tether-agent/internal/memory"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/skills"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// Deps holds the shared parts that the channels and the commands use. The app package
// builds it, because gateway must not import app.
type Deps struct {
	Cfg   *config.Config
	Store *sessions.Store
	Agent *agent.Agent
	// Providers holds every provider entry by name. /model accepts only these names.
	Providers map[string]provider.Provider
	// Models keeps the model lists of the provider entries for /model. A nil cache
	// calls the provider each time.
	Models *provider.ModelCache
	Log    *slog.Logger
	// NewEnv returns the tool context of a session on a channel. Its Session state must be the
	// same for a session across turns. Nil gives a context with the session ids only.
	NewEnv func(sess *sessions.Session, channel string) *tools.Env
	// NewTurnEnv is NewEnv with the user of the turn, so a prompt of the turn binds to that
	// user. Nil uses NewEnv.
	NewTurnEnv func(sess *sessions.Session, channel, userID string) *tools.Env
	// BeforeNew runs before /new replaces the session of a key. It can be nil.
	BeforeNew func(ctx context.Context, old *sessions.Session)
	// AfterDelete runs after /delete removes a session, for example to free the state of
	// the session in memory. It can be nil.
	AfterDelete func(sessionID string)
	// CancelKey cancels the background work of a key, for example the background
	// delegate_task children. /stop, /new, and /reset call it. It can be nil.
	CancelKey func(key string)
	// CLIAsk is the approval prompt and the clarify prompt of the CLI. CLI.Run makes it
	// read through the REPL input. It can be nil.
	CLIAsk *CLIAsk
	// Goals runs the /goal loop. Nil turns the feature off, so a gateway with no goals works
	// as before.
	Goals *goals.Manager
	// SendNotice sends a goal notice that has no turn, for example after a restart or a
	// wake, with the buttons of r for the user of sess. Nil sends the text only.
	SendNotice func(ctx context.Context, key string, sess *sessions.Session, r Reply) error
	// Skills loads the skills for the skill commands. The app sets it to the Load method of
	// the skill catalog. Nil turns the skill commands off. It reads the skill folders, so
	// the gateway does not call it in accept, under Gateway.mu, or at startup.
	Skills func() ([]skills.Skill, []skills.Warning, error)
	// SkillRead records a read of a skill by a skill command. The app sets it. Nil records
	// nothing.
	SkillRead func(ctx context.Context, name, sessionID string)
	// EnvStatus returns the status of each env name of a skill for the skill command text.
	// Nil gives "not set" for each name.
	EnvStatus func(names []string) []string
	// OwnerOf gives the owner flag and the shared flag of a turn that has no sender, for
	// example a resumed turn. The channel sets it. Nil gives owner, not shared.
	OwnerOf func(sess *sessions.Session) (owner, shared bool)
	// SecurityGate is the approval gate of the process. The goal gate commands log through it.
	// Nil logs nothing.
	SecurityGate *security.Gate
	// Redact masks the known secrets in a text for a chat, for example a raw provider error
	// in the reply of a failed turn. The app sets it to the redactor of the process. Nil
	// redacts nothing.
	Redact func(string) string
	// ModeOf returns the /mode value of a scope. The app sets it to Gate.ModeOf. Nil gives
	// guarded.
	ModeOf func(ctx context.Context, scope string) string
	// ModesNoticeOnce reports true one time for each install that did not get the current
	// notices of the approval modes. The gateway still sends its own notice when an owner chat
	// exists on Telegram. Nil gives false.
	ModesNoticeOnce func(ctx context.Context) bool
	// Doctor runs the shared in-process doctor at most once a minute. It returns the checks,
	// the time of the run, and cached true when the result is the one of an earlier run.
	// The app sets it only in the gateway role. Nil makes /doctor reply at once that doctor
	// is not available. A hook that returns no checks and a zero time gives the same reply.
	Doctor func(ctx context.Context) (checks []DoctorCheck, at time.Time, cached bool)
	// TurnAnswered runs after each turn that ends with a reply, after the reply goes out. The
	// app sets it to end the probation of an update. Nil does nothing.
	TurnAnswered func()
	// Learn holds the parts of the change notices and of the memory and skill commands.
	// Nil turns the notice buttons off, and a card goes out as plain text.
	Learn *LearnDeps
	// Checkpoints lists, previews, and restores the file checkpoints for /rollback. Nil means
	// that checkpoints are off.
	Checkpoints CheckpointSource
	// TasksRunning reports whether a turn, a background delegation batch, or a cron agent run
	// is active. /rollback refuses a restore while it is true. Nil means that no task runs.
	TasksRunning func() bool
	// BackgroundProcs returns the background commands that this process started, also the
	// exited ones. /rollback shows the commands that still run. Nil means no list.
	BackgroundProcs func() []tools.ProcInfo
	// LimitOwner reports whether userID is still an owner of sess, before a wait starts a
	// turn. Nil means owner. An error leaves the row for the next tick.
	LimitOwner func(ctx context.Context, sess *sessions.Session, userID string) (bool, error)
}

// limitWaitMax returns the longest wait for the reset of a limit. 0 means that the waits are
// off.
func (d *Deps) limitWaitMax() time.Duration {
	if d == nil || d.Cfg == nil {
		return 0
	}
	return time.Duration(d.Cfg.Agent.LimitWaitMaxS) * time.Second
}

// LearnDeps holds what /notice, /memory, and /skills need to read and undo the changes.
type LearnDeps struct {
	// Memory is the memory store. Its History reads the rows that Undo and Redo use.
	Memory *memory.Store
	// Notices stores the change cards.
	Notices *learn.Notices
	// Held stores the memory writes that wait for the owner.
	Held *learn.Held
	// Skills is the skill manager. UndoCopy and RedoCopy use it.
	Skills *skills.Manager
	// Curator archives and restores the skills nobody reads.
	Curator *skills.Curator
	// Copies reads the copy rows of the skill changes.
	Copies skills.CopyRecorder
	// Tidy runs /memory tidy for sess and sends the change cards to card.
	Tidy func(ctx context.Context, sess *sessions.Session, card func(agent.Notice)) error
	// GroupHasMember reports whether the group of key has a member that is not the owner.
	// Nil means no.
	GroupHasMember func(ctx context.Context, key string) bool
	// SendPrivate sends r to the private chat of the owner for the group of key.
	SendPrivate func(ctx context.Context, key string, r Reply) error
	// SendOwner sends r to the owner with no turn.
	SendOwner func(ctx context.Context, r Reply) error
	// RefreshMenu makes the channel read the skill list again, for example for the
	// command menu of Telegram.
	RefreshMenu func(ctx context.Context)
}

// TurnInput is the input of one agent turn that a channel starts.
type TurnInput struct {
	Text    string
	Images  []provider.Image
	Channel string
	// UserID is the sender of the message of the turn, also in a shared session. It is ""
	// for a goal turn, a resumed turn, a system turn, and a merged text of several senders.
	UserID string
	Sink   agent.Sink
	Steer  *agent.SteerQueue
	// Notify receives the notices of the background reviews of the turn, and the change
	// line when Card is nil. Wrap the send function with agent.HoldNotices, so that a
	// notice waits for the answer. It can be nil.
	Notify func(text string)
	// OnSteerRead runs after the agent reads the steer texts up to seq. It can be nil.
	OnSteerRead func(seq uint64)
	// Slash is true when the sender typed Text as a slash command that is not a built-in.
	// Turn then runs the skill of the command, when the channel has one. A goal text, a
	// steer, or a system text has Slash false, also when it starts with "/".
	Slash bool
	// Owner is true when the text of the turn comes from an owner. The zero value is a
	// member turn.
	Owner bool
	// Shared is true when all users of the chat or the topic share the session.
	Shared bool
	// Card receives the change line and the change cards of the turn. Wrap the send
	// function with agent.HoldCards, so that a line or a card waits for the answer. It can
	// be nil.
	Card func(agent.Notice)
	// Force makes the first model call of the turn also try the entries that the chain
	// skips after a usage limit.
	Force bool
	// ReuseNote makes the turn use the last stored row in place of a new user row, when
	// that row has the same text. Thus many tries keep one row in the history.
	ReuseNote bool
	// Limit is true for a turn that continues work after a usage limit. The notices of the
	// sink wait for the first good stream event, and the reviews get no user turn.
	Limit bool
	// OnStream runs one time, at the first stream event of the turn that is not an error,
	// before the first text. It can be nil.
	OnStream func()
	// OutsideFacts holds the outside facts of the turn that stopped. The turn starts with
	// them.
	OutsideFacts tools.OutsideFacts
}

// Turn runs one agent turn for sess with the toolsets of the channel. After a turn with
// an answer, it sets the session title when the title is empty. The title comes from the
// user text. For a turn with Limit, the user text is a note of the program, so the title
// comes from the first owner words of the session.
func (d *Deps) Turn(ctx context.Context, sess *sessions.Session, in TurnInput) (agent.TurnResult, error) {
	log := d.logger()
	t := agent.Turn{
		Session:      sess,
		UserText:     in.Text,
		Images:       in.Images,
		Toolsets:     d.Toolsets(in.Channel),
		Sink:         in.Sink,
		Steer:        in.Steer,
		Notify:       in.Notify,
		Card:         in.Card,
		OnSteerRead:  in.OnSteerRead,
		Member:       !in.Owner,
		Shared:       in.Shared,
		Force:        in.Force,
		ReuseNote:    in.ReuseNote,
		Limit:        in.Limit,
		OnStream:     in.OnStream,
		OutsideFacts: in.OutsideFacts,
	}
	if !in.Owner {
		// A member in a shared session keeps the channel schemas, so the prompt cache stays
		// valid. The turn refuses the tools outside the member set.
		if in.Shared {
			t.MemberTools = d.memberToolsets(in.Channel)
		} else {
			t.Toolsets = d.memberToolsets(in.Channel)
		}
	}
	if d.NewTurnEnv != nil {
		t.Env = d.NewTurnEnv(sess, in.Channel, in.UserID)
	} else if d.NewEnv != nil {
		t.Env = d.NewEnv(sess, in.Channel)
	}
	if t.Env != nil {
		t.Env.Member = !in.Owner
	}
	// The mode is read one time for the turn, so a /mode change applies at the next turn.
	scope := ModeScope(sess)
	if t.Env != nil {
		t.Env.ModeScope = scope
	}
	if d.ModeOf != nil {
		t.Mode = d.ModeOf(ctx, scope)
	}
	if t.Mode == security.ModeReadOnly {
		t.RemoveTools = append(t.RemoveTools, d.Agent.Tools.ReadOnlyHidden()...)
	}
	t.UserText = d.userText(ctx, sess, in)
	// The progress lines of the delegate_task children go through the CLI sink. Its lock
	// keeps each line apart from the streamed answer text. The CLI does not group the
	// lines, so it does not use the batch number. A channel with its own progress
	// function, for example Telegram, keeps that function.
	if cs, ok := in.Sink.(*CLISink); ok && t.Env != nil && t.Env.Progress == nil {
		t.Env.Progress = func(_ uint64, child, tool, preview string) {
			cs.Notice(tools.ChildProgressLine(child, tool, preview))
		}
	}
	log.Info("turn start", "session", sess.ID, "channel", in.Channel)
	start := time.Now()
	res, err := d.Agent.RunTurn(ctx, t)
	attrs := []any{"session", sess.ID, "channel", in.Channel, "tool_rounds", res.ToolRounds,
		"input_tokens", res.Usage.PromptTokens(),
		"cache_read_tokens", res.Usage.CacheReadTokens, "cache_write_tokens", res.Usage.CacheWriteTokens, "output_tokens", res.Usage.OutputTokens,
		"first_token_ms", res.Usage.FirstTokenMS, "total_ms", time.Since(start).Milliseconds()}
	if err != nil {
		attrs = append(attrs, "err", err.Error())
	}
	log.Info("turn end", attrs...)
	if err == nil && res.Final != "" && d.Store != nil {
		title := in.Text
		if in.Limit {
			title = d.Agent.TitleText(context.WithoutCancel(ctx), sess.ID)
		}
		if terr := d.Store.SetTitleIfEmpty(context.WithoutCancel(ctx), sess.ID, title); terr != nil {
			log.Warn("cannot set the session title", "session", sess.ID, "err", terr.Error())
		}
	}
	return res, err
}

// userText returns the user text of the turn. A marked slash text that names a skill of
// the channel gives the skill invocation text. Any other text stays as it is.
func (d *Deps) userText(ctx context.Context, sess *sessions.Session, in TurnInput) string {
	if !in.Slash {
		return in.Text
	}
	name, args, ok := IsCommand(in.Text)
	if !ok {
		return in.Text
	}
	// This is the only read of the skill folders in the turn.
	sc, ok := ResolveSkill(d.SkillCommandsForSender(in.Channel, in.Owner), name)
	if !ok {
		return in.Text
	}
	if d.SkillRead != nil {
		d.SkillRead(ctx, sc.Skill.Name, sess.ID)
	}
	body := skills.SubstituteTemplateVars(sc.Skill.Body, sc.Skill.Dir, sess.ID)
	body = d.cutSkillBody(body)
	d.logger().Info("skill command", "session", sess.ID, "skill", sc.Skill.Name, "channel", in.Channel)
	return tools.SkillInvocationText(sc.Skill, body, args, d.EnvStatus)
}

// cutSkillBody cuts a skill body to the limit of a tool output, like a skill_view result.
// The full body goes to a spill file. When the spill write fails, the body is cut with no
// copy.
func (d *Deps) cutSkillBody(body string) string {
	max := config.Default().Context.ToolOutputMaxChars
	if d.Cfg != nil {
		max = d.Cfg.Context.ToolOutputMaxChars
	}
	out, err := ctxmgr.Truncate(body, max, d.Agent.SpillDir)
	if err == nil {
		return out
	}
	d.logger().Warn("skill command: cannot write the spill file; the skill body is cut without a copy",
		"dir", d.Agent.SpillDir, "err", err.Error())
	return cutBodyNoSpill(ctxmgr.SanitizeUTF8(body), max)
}

// cutBodyNoSpill keeps the head (60%) and the tail (30%) of s, with a marker and no spill
// path. The marker is the one of a tool output that the agent cannot spill.
func cutBodyNoSpill(s string, max int) string {
	r := []rune(s)
	head, tail := max*6/10, max*3/10
	return string(r[:head]) +
		fmt.Sprintf("\n[… %d chars omitted. The full output could not be saved.]\n", len(r)-head-tail) +
		string(r[len(r)-tail:])
}

// Toolsets returns the allowed toolsets of the channel from the toolsets config.
func (d *Deps) Toolsets(channel string) map[string]bool {
	if d.Cfg == nil {
		def := config.Default()
		return tools.Resolve(def.Toolsets[channel], nil, nil)
	}
	return tools.Resolve(d.Cfg.Toolsets[channel], nil, nil)
}

// memberToolsets returns the toolsets of a member turn on the channel. It is the part of
// the channel toolsets that the member list allows.
func (d *Deps) memberToolsets(channel string) map[string]bool {
	cfg := d.Cfg
	if cfg == nil {
		def := config.Default()
		cfg = &def
	}
	return tools.MemberToolsets(cfg.Toolsets[channel], cfg.Toolsets["member"])
}

// ownerOf returns the owner flag and the shared flag of a turn with no sender. A nil Deps,
// a nil hook, or a nil session gives owner, not shared.
func (d *Deps) ownerOf(sess *sessions.Session) (owner, shared bool) {
	if d == nil || d.OwnerOf == nil || sess == nil {
		return true, false
	}
	return d.OwnerOf(sess)
}

// toolLine returns the progress line of a tool call. A nil Deps or a nil Cfg uses the
// default preview limit.
func (d *Deps) toolLine(tool, preview string) string {
	limit := 0
	if d != nil && d.Cfg != nil {
		limit = d.Cfg.Agent.ToolPreviewChars
	}
	return tools.ToolLine("all", tool, preview, "", limit)
}

func (d *Deps) logger() *slog.Logger {
	if d.Log != nil {
		return d.Log
	}
	return slog.Default()
}
