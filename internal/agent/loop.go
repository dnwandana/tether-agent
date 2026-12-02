// Package agent runs the agent loop: model calls, tool rounds, the steer queue, and the
// system prompt.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/ctxmgr"
	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/memory"
	"github.com/dnwandana/tether-agent/internal/obs"
	"github.com/dnwandana/tether-agent/internal/pricing"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// NoteStopped ends the summary of a child that used all its tool rounds.
const NoteStopped = "[stopped: max tool rounds reached]"

// NoteSummaryRequest is the user message at the end of the summary request. The loop sends
// it but does not save it. The text is the Hermes text, word for word
// (agent/context_compressor.py:342-345).
const NoteSummaryRequest = "You've reached the maximum number of tool-calling iterations allowed. Please provide a final response summarizing what you've found and accomplished so far, without calling any more tools."

// NoteLimitNotice is the notice to the user before the summary call. %d is the limit.
const NoteLimitNotice = "⚠️ This turn used all %d tool rounds. The model now writes a summary."

// NoteCompacted is the notice to the user after an automatic compaction. The values are
// the replaced message count and the context size before and after, from obs.HumanTokens.
const NoteCompacted = "🗜 Context compacted. %d messages → 1 summary. Context: ~%s → ~%s tokens."

// NoteCompactionStopped is the warning to the user when automatic compaction stops. %d is
// the effective limit of context.compact_max_ineffective.
const NoteCompactionStopped = "⚠️ Automatic compaction stopped. After %d compactions in a row, the context is still over the compaction trigger. The system prompt and the tools can be too large for this model. Automatic compaction starts again when the context is under the compaction trigger. Send /new to start a new session."

// NoteCompactionStoppedOne is NoteCompactionStopped for the limit 1.
const NoteCompactionStoppedOne = "⚠️ Automatic compaction stopped. After 1 compaction, the context is still over the compaction trigger. The system prompt and the tools can be too large for this model. Automatic compaction starts again when the context is under the compaction trigger. Send /new to start a new session."

// NoteCompactionCapStopped is the warning to the user when compaction at
// context.compact_at_tokens stops, and automatic compaction waits for the ratio trigger. %d
// is the effective limit of context.compact_max_ineffective.
const NoteCompactionCapStopped = "⚠️ Compaction at `context.compact_at_tokens` stopped. After %d compactions in a row, the context is still over this number of tokens. Automatic compaction now waits for `context.compact_threshold` of the context window. A larger `context.compact_at_tokens` stops this warning."

// NoteCompactionCapStoppedOne is NoteCompactionCapStopped for the limit 1.
const NoteCompactionCapStoppedOne = "⚠️ Compaction at `context.compact_at_tokens` stopped. After 1 compaction, the context is still over this number of tokens. Automatic compaction now waits for `context.compact_threshold` of the context window. A larger `context.compact_at_tokens` stops this warning."

// NoteNoSummary is the final text after two empty summary answers. %d is the limit.
const NoteNoSummary = "I used all %d tool rounds of this turn, and I could not write a summary. Send \"continue\" to go on, or increase `agent.max_turns` in the config."

// NoteNoSummaryCron replaces NoteNoSummary in a cron run, which cannot continue.
const NoteNoSummaryCron = "I used all %d tool rounds of this run, and I could not write a summary. Increase `agent.max_turns` in the config."

// streamIdleTimeout ends a model call when its stream sends no event for this time. A
// connection can stay open and send nothing. That connection must not hang the turn.
// Hermes uses 180 s for small contexts and up to 300 s for large contexts.
const streamIdleTimeout = 300 * time.Second

// Sink receives the live output of a turn. The loop calls it from the goroutine of the
// turn, except ToolStart and ToolEnd, which a parallel round calls under a lock.
type Sink interface {
	// Delta receives a part of the streamed answer text.
	Delta(text string)
	// ToolStart tells that a tool call starts. preview is the main argument of the call,
	// from tools.ArgPreview. It can be empty.
	ToolStart(name, preview string)
	// ToolEnd tells that a tool call ended.
	ToolEnd(name string, isError bool)
	// Boundary tells that the streamed text ends because tool calls follow.
	Boundary()
	// Notice receives a short status text for the user.
	Notice(text string)
}

// PlanSink is an optional Sink that shows the task list of the session. After each todo_list
// call, the main loop gives the list just before the call and the list after it. A child run
// never calls it, so the plan of a child does not go into the bubble of its parent.
type PlanSink interface {
	Plan(before, after []tools.TodoItem)
}

// ToolDetailSink gets the full call and the result of each tool call. A sink that does not
// implement it gets only ToolStart and ToolEnd. text is the stored text of the result.
type ToolDetailSink interface {
	ToolCall(callID, name string, args json.RawMessage)
	ToolResult(callID, text string, isError bool, d time.Duration)
}

// CheckpointTurns starts and ends the checkpoint turn of a run. The app sets it to the
// checkpoint manager. BeginTurn returns "" when checkpoints are off. EndTurn takes the
// "after" snapshot of each project that the turn changed.
type CheckpointTurns interface {
	BeginTurn(sessionID, label string) string
	EndTurn(ctx context.Context, turnID string)
}

// TailSink is an optional Sink that shows the output of a running terminal call of the main
// agent. Tail gets a read function that returns the last output bytes and true when they
// start in the middle of the output. The terminal tool calls stop when the command ends. A
// child run never gets a tail.
type TailSink interface {
	Tail(read func() ([]byte, bool)) (stop func())
}

// sinkTail gives a TailSink to the tools as a tools.TailRegistry.
type sinkTail struct{ s TailSink }

// Start calls Tail of the sink.
func (t sinkTail) Start(read func() ([]byte, bool)) (stop func()) { return t.s.Tail(read) }

// Agent runs the turns of all sessions. One Agent is shared by all channels.
type Agent struct {
	// Prov is the default provider.
	Prov provider.Provider
	// Providers holds every provider entry by name, for a session model override.
	Providers map[string]provider.Provider
	// Chains builds the chain of each session from the raw adapters. A nil Chains uses
	// Prov and Providers, for the tests that build an Agent by hand.
	Chains *provider.Set
	Tools  *tools.Registry
	Store  *sessions.Store
	// DB is the state.db handle. The steer injection updates a stored tool message with it.
	DB  *db.DB
	Cfg *config.Config
	Log *slog.Logger
	// SpillDir receives the full text of each truncated tool output.
	SpillDir string
	// Redactor masks the secrets in each tool result. A nil Redactor applies the patterns only.
	Redactor *security.Redactor
	// Handles gives a stable name to each credential that a terminal result or a background
	// log prints. Nil gives no handle.
	Handles *security.Handles
	// BeforeToolText runs once at the start of each tool round, before toolText. Nil does nothing.
	BeforeToolText func()
	// Prices gives the cost of each response. A nil Prices stores no cost.
	Prices *pricing.Service
	// Prompts holds the frozen system prompt of each session. RunTurn uses it when
	// Turn.System is empty. A nil Prompts sends no system prompt.
	Prompts *PromptCache
	// Memory gives the MEMORY and USER PROFILE sections of the system prompt.
	Memory *memory.Store
	// Notices saves each held card as a notices row. A nil Notices gives held cards with no ID.
	Notices NoticeStore
	// Skills gives the skills index of the system prompt.
	Skills *tools.SkillCatalog
	// MCPGen returns the MCP generation. A /reload-mcp changes it, so the prompt is rebuilt.
	MCPGen func() uint64
	// WorkDir is the working directory in the system prompt. Empty uses the process
	// working directory.
	WorkDir string
	// MediaInbox is the folder in which the Telegram channel saves the media of
	// incoming messages. A vision turn loads an [image: <path>] marker only from
	// this folder. Empty loads no marker.
	MediaInbox string
	// ChatInfo describes the chat of a session for the system prompt, for example the
	// chat type and the topic on Telegram. It can be nil.
	ChatInfo func(s *sessions.Session) string
	// SharedSession reports whether the members of a chat or a topic can read the session. A
	// shared session gets no bound-secrets entry in its prompt. Nil means that no session is shared.
	SharedSession func(s *sessions.Session) bool
	// Compactor compacts a long session before a model call. A nil Compactor never
	// compacts, but the view still applies the stored compactions.
	Compactor *ctxmgr.Compactor

	// Reviews counts the turns and the tool rounds of each session for the background
	// reviews.
	Reviews ReviewCounters

	// Checkpoints starts and ends the checkpoint turn of each run. Nil takes no checkpoint.
	Checkpoints CheckpointTurns

	// ckEndMu guards ckEndRun and ckEndIdle.
	ckEndMu sync.Mutex
	// ckEndRun counts the checkpoint ends (the "after" snapshots) that still run after
	// their turn returned.
	ckEndRun int
	// ckEndIdle is closed when ckEndRun drops to 0. It is nil when no caller waits.
	ckEndIdle chan struct{}

	// outsideMu guards pendingOutside: the outside facts of finished background batches, by
	// session key, for the next turn of the key.
	outsideMu      sync.Mutex
	pendingOutside map[string]tools.OutsideFacts

	// Background is the base context of the background reviews. Its end stops the running
	// reviews, and no new review starts. Nil means context.Background().
	Background context.Context

	// reviewMu orders WaitReviews after each goReview that passed its check.
	reviewMu sync.Mutex
	// reviewWG counts the running background reviews.
	reviewWG sync.WaitGroup
	// reviewSlots holds one token for each running background review (goReview). It is
	// made under reviewMu.
	reviewSlots chan struct{}
	// tidyRunning is true while a memory tidy runs.
	tidyRunning atomic.Bool

	// beforeCall is a test hook. It runs before the steer drain of each model call.
	beforeCall func(round int)
	// reviewHook is a test hook. When it is set, a triggered review calls it in place of
	// RunReview.
	reviewHook func(r ReviewRequest)
	// compactionRead is a test hook. viewOf calls it before it reads the latest compaction.
	compactionRead func()
	// streamIdle is a test hook. When it is above 0, it wins over agent.stream_idle_timeout_s.
	streamIdle time.Duration
}

// streamIdleLimit returns the time with no stream event that ends a model call.
func (a *Agent) streamIdleLimit() time.Duration {
	if a.streamIdle > 0 {
		return a.streamIdle
	}
	if s := a.config().Agent.StreamIdleTimeoutS; s > 0 {
		return time.Duration(s) * time.Second
	}
	return streamIdleTimeout
}

// Turn is the input of one user turn.
type Turn struct {
	Session  *sessions.Session
	UserText string
	Images   []provider.Image
	// Toolsets holds the allowed toolsets (tools.Resolve).
	Toolsets    map[string]bool
	RemoveTools []string
	// Member is true for a turn of a member. Shared is true when the users of the chat or
	// the topic share the session.
	Member, Shared bool
	// Outside holds the outside sources from before the turn, for example the sources of
	// the parent of a child run. The turn starts with them.
	Outside []string
	// MemberTools holds the toolsets of a member turn in a shared session. The schemas
	// stay the Toolsets, so the prompt cache keeps its hits. The gateway sets it only when
	// Member and Shared are both true.
	MemberTools map[string]bool
	// Mode is the /mode value of the scope of the turn, read one time at turn start.
	// Read-only hides the denied tools in the prompt and starts no review.
	Mode string
	// Env is the tool context. Its Values map must stay the same for a session across turns.
	Env  *tools.Env
	Sink Sink
	// System is the system prompt. When it is empty, RunTurn uses the frozen prompt of
	// the session from Agent.Prompts.
	System string
	// MaxTurns limits the tool rounds. 0 uses Cfg.Agent.MaxTurns.
	MaxTurns int
	// Steer holds the user guidance that arrives during the turn. It can be nil.
	Steer *SteerQueue
	// OnSteerRead runs after the turn puts the steer texts into a tool result. seq is the
	// highest sequence number of those texts (SteerQueue.PushSeq). It can be nil.
	OnSteerRead func(seq uint64)
	// Notify receives the change lines of the turn and of its reviews when Card is nil, for
	// example "💾 Memory updated". Wrap the send function with HoldNotices, so that a
	// notice waits for the answer. Nil drops the notices.
	Notify func(text string)
	// Card receives the change lines and the held cards of the turn and of the reviews that it
	// starts. Wrap the send function with HoldCards. When Card is nil, the text goes to Notify.
	Card func(Notice)

	// review makes the turn a review run. Only RunReview sets it.
	review *reviewOpts
}

// reviewOpts changes a turn into a review run. The request starts with a copy
// of the parent view and has the parent tool schemas, so the prompt cache hits.
type reviewOpts struct {
	// history goes before the stored messages in each request. It is not saved.
	history []provider.Message
	// schemas are the tool schemas of the request.
	schemas []provider.ToolSchema
	// allow holds the tools that the run can call. A call to another tool gets deny.
	allow map[string]bool
	deny  string
	// onResult receives each tool call and its result.
	onResult func(c provider.ToolCall, r tools.Result)
	// skillLimit is the number of skill_manage calls that the run can make. 0 means no limit.
	skillLimit int
	// skillCalls counts the skill_manage calls that passed the check.
	skillCalls atomic.Int32
}

// TurnResult is the output of one turn.
type TurnResult struct {
	// Final is the last answer text. After an error it holds the partial text.
	Final      string
	ToolRounds int
	// Usage is the sum over the model calls of the turn. FirstTokenMS is from the first call.
	Usage provider.Usage
	// PendingSteer holds the steer text that the turn did not deliver.
	PendingSteer string
	// Media holds the MEDIA tags that the media tools of this turn returned, for example
	// text_to_speech, with the voice directive first when a result asks for a voice note.
	// Final does not include them. A messaging channel adds them with AppendMediaTags.
	Media []string
	// HitLimit is true when the turn used all its tool rounds and the summary pass ended
	// with a summary, a fixed text, or a failed call.
	HitLimit bool
	// NoSummary is true when the summary was empty two times. Then Final is NoteNoSummary
	// or NoteNoSummaryCron.
	NoSummary bool
	// Outside holds the outside facts of the turn: the sources, the hosts, and the tool counts.
	// It is set also after an error.
	Outside tools.OutsideFacts

	// usedMemory tells that the turn called memory with an action that is not search or
	// read. usedSkills tells that the turn called skill_manage. Such a call resets the review
	// count (Hermes).
	usedMemory, usedSkills bool
}

// turnState holds the messages that the current turn saved.
type turnState struct {
	sessionID string
	userID    int64
	images    []provider.Image
	// msgs and ids are the messages of the turn and their stored ids, in order.
	msgs []provider.Message
	ids  []int64
	// patched holds the content of a stored message that changed in this turn, by id. It
	// keeps the request right when the database update fails.
	patched map[int64]string
	// history goes before the stored messages in each request (a review run).
	history []provider.Message
	// served is the chain entry that served the last call of the turn. The next call of
	// the turn starts there, so the reasoning replay stays with one entry. A new turn
	// starts at the first entry again.
	served string
}

// RunTurn runs one user turn. It saves each message when the message is
// created. A cancelled ctx stops the turn. Then the partial text and the finished tool
// results stay saved, and RunTurn returns ctx.Err(). After every end, also a cancel,
// TurnResult.PendingSteer holds the steer text that the turn did not deliver, and the steer
// queue is empty. The outside set of the env is for this turn only: RunTurn empties it at
// the start and reports it in TurnResult.Outside.
func (a *Agent) RunTurn(ctx context.Context, t Turn) (res TurnResult, err error) {
	if t.Session == nil {
		return res, errors.New("agent: the turn has no session")
	}
	// A child turn runs in the context of a tool call of its parent. The notify function of
	// the parent must not reach the calls of the child.
	ctx = provider.WithNotify(ctx, nil)
	if t.Member || t.Mode == security.ModeReadOnly {
		ctx = WithNoReview(ctx)
	}
	defer func() {
		// The turn returns the steer also after a cancel. The gateway applies the Hermes
		// rule "a stop supersedes the steer", or keeps the text for a take-over.
		res.PendingSteer = t.Steer.Drain()
	}()
	// lastReq is the last model request of the turn. The review triggers use its shape.
	var lastReq provider.Request
	// A review can write the owner memory and the skills, so a member turn starts none.
	if t.review == nil && !t.Member && t.Mode != security.ModeReadOnly {
		defer func() {
			counted := res
			if err != nil {
				counted.Final = ""
			}
			// The review runs in its own goroutine, so this does not block the turn.
			a.MaybeStartReviews(context.WithoutCancel(ctx), t.Session, lastReq, counted, t.Notify, t.Card)
		}()
	}
	cfg := a.config()
	maxTurns := t.MaxTurns
	if maxTurns <= 0 {
		maxTurns = cfg.Agent.MaxTurns
	}
	if maxTurns <= 0 {
		maxTurns = config.Default().Agent.MaxTurns
	}
	live := liveNotices(t)
	sink := t.Sink
	if sink == nil {
		sink = nopSink{}
	}
	env := a.turnEnv(t)
	// Only a sink that shows a tail gets the output of a running terminal call. The env of
	// the caller can come from an earlier turn, so a sink with no tail clears the field.
	env.Tail = nil
	if ts, ok := t.Sink.(TailSink); ok {
		env.Tail = sinkTail{ts}
	}
	tools.ResetOutside(env)
	tools.ResetEdits(env)
	// One checkpoint turn covers the turn and its foreground children. The "after" snapshot
	// runs also after an error or a stop. It runs in its own goroutine, so the answer and
	// the next message do not wait for the git snapshots. The project lock of the
	// checkpoint manager keeps it apart from a take, a prune, and a restore of the same
	// project.
	if end := a.beginCheckpointTurn(t, env); end != nil {
		defer a.goCheckpointEnd(context.WithoutCancel(ctx), end)
	}
	for _, src := range t.Outside {
		tools.MarkOutside(env, src, "")
	}
	tools.AddOutside(env, a.takeOutside(t.Session.Key))
	defer func() { res.Outside = tools.Outside(env) }()
	// The writes use a context without cancel, so a /stop does not lose a finished message.
	dbCtx := context.WithoutCancel(ctx)
	// With memory.notifications: verbose, a chat turn sends one change line with the memory
	// edits of the turn. A held write sends its card. A skill change makes no chat line. The
	// defer runs after the answer is saved.
	var heldCalls []heldCall
	if t.review == nil && t.Session.Kind == "chat" {
		defer func() {
			var refs []tools.EditRef
			for _, ref := range tools.Edits(env) {
				if ref.Kind != "skill" {
					refs = append(refs, ref)
				}
			}
			a.sendCard(dbCtx, t.Session.Key, callerChatTurn, refs, nil, heldCalls, tools.Outside(env), t.Card, t.Notify)
		}()
	}
	prov := a.providerFor(t.Session)
	visible, schemas := a.visible(t)
	deny := ""
	if t.review != nil {
		visible, schemas, deny = t.review.allow, t.review.schemas, t.review.deny
	}
	// A member turn of a shared session keeps the channel schemas. The dispatch, the
	// execute_code RPC, and the children see only the member tools.
	turnSets, turnVisible := t.Toolsets, visible
	if t.review == nil && t.Member && t.Shared {
		turnSets, turnVisible = t.MemberTools, map[string]bool{}
		if a.Tools != nil {
			turnVisible, _ = a.Tools.Visible(t.MemberTools, t.RemoveTools)
		}
		deny = memberDeny(turnVisible)
	}
	// delegate_task gives the toolsets to the children, and execute_code reads the names.
	tools.SetTurnTools(env, turnSets, turnVisible)
	channel := env.Channel
	if channel == "" {
		channel = t.Session.Source
	}
	system, frozenAt := a.turnSystem(ctx, t, channel)
	if t.review == nil && !noReviews(t.Session.Kind) {
		a.Reviews.remember(t.Session.ID, system, schemas, env, t.Notify, t.Card, t.Mode)
	}

	// A restore note of /rollback goes into the saved user row, so the system prompt stays
	// byte-stable and a later turn and a compaction see the note.
	note := ""
	if t.review == nil {
		note = a.rollbackNote(dbCtx, t.Session.ID)
	}
	// The stored user message keeps only the image markers. The images go inline only to a
	// vision model.
	content, images := a.visionInput(t.Session, t.UserText, t.Images)
	content = note + content
	ts := &turnState{sessionID: t.Session.ID, images: images, patched: map[int64]string{}}
	if t.review != nil {
		ts.history = t.review.history
	} else {
		// ts.msgs holds only the messages of this turn, so a file of an earlier turn is
		// never sent again.
		defer func() { res.Media = turnMedia(ts.msgs) }()
	}
	// A message on a later day than the frozen prompt tells the model the date.
	user := provider.Message{Role: provider.RoleUser, Content: NowPrefix(frozenAt, time.Now()) + content}
	// The member flag keeps the words of a member out of the owner quote check.
	if ts.userID, err = a.save(dbCtx, ts, user, sessions.MessageMeta{Outside: tools.Outside(env).Sources, Member: t.Member}); err != nil {
		return res, err
	}
	if note != "" {
		a.clearRollbackNote(dbCtx, t.Session.ID)
	}

	// A review run sends the copy of the parent view, so it uses the cache key of the
	// parent.
	cacheKey := t.Session.ID
	if t.review != nil && t.Session.ParentID != "" {
		cacheKey = t.Session.ParentID
	}
	var (
		lastText string
		failures = failureTracker{limit: a.config().Agent.MaxSameToolFailures}
	)
	for round := 1; ; round++ {
		// The pass after the last round makes the summary call.
		summary := round == maxTurns+1
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if summary {
			sink.Notice(fmt.Sprintf(NoteLimitNotice, maxTurns))
			a.logger().Info("agent: the turn used all tool rounds, so the model writes a summary", "session", ts.sessionID, "rounds", maxTurns)
		}
		if a.beforeCall != nil {
			a.beforeCall(round)
		}
		// The summary pass leaves the steer in the queue, so the gateway runs it as the
		// next turn.
		if !summary {
			a.steerStored(dbCtx, t.Steer, ts, t.OnSteerRead)
		}
		// One read of the stored messages serves the compaction check and the request. A
		// compaction does not change the stored messages.
		stored, err := a.Store.Messages(dbCtx, ts.sessionID)
		if err != nil {
			return res, fmt.Errorf("agent: read the history: %w", err)
		}
		did, comps, read := a.compact(ctx, t, prov, sink, stored, ctxmgr.EstimateFixed(system, schemas))
		if did && t.System == "" {
			// The compaction count is part of the prompt key, so the prompt is rebuilt.
			system, _ = a.turnSystem(ctx, t, channel)
			if t.review == nil && !noReviews(t.Session.Kind) {
				a.Reviews.remember(t.Session.ID, system, schemas, env, t.Notify, t.Card, t.Mode)
			}
		}
		// The check read the latest compaction in this round. No other writer adds a
		// compaction row to the session during the turn, so the request uses that read.
		// Compactor.DB and Agent.DB are the same handle.
		var known *[]ctxmgr.Compaction
		if read {
			known = &comps
		}
		msgs, err := a.requestMessages(dbCtx, ts, stored, known)
		if err != nil {
			return res, err
		}
		req := provider.Request{System: system, Messages: msgs, Tools: schemas,
			CacheKey: cacheKey, Effort: t.Session.Effort, StartAt: ts.served}
		if summary {
			// The nudge goes only into the request. It is never saved.
			req.Messages = append(req.Messages, provider.Message{Role: provider.RoleUser, Content: NoteSummaryRequest})
		}

		lastReq = req
		if summary {
			// The pass saves at most one row, and that row has the usage of all attempts.
			// The usage report reads only the stored assistant rows, so it does not count an
			// attempt that has no row.
			out, usage, cerr := a.callSummary(ctx, prov, req, sink, live)
			addUsage(&res.Usage, usage, false)
			out.Usage = usage
			meta := a.meta(prov, out)
			// Each row of the summary pass ends a turn that used all its tool rounds.
			meta.FinishReason = sessions.FinishRoundLimit
			switch {
			case cerr != nil:
				// The rule of a failed round: only the text is saved.
				if out.Text != "" {
					res.Final = out.Text
					if _, err := a.save(dbCtx, ts, provider.Message{Role: provider.RoleAssistant, Content: out.Text}, meta); err != nil {
						a.logger().Error("agent: cannot save the partial answer", "session", ts.sessionID, "err", err.Error())
					}
				}
				if ctx.Err() != nil {
					return res, ctx.Err()
				}
				res.HitLimit = true
				return res, fmt.Errorf("agent: the model call to %s failed: %w", meta.Provider, cerr)
			case strings.TrimSpace(out.Text) == "":
				a.logger().Warn("agent: the summary at the round limit was empty two times, so the turn ends with a fixed text", "session", ts.sessionID)
				// The empty row keeps the usage. It has no text, no tool calls, and no reasoning.
				if _, err := a.save(dbCtx, ts, provider.Message{Role: provider.RoleAssistant, Content: ""}, meta); err != nil {
					return res, err
				}
				note := NoteNoSummary
				if t.Session.Kind == "cron" {
					note = NoteNoSummaryCron
				}
				res.Final = fmt.Sprintf(note, maxTurns)
				res.HitLimit, res.NoSummary = true, true
				return res, nil
			}
			// The tool calls and the reasoning of the summary answer are discarded. A tool
			// call with no result, or a replayed reasoning item, breaks the next request.
			if _, err := a.save(dbCtx, ts, provider.Message{Role: provider.RoleAssistant, Content: out.Text}, meta); err != nil {
				return res, err
			}
			res.Final, res.HitLimit = out.Text, true
			return res, nil
		}
		out, cerr := a.callModel(ctx, prov, req, sink, live)
		addUsage(&res.Usage, out.Usage, round == 1)
		meta := a.meta(prov, out)
		if cerr != nil {
			// A tool call of a failed stream has no result, so only the text is saved.
			if out.Text != "" {
				res.Final = out.Text
				if _, err := a.save(dbCtx, ts, provider.Message{Role: provider.RoleAssistant, Content: out.Text}, meta); err != nil {
					a.logger().Error("agent: cannot save the partial answer", "session", ts.sessionID, "err", err.Error())
				}
			}
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			return res, fmt.Errorf("agent: the model call to %s failed: %w", meta.Provider, cerr)
		}
		ts.served = out.Provider
		answer := provider.Message{Role: provider.RoleAssistant, Content: out.Text, ToolCalls: out.ToolCalls, Reasoning: out.Reasoning}
		if _, err := a.save(dbCtx, ts, answer, meta); err != nil {
			return res, err
		}
		if out.Text != "" {
			lastText = out.Text
		}
		if len(out.ToolCalls) == 0 {
			res.Final = out.Text
			return res, nil
		}

		sink.Boundary()
		before := tools.Outside(env).Sources
		roundCtx := ctx
		if rv := t.review; rv != nil && rv.skillLimit > 0 {
			roundCtx = withCallGate(ctx, func(c provider.ToolCall) string {
				if c.Name == "skill_manage" && int(rv.skillCalls.Add(1)) > rv.skillLimit {
					return fmt.Sprintf(reviewSkillCap, rv.skillLimit)
				}
				return ""
			})
		}
		results, durs := a.runRoundTimed(roundCtx, out.ToolCalls, env, turnVisible, sink, deny)
		if t.review != nil && t.review.onResult != nil {
			for i, c := range out.ToolCalls {
				t.review.onResult(c, results[i])
			}
		}
		if t.review == nil {
			for i, c := range out.ToolCalls {
				if h, ok := heldOf(c, results[i]); ok {
					heldCalls = append(heldCalls, h)
				}
			}
		}
		res.ToolRounds = round
		for _, c := range out.ToolCalls {
			res.usedMemory = res.usedMemory || memoryUse(c)
			res.usedSkills = res.usedSkills || c.Name == "skill_manage"
		}
		stop := false
		contents := make([]string, len(results))
		if a.BeforeToolText != nil {
			a.BeforeToolText()
		}
		for i, c := range out.ToolCalls {
			if failures.Observe(a.failureKind(c, turnVisible)) {
				stop = true
			}
			contents[i] = a.toolText(a.handleTool(c, env), env.RunRootSession(), results[i])
		}
		// The steer goes into the last result before the save, so no update is necessary.
		// After a cancel, the text goes back into the queue, so the turn returns it as
		// undelivered. In the last round, the steer stays in the queue, so the summary call
		// does not read it, and the turn returns it in PendingSteer.
		if round < maxTurns {
			if g, seq := t.Steer.DrainSeq(); g != "" {
				if ctx.Err() == nil {
					contents[len(contents)-1] += SteerMarker + g
					if t.OnSteerRead != nil {
						t.OnSteerRead(seq)
					}
				} else {
					t.Steer.restash(g, seq)
				}
			}
		}
		flags := roundOutside(out.ToolCalls, results, before, tools.Outside(env).Sources)
		// A stop during the round cuts the calls, so their flags and times are not complete.
		interrupted := ctx.Err() != nil
		for i, c := range out.ToolCalls {
			m := provider.Message{Role: provider.RoleTool, Content: contents[i], ToolCallID: c.ID, ToolName: c.Name}
			if _, err := a.save(dbCtx, ts, m, toolRowMeta(c.Name, results[i], durs[i], interrupted, flags[i])); err != nil {
				return res, err
			}
			// The page shows the same text as the saved row.
			if d, ok := sink.(ToolDetailSink); ok {
				d.ToolResult(c.ID, contents[i], results[i].IsError, durs[i])
			}
		}
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if stop {
			res.Final = lastText
			return res, failures.Err()
		}
	}
}

// toolRowMeta returns the stored data of one tool row. A failed call has the error flag: an
// error result, or a terminal call that ended with an exit code other than 0, a timeout, or a
// kill. The duration does not count the time of a file checkpoint, because the checkpoint runs
// before the tool. A round that a stop cut saves NULL in both columns, because its values are
// not complete.
func toolRowMeta(name string, r tools.Result, d time.Duration, interrupted bool, outside []string) sessions.MessageMeta {
	m := sessions.MessageMeta{Outside: outside}
	if interrupted {
		return m
	}
	failed := r.IsError || (name == "terminal" && tools.CommandFailed(r.Text))
	ms := max(d-r.CheckpointDur, 0).Milliseconds()
	m.IsError, m.DurationMS = &failed, &ms
	return m
}

// roundOutside returns the outside flags of the tool rows of one round. The row of a call with an
// outside result gets the name of the call. A source that is new after the round and that no
// outside result names goes on the last row, after the sources of that row. Each list is sorted
// and has no duplicates. A list with no source is nil.
func roundOutside(calls []provider.ToolCall, results []tools.Result, before, after []string) [][]string {
	flags := make([][]string, len(calls))
	if len(calls) == 0 {
		return flags
	}
	named := map[string]bool{}
	for i, c := range calls {
		if i < len(results) && results[i].Outside {
			flags[i] = []string{c.Name}
			named[c.Name] = true
		}
	}
	old := map[string]bool{}
	for _, src := range before {
		old[src] = true
	}
	last := len(calls) - 1
	for _, src := range after {
		if !old[src] && !named[src] {
			flags[last] = append(flags[last], src)
		}
	}
	slices.Sort(flags[last])
	flags[last] = slices.Compact(flags[last])
	return flags
}

// memoryUse reports whether c is a memory call that resets the count of the memory review.
// A search or a read does not reset it. A failed call, a denied call, and a call with bad JSON
// reset it, because they can be a write.
func memoryUse(c provider.ToolCall) bool {
	if c.Name != "memory" {
		return false
	}
	var args struct {
		Action string `json:"action"`
	}
	if json.Unmarshal([]byte(c.Args), &args) != nil {
		return true
	}
	return args.Action != "search" && args.Action != "read"
}

// View returns the model view of the session history, as the last turn sent it: the
// observed group messages are in the block of the last addressed user message (withObserved).
func (a *Agent) View(ctx context.Context, sessionID string) ([]provider.Message, error) {
	stored, err := a.viewStored(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	return plain(withObserved(stored, lastAddressed(stored))), nil
}

func plain(stored []sessions.StoredMessage) []provider.Message {
	out := make([]provider.Message, len(stored))
	for i, m := range stored {
		out[i] = m.Msg
	}
	return out
}

// viewStored returns the messages of the model view, with their stored ids. The latest
// compaction replaces the messages that it covers with one summary message, which has id 0.
// Meta.Observed is the only metadata that each message keeps. A tool call with no result
// gets a synthetic result with id 0.
func (a *Agent) viewStored(ctx context.Context, sessionID string) ([]sessions.StoredMessage, error) {
	msgs, err := a.Store.Messages(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("agent: read the history: %w", err)
	}
	return a.viewOf(ctx, sessionID, msgs, nil)
}

// viewOf is viewStored with the stored messages of the session that the caller read. A
// non-nil comps holds the latest compaction that the caller read, so viewOf does not read
// it again. A nil comps makes viewOf read the latest compaction.
func (a *Agent) viewOf(ctx context.Context, sessionID string, msgs []sessions.StoredMessage, comps *[]ctxmgr.Compaction) ([]sessions.StoredMessage, error) {
	if comps == nil {
		if a.compactionRead != nil {
			a.compactionRead()
		}
		read, err := ctxmgr.LatestCompaction(ctx, a.DB, sessionID)
		if err != nil {
			return nil, fmt.Errorf("agent: read the history: %w", err)
		}
		comps = &read
	}
	if len(*comps) == 0 {
		return repairToolCalls(msgs), nil
	}
	latest := (*comps)[len(*comps)-1]
	observed := map[int64]bool{}
	outside := map[int64][]string{}
	for _, m := range msgs {
		if m.Meta.Observed {
			observed[m.ID] = true
		}
		outside[m.ID] = m.Meta.Outside
	}
	view := ctxmgr.BuildStoredView(msgs, *comps)
	out := make([]sessions.StoredMessage, len(view))
	for i, v := range view {
		out[i] = sessions.StoredMessage{ID: v.ID, Msg: v.Msg, Meta: sessions.MessageMeta{Observed: observed[v.ID], Outside: outside[v.ID]}}
		if v.ID == 0 && strings.HasPrefix(v.Msg.Content, ctxmgr.SummaryPrefix) {
			out[i].Meta.Outside = ctxmgr.OutsideIn(msgs, latest.FromMessageID, latest.UptoMessageID)
		}
	}
	return repairToolCalls(out), nil
}

// compact runs the compactor before a model call. did is true when the session was
// compacted. When read is true, comps is the latest compaction of the session that the
// check read. A failure does not stop the turn. After a compaction, the sink gets a notice
// with the numbers when context.compact_notice is true. When automatic compaction stops,
// the sink gets a warning. After the third failure in a row, the sink tells the user. In a
// chat turn, the summary call sends the notices of the chain to sink.
func (a *Agent) compact(ctx context.Context, t Turn, prov provider.Provider, sink Sink, stored []sessions.StoredMessage, fixed int) (did bool, comps []ctxmgr.Compaction, read bool) {
	// A review run reads a copy of the parent view, so it does not compact.
	if a.Compactor == nil || t.review != nil {
		return false, nil, false
	}
	ctx = withNotices(ctx, liveNotices(t), sink)
	res, comps, err := a.Compactor.MaybeStoredView(ctx, t.Session, prov, a.servedWindow(prov), false, stored, fixed)
	did = res.Replaced > 0
	switch {
	case errors.Is(err, ctxmgr.ErrCompactionStopped):
		// context.compact_notice does not stop this warning. The comps of the check are valid.
		// A cap stop also wraps ErrCompactionStopped, so test it first.
		limit := a.Compactor.IneffectiveLimit()
		capStop := errors.Is(err, ctxmgr.ErrCompactionCapStopped)
		var text string
		switch {
		case capStop && limit == 1:
			text = NoteCompactionCapStoppedOne
		case capStop:
			text = fmt.Sprintf(NoteCompactionCapStopped, limit)
		case limit == 1:
			text = NoteCompactionStoppedOne
		default:
			text = fmt.Sprintf(NoteCompactionStopped, limit)
		}
		sink.Notice(text)
		return false, comps, true
	case errors.Is(err, ctxmgr.ErrCompactionFailed):
		sink.Notice("⚠️ " + err.Error())
	case err != nil:
		a.logger().Warn("agent: cannot check the compaction", "session", t.Session.ID, "err", err.Error())
	case did && a.config().Context.CompactNotice:
		sink.Notice(fmt.Sprintf(NoteCompacted, res.Replaced, obs.HumanTokens(res.TokensBefore), obs.HumanTokens(res.TokensAfter)))
	}
	// After an error, the read can be absent. After a compaction, the new row makes the
	// read old.
	if err != nil || did {
		return did, nil, false
	}
	return false, comps, true
}

// ErrNoCompactor is the error of CompactNow when the agent has no compactor.
var ErrNoCompactor = errors.New("agent: compaction is not configured")

// CompactNow compacts the session now, below the compaction trigger too (the /compact command). It
// returns what the compaction did. The result is the zero value and the error is nil when
// the session is too short to compact. A summary call that fails is an error.
func (a *Agent) CompactNow(ctx context.Context, s *sessions.Session) (ctxmgr.Result, error) {
	if a.Compactor == nil {
		return ctxmgr.Result{}, ErrNoCompactor
	}
	stored, err := a.Store.Messages(ctx, s.ID)
	if err != nil {
		return ctxmgr.Result{}, fmt.Errorf("agent: read the history: %w", err)
	}
	view, err := a.viewOf(ctx, s.ID, stored, nil)
	if err != nil {
		return ctxmgr.Result{}, err
	}
	cfg := a.Compactor.Cfg
	if _, _, ok := ctxmgr.SelectRange(plain(view), cfg.ProtectFirstN, cfg.ProtectLastN); !ok {
		return ctxmgr.Result{}, nil
	}
	// The shape that the last turn of the session remembered gives the size of the system
	// prompt and the tools. With no shape, for example after a restart, fixed is 0.
	fixed := 0
	if sh := a.Reviews.shape(s.ID); sh.haveShape {
		fixed = ctxmgr.EstimateFixed(sh.system, sh.schemas)
	}
	prov := a.providerFor(s)
	res, _, err := a.Compactor.MaybeStoredView(ctx, s, prov, a.servedWindow(prov), true, stored, fixed)
	if err != nil {
		return ctxmgr.Result{}, err
	}
	if res.Replaced == 0 {
		// MaybeStoredView logs the cause of a failed summary call and returns no error for it.
		return ctxmgr.Result{}, errors.New("agent: the compaction did not complete. The log has the cause")
	}
	return res, nil
}

// DefaultModel returns the model of the default provider and its context window. When the
// provider has no model name, the model comes from the config entry of the provider.
func (a *Agent) DefaultModel() (model string, contextWindow int) {
	if a.Prov == nil {
		return "", 0
	}
	model = a.Prov.Model()
	if model == "" {
		model = a.config().Providers[a.Prov.Name()].Model
	}
	return model, a.contextWindow(a.Prov)
}

// ModelState is the entry and the model that answer now for a session.
type ModelState struct {
	// Name is the entry that answers now. It is "" when the agent has no provider.
	Name          string
	Model         string
	ContextWindow int
	// Fallback.Active is false when the first entry of the chain answers.
	Fallback provider.FallbackStatus
}

// CurrentModel returns the entry and the model that answer now for the chain of s. A nil
// s gives the default chain. When the first entry is in its wait time, the result names
// the served entry, its model, and its context window.
func (a *Agent) CurrentModel(s *sessions.Session) ModelState {
	if a.Chains != nil {
		st := a.chainFor(s).FallbackStatus()
		name, model := st.FirstName, st.PrimaryModel
		if st.Active {
			name, model = st.FallbackName, st.FallbackModel
		}
		if model == "" {
			model = a.config().Providers[name].Model
		}
		return ModelState{Name: name, Model: model, ContextWindow: a.modelWindow(name, model), Fallback: st}
	}
	prov := a.providerFor(s)
	if prov == nil {
		return ModelState{}
	}
	name := a.providerEntry(s)
	st, _ := provider.StatusOf(prov)
	if !st.Active {
		model := prov.Model()
		if model == "" {
			model = a.config().Providers[name].Model
		}
		return ModelState{Name: name, Model: model, ContextWindow: a.contextWindow(prov), Fallback: st}
	}
	var window int
	if p, ok := a.Providers[st.FallbackName]; ok {
		window = a.contextWindow(p)
	} else {
		window = a.modelWindow(st.FallbackName, st.FallbackModel)
	}
	return ModelState{Name: st.FallbackName, Model: st.FallbackModel, ContextWindow: window, Fallback: st}
}

// The sources of EffortState.Source.
const (
	EffortFromSession = "this session"
	EffortFromConfig  = "from config"
	EffortDefault     = "provider default"
)

// EffortState is the reasoning effort of a session for the first entry of its chain.
type EffortState struct {
	// Level is the effort level. "" is the provider default.
	Level string
	// Source is EffortFromSession, EffortFromConfig, or EffortDefault.
	Source string
	// Entry and Model name the first entry of the chain of the session and its model.
	Entry, Model string
	// Rejected is true when the entry and the model rejected a non-empty level. Then the
	// calls send no effort, and the provider default applies.
	Rejected bool
}

// EffortState returns the effort of the session s: the value of /effort, else the config
// value of the first entry of its chain, else the provider default. A nil s gives the
// default chain.
func (a *Agent) EffortState(s *sessions.Session) EffortState {
	var st EffortState
	if a.Chains != nil {
		c := a.chainFor(s)
		st.Entry, st.Model = c.Name(), c.Model()
	} else if p := a.providerFor(s); p != nil {
		st.Entry, st.Model = a.providerEntry(s), p.Model()
	}
	pc := a.config().Providers[st.Entry]
	if st.Model == "" {
		st.Model = pc.Model
	}
	switch {
	case s != nil && s.Effort != "":
		st.Level, st.Source = s.Effort, EffortFromSession
	case pc.Effort != "":
		st.Level, st.Source = pc.Effort, EffortFromConfig
	default:
		st.Source = EffortDefault
	}
	if st.Level != "" && a.Chains != nil {
		st.Rejected = a.Chains.Health.RejectsEffort(st.Entry, st.Model)
	}
	return st
}

// contextWindow returns the context window of the model of prov.
func (a *Agent) contextWindow(prov provider.Provider) int {
	return a.modelWindow(prov.Name(), prov.Model())
}

// servedWindow returns the context window of the entry that serves the calls of prov. When
// the first entry of the chain is in its wait time, it is the window of the served entry,
// as in CurrentModel.
func (a *Agent) servedWindow(prov provider.Provider) int {
	if st, ok := provider.StatusOf(prov); ok && st.Active {
		return a.modelWindow(st.FallbackName, st.FallbackModel)
	}
	return a.contextWindow(prov)
}

// modelWindow returns the context window of model in the config entry name. An empty
// model uses the model of the entry.
func (a *Agent) modelWindow(name, model string) int {
	pc := a.config().Providers[name]
	if model != "" {
		pc.Model = model
	}
	if a.Prices != nil {
		return a.Prices.ContextWindow(name, pc)
	}
	if pc.ContextWindow > 0 {
		return pc.ContextWindow
	}
	if w := a.config().Provider.DefaultContextWindow; w > 0 {
		return w
	}
	return pricing.DefaultContextWindow
}

// steerStored delivers the pending steer text into the last tool message of the turn,
// which is already stored. It updates the stored message, so the transcript matches what
// the model sees. With no tool message in the turn, the text stays pending. onRead gets the
// highest sequence number of the delivered texts. It can be nil.
func (a *Agent) steerStored(ctx context.Context, q *SteerQueue, ts *turnState, onRead func(seq uint64)) {
	text, seq := q.DrainSeq()
	if text == "" {
		return
	}
	out, ok := InjectSteer(ts.msgs, text)
	if !ok {
		q.restash(text, seq)
		return
	}
	i := lastToolIndex(out)
	ts.msgs = out
	id := ts.ids[i]
	ts.patched[id] = out[i].Content
	// The model sees the text from this point, also when the database update fails.
	if onRead != nil {
		onRead(seq)
	}
	if a.DB == nil {
		a.logger().Warn("agent: no database; the steer text is not saved in the transcript", "session", ts.sessionID)
		return
	}
	if _, err := a.DB.ExecContext(ctx, `UPDATE messages SET content = ? WHERE id = ?`, out[i].Content, id); err != nil {
		a.logger().Error("agent: cannot save the steer text in the transcript", "session", ts.sessionID, "message", id, "err", err.Error())
	}
}

// requestMessages returns the view for the next request. The user message of the turn
// gets its images back, because the store keeps only a marker for each image. The
// observed group messages go into a context-only block at the start of the user message
// of the turn (withObserved). A nil comps makes viewOf read the latest compaction.
func (a *Agent) requestMessages(ctx context.Context, ts *turnState, msgs []sessions.StoredMessage, comps *[]ctxmgr.Compaction) ([]provider.Message, error) {
	stored, err := a.viewOf(ctx, ts.sessionID, msgs, comps)
	if err != nil {
		return nil, err
	}
	stored = withObserved(stored, ts.userID)
	out := make([]provider.Message, 0, len(ts.history)+len(stored))
	out = append(out, ts.history...)
	for _, sm := range stored {
		m := sm.Msg
		if sm.ID == ts.userID && len(ts.images) > 0 {
			m.Images = ts.images
		}
		if c, ok := ts.patched[sm.ID]; ok {
			m.Content = c
		}
		out = append(out, m)
	}
	return out, nil
}

// save appends m to the store and to the turn state.
func (a *Agent) save(ctx context.Context, ts *turnState, m provider.Message, meta sessions.MessageMeta) (int64, error) {
	id, err := a.Store.Append(ctx, ts.sessionID, m, meta)
	if err != nil {
		return 0, fmt.Errorf("agent: save a %s message: %w", m.Role, err)
	}
	ts.msgs = append(ts.msgs, m)
	ts.ids = append(ts.ids, id)
	return id, nil
}

// callModel streams one request. It returns when the stream ends, when ctx ends, or when
// the stream sends no event for the stream idle limit. The result keeps the partial text.
// When live is true, the chain sends its wait and quota notices to sink.
func (a *Agent) callModel(ctx context.Context, prov provider.Provider, req provider.Request, sink Sink, live bool) (provider.Result, error) {
	ctx = withNotices(ctx, live, sink)
	idleLimit := a.streamIdleLimit()
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ch, err := prov.Stream(cctx, req)
	if err != nil {
		return provider.Result{}, err
	}
	// The relay stops at the end of ctx even when the provider does not close ch.
	relay := make(chan provider.Event)
	var stalled atomic.Bool
	go func() {
		defer close(relay)
		idle := time.NewTimer(idleLimit)
		defer idle.Stop()
		for {
			select {
			case ev, ok := <-ch:
				if !ok {
					return
				}
				idle.Reset(idleLimit)
				select {
				case relay <- ev:
				case <-cctx.Done():
					return
				}
			case <-idle.C:
				stalled.Store(true)
				cancel()
				return
			case <-cctx.Done():
				return
			}
		}
	}()
	res, err := provider.Collect(relay, sink.Delta)
	switch {
	case ctx.Err() != nil:
		err = ctx.Err()
	case stalled.Load():
		// The stamp names the fallback when the fallback served the stream.
		name := prov.Name()
		if res.Provider != "" {
			name = res.Provider
		}
		err = fmt.Errorf("provider %s: the stream sent no data for %s", name, idleLimit)
	}
	return res, err
}

// callSummary makes the summary call, and one more call when the text is empty.
func (a *Agent) callSummary(ctx context.Context, prov provider.Provider, req provider.Request, sink Sink, live bool) (out provider.Result, usage provider.Usage, err error) {
	for attempt := 1; ; attempt++ {
		out, err = a.callModel(ctx, prov, req, sink, live)
		addUsage(&usage, out.Usage, attempt == 1)
		if err != nil || strings.TrimSpace(out.Text) != "" || attempt == 2 {
			return out, usage, err
		}
	}
}

// meta returns the stored data of one model response. The row names the provider that
// served the call, which can be the fallback of prov. The adapter stamps that provider on
// the stream. With no stamp, the row names prov. The cost is stamped now, so a later price
// change does not change the stored row.
func (a *Agent) meta(prov provider.Provider, out provider.Result) sessions.MessageMeta {
	m := sessions.MessageMeta{
		Usage:        out.Usage,
		Model:        prov.Model(),
		Provider:     prov.Name(),
		FinishReason: out.FinishReason,
	}
	if out.Provider != "" {
		m.Provider, m.Model = out.Provider, out.Model
	}
	if a.Prices == nil {
		return m
	}
	pc, ok := a.config().Providers[m.Provider]
	if !ok {
		return m
	}
	// A model override replaces the model of the entry, so the price is for that model.
	if m.Model != "" {
		pc.Model = m.Model
	}
	if usd, known := a.Prices.Cost(m.Provider, pc, out.Usage); known {
		m.CostUSD = usd
	}
	return m
}

// Meta returns the stored data of one model response, with the cost. The goal judge uses
// it for the rows of its hidden session.
func (a *Agent) Meta(prov provider.Provider, out provider.Result) sessions.MessageMeta {
	return a.meta(prov, out)
}

// bgLogTool is the tool name that handleTool gives to a read_file call of a background log.
const bgLogTool = "read_file:bg-log"

// handleTool returns bgLogTool for a read_file call of <SpillDir>/bg-<pid>.log, else the name
// of the call.
func (a *Agent) handleTool(c provider.ToolCall, env *tools.Env) string {
	if c.Name != "read_file" || a.SpillDir == "" {
		return c.Name
	}
	var args struct {
		Path string `json:"path"`
	}
	if json.Unmarshal([]byte(c.Args), &args) != nil || args.Path == "" {
		return c.Name
	}
	p := args.Path
	switch {
	case p == "~" || strings.HasPrefix(p, "~/"):
		home, err := os.UserHomeDir()
		if err != nil {
			return c.Name
		}
		p = filepath.Join(home, strings.TrimPrefix(p, "~"))
	case !filepath.IsAbs(p):
		if env == nil || env.WorkDir == "" {
			return c.Name
		}
		p = filepath.Join(env.WorkDir, p)
	}
	p = filepath.Clean(p)
	if filepath.Dir(p) != filepath.Clean(a.SpillDir) {
		return c.Name
	}
	if bgLogName.MatchString(filepath.Base(p)) {
		return bgLogTool
	}
	return c.Name
}

// bgLogName matches the file name of a background log.
var bgLogName = regexp.MustCompile(`^bg-[0-9]+\.log$`)

// toolText returns the stored text of one tool result. A terminal result and a background
// log read get the handles of root first. Then the text is redacted and truncated. The text of an
// outside result goes into the untrusted block last, so the spill note is inside the block and the
// close tag is never cut. The note of Tether Agent follows the block.
func (a *Agent) toolText(tool, root string, r tools.Result) string {
	s := r.Text
	if a.Handles != nil && (tool == "terminal" || tool == bgLogTool) {
		s = a.Handles.Swap(root, s, a.Redactor)
	}
	s = a.Redactor.Redact(s)
	max := a.config().Context.ToolOutputMaxChars
	var out string
	var err error
	if r.Outside {
		out, err = ctxmgr.TruncateNamed(s, max, a.SpillDir, tool)
	} else {
		out, err = ctxmgr.Truncate(s, max, a.SpillDir)
	}
	if err != nil {
		a.logger().Warn("agent: cannot write the spill file; the tool output is cut without a copy",
			"dir", a.SpillDir, "err", err.Error())
		out = cutNoSpill(ctxmgr.SanitizeUTF8(s), max)
	}
	if r.Outside {
		out = security.WrapUntrusted(tool, out)
	}
	if r.Note != "" {
		out += "\n\n" + r.Note
	}
	return out
}

// cutNoSpill keeps the head (60%) and the tail (30%) of s when no spill file can be written.
func cutNoSpill(s string, max int) string {
	r := []rune(s)
	head, tail := max*6/10, max*3/10
	return string(r[:head]) + fmt.Sprintf("\n[… %d chars omitted. The full output could not be saved.]\n", len(r)-head-tail) +
		string(r[len(r)-tail:])
}

// providerFor returns the provider of the session. ModelOverride is "name" or
// "name:model", where name is a key of Providers. An unknown name uses the default. With
// Chains, the result is the chain of the session.
func (a *Agent) providerFor(s *sessions.Session) provider.Provider {
	if a.Chains != nil {
		return a.chainFor(s)
	}
	if s == nil || s.ModelOverride == "" {
		return a.Prov
	}
	name, model, _ := strings.Cut(s.ModelOverride, ":")
	p, ok := a.Providers[name]
	if !ok || p == nil {
		a.logger().Warn("agent: the model override names an unknown provider; the default provider is used",
			"session", s.ID, "override", s.ModelOverride)
		return a.Prov
	}
	if model == "" {
		return p
	}
	return pinned{Provider: p, model: model}
}

// ProviderFor returns the provider of the session s, with its /model pin. The goal judge
// uses it when goals.judge_provider is empty.
func (a *Agent) ProviderFor(s *sessions.Session) provider.Provider {
	return a.providerFor(s)
}

// chainFor returns the chain of the session s from Chains. A pin "name:model" puts name
// first with model, then the default chain. No pin, a nil s, or an unknown name gives the
// default chain. A chain keeps its state in the shared Health, so a new chain on each call
// is cheap.
func (a *Agent) chainFor(s *sessions.Session) *provider.Chain {
	if s == nil || s.ModelOverride == "" {
		return a.Chains.ChainFor("primary", "")
	}
	name, model, _ := strings.Cut(s.ModelOverride, ":")
	if _, ok := a.Chains.Raw[name]; !ok {
		a.logger().Warn("agent: the model override names an unknown provider; the default provider is used",
			"session", s.ID, "override", s.ModelOverride)
		return a.Chains.ChainFor("primary", "")
	}
	return a.Chains.ChainFor(name, model)
}

// providerEntry returns the name of the provider entry of the session: the name of the
// model override when it names a known provider, else "primary".
func (a *Agent) providerEntry(s *sessions.Session) string {
	if s != nil && s.ModelOverride != "" {
		name, _, _ := strings.Cut(s.ModelOverride, ":")
		if a.Chains != nil {
			if _, ok := a.Chains.Raw[name]; ok {
				return name
			}
		} else if p, ok := a.Providers[name]; ok && p != nil {
			return name
		}
	}
	return "primary"
}

// visionInput applies the vision rule to the user message of a turn. It returns
// the text to save and the images to send inline. Each image of the turn gets an
// "[image: <path>]" marker in the text, so the transcript keeps only the paths.
//   - The provider entry of the session has vision: true. The images of the turn and the
//     files of the markers in text go inline.
//   - Else no image goes inline, and the markers stay as text for view_image.
//   - When no vision provider exists, each marker becomes NoVisionMarker.
func (a *Agent) visionInput(s *sessions.Session, text string, images []provider.Image) (string, []provider.Image) {
	cfg := a.config()
	content := text
	for _, img := range images {
		marker := "[image]"
		if img.Path != "" {
			marker = "[image: " + img.Path + "]"
		}
		if img.Path == "" || !strings.Contains(content, marker) {
			if content != "" {
				content += "\n"
			}
			content += marker
		}
	}
	if cfg.Providers[a.providerEntry(s)].Vision {
		out := append([]provider.Image(nil), images...)
		have := map[string]bool{}
		for _, img := range images {
			have[img.Path] = true
		}
		for _, p := range tools.ImagesFromMarkers(text) {
			if have[p] {
				continue
			}
			have[p] = true
			if !inFolder(a.MediaInbox, p) {
				a.logger().Debug("agent: an image marker is outside the media inbox, so it does not load", "path", p)
				continue
			}
			img, err := tools.LoadImageFile(p, int64(cfg.Media.VisionMaxBytes))
			if err != nil {
				a.logger().Warn("agent: the image of a marker does not go inline", "path", p, "err", err.Error())
				continue
			}
			out = append(out, img)
		}
		return content, out
	}
	if _, ok := tools.VisionProvider(cfg, a.Providers); !ok {
		content = tools.ReplaceImageMarkers(content, tools.NoVisionMarker)
	}
	return content, nil
}

// inFolder reports whether the file p is inside the folder dir, after the
// symbolic links of both paths are resolved.
func inFolder(dir, p string) bool {
	if dir == "" || !filepath.IsAbs(p) {
		return false
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		real = filepath.Clean(dir)
	}
	target, err := filepath.EvalSymlinks(filepath.Clean(p))
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(real, target)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// pinned is a provider entry with a model that replaces the model of the entry.
type pinned struct {
	provider.Provider
	model string
}

func (p pinned) Model() string { return p.model }

func (p pinned) Stream(ctx context.Context, req provider.Request) (<-chan provider.Event, error) {
	if req.Model == "" {
		req.Model = p.model
	}
	return p.Provider.Stream(ctx, req)
}

// memberDeny returns the refusal text for a call of a tool that a member cannot use.
func memberDeny(visible map[string]bool) string {
	names := make([]string, 0, len(visible))
	for n := range visible {
		names = append(names, n)
	}
	sort.Strings(names)
	list := "none"
	if len(names) > 0 {
		list = strings.Join(names, ", ")
	}
	return "This tool is for the owner only. A member can use these tools: " + list + "."
}

// visible returns the visible tool names and schemas of the turn.
func (a *Agent) visible(t Turn) (map[string]bool, []provider.ToolSchema) {
	if a.Tools == nil {
		return map[string]bool{}, nil
	}
	return a.Tools.Visible(t.Toolsets, t.RemoveTools)
}

// queueOutside keeps f for the next turn of sessionKey. An empty key keeps nothing.
func (a *Agent) queueOutside(sessionKey string, f tools.OutsideFacts) {
	if sessionKey == "" {
		return
	}
	a.outsideMu.Lock()
	defer a.outsideMu.Unlock()
	if a.pendingOutside == nil {
		a.pendingOutside = map[string]tools.OutsideFacts{}
	}
	cur := a.pendingOutside[sessionKey]
	cur.Sources = unionStrings(cur.Sources, f.Sources)
	cur.Hosts = unionStrings(cur.Hosts, f.Hosts)
	if len(f.ToolCounts) > 0 {
		counts := make(map[string]int, len(cur.ToolCounts)+len(f.ToolCounts))
		maps.Copy(counts, cur.ToolCounts)
		for k, v := range f.ToolCounts {
			counts[k] += v
		}
		cur.ToolCounts = counts
	}
	a.pendingOutside[sessionKey] = cur
}

// takeOutside returns and deletes the kept facts of sessionKey.
func (a *Agent) takeOutside(sessionKey string) tools.OutsideFacts {
	a.outsideMu.Lock()
	defer a.outsideMu.Unlock()
	f := a.pendingOutside[sessionKey]
	delete(a.pendingOutside, sessionKey)
	return f
}

// unionStrings returns a and b with no repeats. It keeps the order of first use.
func unionStrings(a, b []string) []string {
	out := append([]string(nil), a...)
	for _, v := range b {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// turnEnv returns the tool context of the turn.
func (a *Agent) turnEnv(t Turn) *tools.Env {
	env := t.Env
	if env == nil {
		env = &tools.Env{SessionID: t.Session.ID, SessionKey: t.Session.Key, Kind: t.Session.Kind, Channel: t.Session.Source, Member: t.Member}
	}
	if env.Values == nil {
		env.Values = map[string]any{}
	}
	if env.Log == nil {
		env.Log = a.logger()
	}
	return env
}

// checkpointLabelMax is the maximum number of runes of the task text in a checkpoint label.
const checkpointLabelMax = 40

// beginCheckpointTurn starts the checkpoint turn of t and puts its id into env. It returns
// the function that ends the turn, or nil when the run owns no turn.
func (a *Agent) beginCheckpointTurn(t Turn, env *tools.Env) func(ctx context.Context) {
	if t.review != nil {
		env.CheckpointTurn = ""
		return nil
	}
	if t.Session.Kind == KindSubagent && env.CheckpointTurn != "" {
		return nil
	}
	env.CheckpointTurn = ""
	if a.Checkpoints == nil {
		return nil
	}
	id := a.Checkpoints.BeginTurn(t.Session.ID, checkpointLabel(t))
	if id == "" {
		return nil
	}
	env.CheckpointTurn = id
	return func(ctx context.Context) { a.Checkpoints.EndTurn(ctx, id) }
}

// goCheckpointEnd runs end in a new goroutine and counts it until it returns.
func (a *Agent) goCheckpointEnd(ctx context.Context, end func(context.Context)) {
	a.ckEndMu.Lock()
	a.ckEndRun++
	a.ckEndMu.Unlock()
	go func() {
		defer func() {
			a.ckEndMu.Lock()
			a.ckEndRun--
			if a.ckEndRun == 0 && a.ckEndIdle != nil {
				close(a.ckEndIdle)
				a.ckEndIdle = nil
			}
			a.ckEndMu.Unlock()
		}()
		end(ctx)
	}()
}

// WaitCheckpointEnds waits until the "after" snapshot of each returned turn ends, or until
// timeout. It returns false at the timeout. Call it before the process exits, else the
// last snapshot can stop half done.
func (a *Agent) WaitCheckpointEnds(timeout time.Duration) bool {
	a.ckEndMu.Lock()
	if a.ckEndRun == 0 {
		a.ckEndMu.Unlock()
		return true
	}
	if a.ckEndIdle == nil {
		a.ckEndIdle = make(chan struct{})
	}
	idle := a.ckEndIdle
	a.ckEndMu.Unlock()
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-idle:
		return true
	case <-t.C:
		return false
	}
}

// checkpointLabel returns the label of the checkpoint turn of t: the owner words of the
// user text, or "subagent: " and the task text for a child.
func checkpointLabel(t Turn) string {
	if t.Session.Kind == KindSubagent {
		return "subagent: " + capRunes(oneLine(t.UserText), checkpointLabelMax)
	}
	return capRunes(oneLine(OwnerWords(t.UserText)), checkpointLabelMax)
}

// defaultConfig is the config of an Agent with no Cfg. The value is made once and shared.
// Callers only read it.
var defaultConfig = sync.OnceValue(func() *config.Config {
	c := config.Default()
	return &c
})

// config returns a.Cfg, or defaultConfig when a.Cfg is nil. It does not write to a, so
// two goroutines can call it on the same Agent.
func (a *Agent) config() *config.Config {
	if a.Cfg == nil {
		return defaultConfig()
	}
	return a.Cfg
}

func (a *Agent) logger() *slog.Logger {
	if a.Log == nil {
		return slog.Default()
	}
	return a.Log
}

// addUsage adds u to sum. The first call of the turn gives FirstTokenMS.
func addUsage(sum *provider.Usage, u provider.Usage, first bool) {
	sum.InputTokens += u.InputTokens
	sum.OutputTokens += u.OutputTokens
	sum.CacheReadTokens += u.CacheReadTokens
	sum.TotalMS += u.TotalMS
	if first {
		sum.FirstTokenMS = u.FirstTokenMS
	}
}

// joinNote puts note after text, with a blank line between them.
func joinNote(text, note string) string {
	if text == "" {
		return note
	}
	return text + "\n\n" + note
}

// nopSink ignores all output.
type nopSink struct{}

func (nopSink) Delta(string)          {}
func (nopSink) ToolStart(_, _ string) {}
func (nopSink) ToolEnd(string, bool)  {}
func (nopSink) Boundary()             {}
func (nopSink) Notice(string)         {}
