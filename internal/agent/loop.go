// Package agent runs the agent loop: model calls, tool rounds, the steer queue, and the
// system prompt.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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

// NoteCompactionFailed is the warning to the user when the automatic compaction fails
// context.compact_max_failures times in a row, or a multiple of it. The values are the count
// of the failures, the cause, and the wait before the next automatic try.
const NoteCompactionFailed = "⚠️ Context compaction failed %s in a row. Cause: %s. The chat keeps all its messages. The next automatic try is in %s or later. Send /compact to try now."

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

// TimeSink is an optional Sink that shows the elapsed time of a running tool call of the main
// agent. tool is the name of the tool. Dispatch calls ToolTime only for a tool with the
// tools.TimerShow rule, and calls stop when the call ends. ToolTime and each stop must be safe
// for concurrent use, because a parallel round calls them from several goroutines. A child run
// never gets the time from a sink.
type TimeSink interface {
	ToolTime(tool string) (stop func())
}

// Agent runs the turns of all sessions. One Agent is shared by all channels.
type Agent struct {
	// Chains builds the chain of each session from the raw adapters. It is required.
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
	// Tiers holds the cache tier of each chat session for provider.cache_ttl auto.
	Tiers cacheTiers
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

	// endTrace is a test hook. It gets the name of each end step of a turn when the step runs.
	endTrace func(step string)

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
	// compactionRead is a test hook. viewOf calls it before it reads the compaction in use.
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
	// Env is the tool context. Its Session must stay the same for a session across turns.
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
	// Force makes the first model call of the turn also try the entries that the chain skips
	// (provider.Request.Force).
	Force bool
	// OnStream runs one time, at the first stream event of the turn that is not an error, and
	// before the sink gets the first text. It can be nil.
	OnStream func()
	// ReuseNote makes the turn use the last stored row in place of a new user row. The row
	// must be an own user row with the same text, of today or with no time prefix due. No
	// restore note can be pending.
	ReuseNote bool
	// OutsideFacts holds the outside facts of an earlier turn. The turn starts with them.
	OutsideFacts tools.OutsideFacts
	// Limit tells that the turn continues work after a limit. The turn holds its notices until
	// the first good stream event, and drops them when no such event comes. It adds no user
	// turn to the reviews.
	Limit bool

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
	// Streamed is true after the first stream event of the turn that is not an error, also
	// when the turn ends with an error.
	Streamed bool

	// usedMemory tells that the turn called memory with an action that is not search or
	// read. usedSkills tells that the turn called skill_manage. Such a call resets the review
	// count (Hermes).
	usedMemory, usedSkills bool
	// limitTurn tells that the turn continued work after a limit (Turn.Limit), so the reviews
	// count no user turn for it.
	limitTurn bool
	// limitNote tells that the user row of a limit turn is LimitNote, which userTurns does not
	// count. The limit turn of a goal has another text.
	limitNote bool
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

// turnRun holds the state that the phases of one turn share. RunTurn makes it, and each phase
// gets it by pointer.
type turnRun struct {
	t   Turn
	res *TurnResult // the named result of RunTurn
	// lastReq is the last model request of the turn. The review triggers use its shape.
	lastReq   provider.Request
	heldCalls []heldCall
	system    string
	frozenAt  time.Time

	cfg         *config.Config
	maxTurns    int
	live        bool
	sink        Sink
	env         *tools.Env
	dbCtx       context.Context // a context without cancel, for the writes
	prov        provider.Provider
	schemas     []provider.ToolSchema
	deny        string
	turnVisible map[string]bool
	channel     string
	ts          *turnState
	hist        *turnHistory
	cacheKey    string
	lastText    string
	failures    failureTracker
	policy      turnPolicy
	// ckEnd ends the checkpoint turn. It is nil when the run owns no checkpoint turn.
	ckEnd func(context.Context)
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
	run := &turnRun{t: t, res: &res}
	defer func() {
		// The turn returns the steer also after a cancel. The gateway applies the Hermes
		// rule "a stop supersedes the steer", or keeps the text for a take-over.
		res.PendingSteer = t.Steer.Drain()
	}()
	a.turnSetup(ctx, run)
	if !run.policy.startReviews {
		ctx = WithNoReview(ctx)
	}
	// The writes use a context without cancel, so a /stop does not lose a finished message.
	run.dbCtx = context.WithoutCancel(ctx)
	// endTurn runs before the steer drain above, also after a panic of a later step.
	defer a.endTurn(ctx, run, &err)
	env := run.env
	// One checkpoint turn covers the turn and its foreground children.
	a.beginCheckpointTurn(run)
	for _, src := range t.Outside {
		tools.MarkOutside(env, src, "")
	}
	tools.AddOutside(env, a.takeOutside(t.Session.Key))
	tools.AddOutside(env, t.OutsideFacts)
	a.turnTools(ctx, run)

	// A restore note of /rollback goes into the saved user row, so the system prompt stays
	// byte-stable and a later turn and a compaction see the note.
	note := ""
	if run.policy.rollbackNote {
		note = a.rollbackNote(run.dbCtx, t.Session.ID)
	}
	// The stored user message keeps only the image markers. The images go inline only to a
	// vision model.
	content, images := a.visionInput(t.Session, t.UserText, t.Images)
	content = note + content
	ts := &turnState{sessionID: t.Session.ID, images: images, patched: map[int64]string{}}
	run.ts = ts
	if run.policy.review {
		ts.history = t.review.history
	}
	// A message on a later day than the frozen prompt tells the model the date.
	now := time.Now()
	prefix := NowPrefix(run.frozenAt, now)
	var last sessions.StoredMessage
	reuse := false
	if t.ReuseNote && note == "" {
		last, reuse = a.lastNote(run.dbCtx, t.Session.ID, content, prefix, now)
	}
	if reuse {
		ts.userID = last.ID
		ts.msgs = append(ts.msgs, last.Msg)
		ts.ids = append(ts.ids, last.ID)
	} else {
		user := provider.Message{Role: provider.RoleUser, Content: prefix + content}
		// The member flag keeps the words of a member out of the owner quote check.
		if ts.userID, err = a.save(run.dbCtx, ts, user, sessions.MessageMeta{Outside: tools.Outside(env).Sources, Member: t.Member}); err != nil {
			return res, err
		}
	}
	if note != "" {
		a.clearRollbackNote(run.dbCtx, t.Session.ID)
	}

	// A review run sends the copy of the parent view, so it uses the cache key of the
	// parent.
	run.cacheKey = t.Session.ID
	if run.policy.review && t.Session.ParentID != "" {
		run.cacheKey = t.Session.ParentID
	}
	run.failures = failureTracker{limit: a.config().Agent.MaxSameToolFailures}
	run.hist = newTurnHistory(a.Store, ts.sessionID)
	for round := 1; ; round++ {
		if done, err := a.turnRound(ctx, run, round); done {
			return res, err
		}
	}
}

// endTurn runs the end steps of a turn in a fixed order. Each step runs only when its setup ran.
// It does not recover a panic, so the recovery of the gateway still logs it.
func (a *Agent) endTurn(ctx context.Context, run *turnRun, errp *error) {
	step := func(name string) {
		if a.endTrace != nil {
			a.endTrace(name)
		}
	}
	if run.ts != nil && !run.policy.review {
		step("media")
		// ts.msgs holds only the messages of this turn, so a file of an earlier turn is
		// never sent again.
		run.res.Media = turnMedia(run.ts.msgs)
	}
	// With memory.notifications: verbose, a chat turn sends one change line with the memory
	// edits of the turn. With on, the line has only the rule writes of the turn. A held write
	// sends its card. A skill change makes no chat line. The step runs after the answer is saved.
	if run.env != nil && run.policy.chatCard {
		step("card")
		var refs []tools.EditRef
		for _, ref := range tools.Edits(run.env) {
			if ref.Kind != "skill" {
				refs = append(refs, ref)
			}
		}
		a.sendCard(run.dbCtx, run.t.Session.Key, callerChatTurn, refs, nil, run.heldCalls, tools.Outside(run.env), run.t.Card, run.t.Notify)
	}
	if run.env != nil {
		step("outside")
		run.res.Outside = tools.Outside(run.env)
	}
	// The "after" snapshot runs also after an error or a stop. It runs in its own goroutine,
	// so the answer and the next message do not wait for the git snapshots. The project lock
	// of the checkpoint manager keeps it apart from a take, a prune, and a restore of the
	// same project.
	if run.ckEnd != nil {
		step("checkpoint")
		a.goCheckpointEnd(context.WithoutCancel(ctx), run.ckEnd)
	}
	// A review can write the owner memory and the skills. A member turn has WithNoReview in ctx.
	if run.env != nil {
		step("reviews")
		counted := *run.res
		counted.limitTurn = run.t.Limit
		counted.limitNote = run.t.Limit && run.t.UserText == LimitNote
		if *errp != nil {
			counted.Final = ""
		}
		// The review runs in its own goroutine, so this does not block the turn.
		a.MaybeStartReviews(context.WithoutCancel(ctx), run.t.Session, run.lastReq, counted, run.t.Notify, run.t.Card)
	}
}

// toolRowMeta returns the stored data of one tool row. A failed call has the error flag
// (tools.CallFailed). The duration does not count the time of a file checkpoint, because the
// checkpoint runs before the tool. A round that a stop cut saves NULL in both columns, because
// its values are not complete.
func toolRowMeta(name string, r tools.Result, d time.Duration, interrupted bool, outside []string) sessions.MessageMeta {
	m := sessions.MessageMeta{Outside: outside}
	if interrupted {
		return m
	}
	failed := tools.CallFailed(name, r)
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
// of the turn (withObserved). A nil comps makes viewOf read the compaction in use.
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

// streamWatch tells what the stream of one model call did.
type streamWatch struct {
	// onGood runs one time, before the relay sends the first event that is not an error. It can
	// be nil.
	onGood func()
	// good is true after the first event that is not an error. Read it after callModel returns.
	good bool
	// opened is true when the provider returned a stream, so the error of the call, if any,
	// came in the stream. Read it after callModel returns.
	opened bool
}

// callModel streams one request. It returns when the stream ends, when ctx ends, or when
// the stream sends no event for the stream idle limit. The result keeps the partial text.
// When live is true, the chain sends its wait and quota notices to sink. w records the first
// event that is not an error. A nil w watches nothing.
//
// When prov is a chain, an error in the stream goes to Chain.StreamFailed, which classes it
// and records it. A cancel and the idle limit do not go there.
func (a *Agent) callModel(ctx context.Context, prov provider.Provider, req provider.Request, sink Sink, live bool, w *streamWatch) (provider.Result, error) {
	ctx = withNotices(ctx, live, sink)
	idleLimit := a.streamIdleLimit()
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ch, err := prov.Stream(cctx, req)
	if err != nil {
		return provider.Result{}, err
	}
	if w != nil {
		w.opened = true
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
				if w != nil && !w.good && ev.Type != provider.EventError {
					w.good = true
					if w.onGood != nil {
						w.onGood()
						// The time of onGood is not idle time of the stream.
						idle.Reset(idleLimit)
					}
				}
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
	case err != nil:
		err = provider.StreamError(prov, res, err)
	}
	return res, err
}

// callSummary makes the summary call, and one more call when the text is empty.
func (a *Agent) callSummary(ctx context.Context, prov provider.Provider, req provider.Request, sink Sink, live bool) (out provider.Result, usage provider.Usage, err error) {
	for attempt := 1; ; attempt++ {
		out, err = a.callModel(ctx, prov, req, sink, live, nil)
		addUsage(&usage, out.Usage, attempt == 1)
		if err != nil || strings.TrimSpace(out.Text) != "" || attempt == 2 {
			return out, usage, err
		}
	}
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

// turnEnv returns the tool context of the turn.
func (a *Agent) turnEnv(t Turn) *tools.Env {
	env := t.Env
	if env == nil {
		env = &tools.Env{
			SessionID: t.Session.ID, SessionKey: t.Session.Key, Kind: t.Session.Kind, Channel: t.Session.Source, Member: t.Member,
			Session: tools.NewSessionState(tools.TodoLimits{MaxItems: a.config().Todo.MaxItems, MaxChars: a.config().Todo.MaxItemChars}),
		}
	}
	if env.Log == nil {
		env.Log = a.logger()
	}
	return env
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
	sum.CacheWriteTokens += u.CacheWriteTokens
	sum.CacheWrite1hTokens += u.CacheWrite1hTokens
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
