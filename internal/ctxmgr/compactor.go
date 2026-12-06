package ctxmgr

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// SummaryPrefix starts the message that replaces the compacted messages in the model view.
const SummaryPrefix = "[conversation summary]\n"

// TodoSnapshotHeader starts the task list at the end of a summary. The next compaction
// removes the list from this header to the end, so the summary keeps one list (Hermes
// TODO_INJECTION_HEADER).
const TodoSnapshotHeader = "[Your active task list was preserved across context compression]"

// StripTodoSnapshot returns summary without the task list snapshot: it removes the text
// from the first TodoSnapshotHeader to the end, and the white space before the header.
func StripTodoSnapshot(summary string) string {
	before, _, found := strings.Cut(summary, TodoSnapshotHeader)
	if !found {
		return summary
	}
	return strings.TrimRightFunc(before, unicode.IsSpace)
}

// maxFailures is the number of failed compactions in a row after which the user is told.
// It is the fallback when context.compact_max_failures is 0.
const maxFailures = 3

// The limits of the summary size in tokens (Hermes _MIN_SUMMARY_TOKENS and
// _SUMMARY_TOKENS_CEILING). They are the fallback when context.summary_min_tokens or
// context.summary_max_tokens is 0.
const (
	minSummaryTokens = 2000
	maxSummaryTokens = 12000
)

// The limits of one serialized message in the summary request (Hermes
// _serialize_for_summary).
const (
	contentMax  = 6000
	contentHead = 4000
	contentTail = 1500
	argsMax     = 1500
	argsHead    = 1200
)

// summaryTimeout ends a summary call that takes too long. It is the fallback when
// context.summary_timeout_s is 0.
const summaryTimeout = 5 * time.Minute

// ErrCompactionFailed is the error of Maybe after context.compact_max_failures failed
// compactions in a row (maxFailures when the key is 0).
var ErrCompactionFailed = errors.New("compaction failed")

// ErrCompactionStopped is the error of Maybe in the automatic check where
// context.compact_max_ineffective compactions in a row (2 when the key is 0) left the view
// over the compaction trigger. Automatic compaction then stops until the view is under the
// compaction trigger again.
var ErrCompactionStopped = errors.New("automatic compaction stopped")

// ErrCompactionCapStopped is also wrapped by the stop error when context.compact_at_tokens
// was the lower trigger. The session then waits for the ratio trigger until a check finds
// the view at or under the cap.
var ErrCompactionCapStopped = errors.New("ctxmgr: automatic compaction left the view over context.compact_at_tokens")

// SummaryPrompt is the system prompt of the summary call. It follows the
// structure of the Hermes context compressor.
const SummaryPrompt = `You make a context checkpoint for an agent conversation. The turns that you get are the source material. The agent continues the conversation with your summary in place of these turns.

Rules:
- Write only the summary. Do not add a greeting, a preamble, or a prefix.
- Write in the language that the user used in the conversation.
- Keep facts, decisions, file paths, commands, URLs, identifiers, numbers, error messages, and open tasks word for word.
- Be concrete. Do not write "made some changes"; write what changed and where.
- Never write API keys, tokens, passwords, or other secrets. Write [REDACTED] in their place.
- When the turns contain a PREVIOUS SUMMARY, keep all its information that is still true, and add the new turns to it.

Use this structure:

## Active Task
The most recent request of the user that is not done yet, in the exact words of the user. Write "None." only when the last request is fully done.

## Goal
What the user wants to do overall.

## Constraints and Preferences
The preferences, the constraints, and the important decisions of the user.

## Completed Actions
A numbered list: the action, the target, the result, and the tool.

## Active State
The working directory, the files that changed, the test status, and the running processes.

## Open Problems
The errors and the blockers that are not solved, with the exact error text.

## Pending User Asks
The questions and the requests of the user that have no answer yet. Write "None." when there are none.

## Relevant Files
The files that the agent read, changed, or created, with one short note for each.

## Critical Context
The values, the configuration details, and the data that the agent needs to continue.`

// Compaction is one row of the compactions table. Its summary replaces the stored
// messages from FromMessageID to UptoMessageID in the model view.
type Compaction struct {
	ID                           int64
	UptoMessageID, FromMessageID int64
	Summary                      string
	CreatedAt                    time.Time
}

// Result tells what one compaction did. It is the zero value when no compaction ran.
type Result struct {
	Replaced     int // the messages of the model view that the summary replaced
	TokensBefore int // the size of the view before the compaction
	TokensAfter  int // the size of the new view, as the next check measures it
}

// Compactor replaces the middle of a long conversation with a summary. It
// never changes the stored messages. It is safe for concurrent use.
type Compactor struct {
	Store *sessions.Store
	// DB is the state.db handle. Maybe reads and writes the compactions table with it.
	DB  *db.DB
	Cfg config.ContextConfig
	Log *slog.Logger
	// OnCompact runs one time for each compaction, after Maybe saves the summary and before
	// Maybe returns. view is the full model view before the compaction, and view[start:end]
	// is the part that the saved summary replaces. A failed attempt does not call it. It
	// must return at once, so it starts long work in its own goroutine. It can be nil.
	// outside is the union of the outside sources of the stored messages that the summary
	// replaces (OutsideIn).
	OnCompact func(ctx context.Context, s *sessions.Session, view []provider.Message, start, end int, outside []string)
	// Todo returns the task list snapshot of the session for the end of the summary, or "".
	// It can be nil.
	Todo func(ctx context.Context, sessionID string) string
	// Record records the usage of the summary call. It can be nil.
	Record provider.RecordUsage

	mu       sync.Mutex
	failures map[string]int
	thrash   map[string]*thrashState
	capStop  map[string]bool // the sessions in a cap stop
}

// maxIneffective is the number of compactions in a row that leave the view over the
// compaction trigger before the automatic check stops. Hermes agent/context_compressor.py uses the
// same limit. It is the fallback when context.compact_max_ineffective is 0.
const maxIneffective = 2

// thrashState is the anti-thrash state of one session. The system prompt and the tool
// schemas are a floor that a compaction cannot make smaller. When that floor and the
// protected messages are over the compaction trigger, each round compacts again and makes one more
// summary call.
type thrashState struct {
	verify  bool // a compaction ran, and the next check judges it
	strikes int  // the compactions in a row that left the view over the compaction trigger
}

// allowAuto records the result over of an automatic check of the session. It reports
// whether the check can compact. stopped is true only in the check where the strikes reach
// the limit, so the caller tells the user one time for each stop. A view under the
// compaction trigger clears the state. capped is true when context.compact_at_tokens is the
// trigger of this check. A stop with capped true starts a cap stop, and the session then
// uses the ratio trigger with a new strike count.
func (c *Compactor) allowAuto(sessionID string, over, capped bool) (allow, stopped bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !over {
		delete(c.thrash, sessionID)
		return true, false
	}
	st := c.thrash[sessionID]
	if st == nil {
		return true, false
	}
	limit := c.IneffectiveLimit()
	if st.verify {
		st.verify = false
		st.strikes++
		if st.strikes == limit {
			stopped = true
			if capped {
				if c.capStop == nil {
					c.capStop = map[string]bool{}
				}
				c.capStop[sessionID] = true
				delete(c.thrash, sessionID)
				c.logger().Warn(fmt.Sprintf("compaction did not bring the view under context.compact_at_tokens %s in a row; "+
					"automatic compaction now waits for context.compact_threshold of the context window. "+
					"A larger context.compact_at_tokens stops this warning", timesText(limit)), "session", sessionID)
				return false, true
			}
			c.logger().Warn(fmt.Sprintf("compaction did not bring the view under the compaction trigger %s in a row; "+
				"automatic compaction stops until the view is under the compaction trigger again. The system prompt "+
				"and the tool schemas can be too large for the context window", timesText(limit)), "session", sessionID)
		}
	}
	return st.strikes < limit, stopped
}

// TriggerFor returns the trigger of the next automatic check of the session. It is the ratio
// trigger while the session is in a cap stop, else the lower of the ratio trigger and
// Cfg.CompactAtTokens.
func (c *Compactor) TriggerFor(sessionID string, window int) int {
	c.mu.Lock()
	stopped := c.capStop[sessionID]
	c.mu.Unlock()
	if stopped {
		return Trigger(window, c.Cfg.CompactThreshold, 0)
	}
	return Trigger(window, c.Cfg.CompactThreshold, c.Cfg.CompactAtTokens)
}

// compactedNow marks that a compaction of the session ran, so the next check judges it. A
// forced compaction clears the strikes first.
func (c *Compactor) compactedNow(sessionID string, force bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.thrash == nil {
		c.thrash = map[string]*thrashState{}
	}
	st := c.thrash[sessionID]
	if st == nil || force {
		st = &thrashState{}
		c.thrash[sessionID] = st
	}
	st.verify = true
}

// Maybe compacts the session when its model view is above the compaction trigger, or when
// force is true. The trigger comes from TriggerFor: Cfg.CompactThreshold of window, or
// Cfg.CompactAtTokens when that value is lower. It uses prov for the summary. compacted is true when a compaction
// ran. A failed summary call returns false and a nil error, and the next call tries again.
// At the failure number context.compact_max_failures in a row (3 when the key is 0), the
// error wraps ErrCompactionFailed, so the caller can tell the user. In the automatic check
// that stops automatic compaction, the error wraps ErrCompactionStopped. When the cap was the
// lower trigger, the stop error also wraps ErrCompactionCapStopped.
func (c *Compactor) Maybe(ctx context.Context, s *sessions.Session, prov provider.Provider, window int, force bool) (compacted bool, err error) {
	stored, err := c.Store.Messages(ctx, s.ID)
	if err != nil {
		return false, fmt.Errorf("compaction: %w", err)
	}
	return c.MaybeStored(ctx, s, prov, window, force, stored, 0)
}

// MaybeStored is Maybe with the stored messages of the session that the caller read. A
// compaction does not change the stored messages, so the caller can use stored again
// after the compaction. fixed is the token estimate of the system prompt and the tool
// schemas of the next request (EstimateFixed). The check uses it when no provider count
// is available, for example after a compaction or with a provider that gives no usage.
// MaybeStored passes up the error of MaybeStoredView.
func (c *Compactor) MaybeStored(ctx context.Context, s *sessions.Session, prov provider.Provider, window int, force bool, stored []sessions.StoredMessage, fixed int) (compacted bool, err error) {
	res, _, err := c.MaybeStoredView(ctx, s, prov, window, force, stored, fixed)
	return res.Replaced > 0, err
}

// MaybeStoredView is MaybeStored, and it also returns the result of the compaction and the
// compactions that the check read with LatestCompaction. A compaction ran when
// res.Replaced is more than 0. Else res is the zero value. comps is nil when the read
// failed. comps is also nil when a compaction ran, because the new compaction row makes
// the read old. In the check that stops automatic compaction, the error wraps
// ErrCompactionStopped, res is the zero value, and comps is the valid read.
func (c *Compactor) MaybeStoredView(ctx context.Context, s *sessions.Session, prov provider.Provider, window int, force bool, stored []sessions.StoredMessage, fixed int) (res Result, comps []Compaction, err error) {
	comps, err = LatestCompaction(ctx, c.DB, s.ID)
	if err != nil {
		return Result{}, nil, err
	}
	view := BuildStoredView(stored, comps)
	last, at := lastPrompt(stored, comps)
	before := ViewSize(last, at, fixed, view)
	if !force && c.Cfg.CompactAtTokens > 0 && !OverTrigger(before, c.Cfg.CompactAtTokens) {
		c.mu.Lock()
		delete(c.capStop, s.ID)
		c.mu.Unlock()
	}
	trigger := c.TriggerFor(s.ID, window)
	if !force {
		capped := trigger < Trigger(window, c.Cfg.CompactThreshold, 0)
		over := OverTrigger(before, trigger)
		allow, stopped := c.allowAuto(s.ID, over, capped)
		if stopped && capped {
			return Result{}, comps, fmt.Errorf("%w: %w: %d compactions in a row", ErrCompactionStopped, ErrCompactionCapStopped, c.IneffectiveLimit())
		}
		if stopped {
			return Result{}, comps, fmt.Errorf("%w: %d compactions in a row left the view over the compaction trigger", ErrCompactionStopped, c.IneffectiveLimit())
		}
		if !allow || !over {
			return Result{}, comps, nil
		}
	}
	msgs := make([]provider.Message, len(view))
	for i, v := range view {
		msgs[i] = v.Msg
	}
	start, end, ok := SelectRange(msgs, c.Cfg.ProtectFirstN, c.Cfg.ProtectLastN)
	if !ok {
		return Result{}, comps, nil
	}
	// The previous summary goes into the new summary, so the view keeps one summary.
	prevIdx := summaryIndex(view)
	if prevIdx >= 0 && prevIdx < start {
		start = prevIdx
	}
	if prevIdx >= end {
		return Result{}, comps, nil
	}
	from, upto := rangeIDs(view[start:end], comps)
	if from == 0 || upto == 0 {
		return Result{}, comps, nil
	}
	summary, err := c.summarize(ctx, prov, s.ID, msgs[start:end], trigger)
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, comps, nil
		}
		return Result{}, comps, c.fail(s.ID, err)
	}
	// A summary model can copy the old snapshot, and the summary must keep one snapshot.
	// The snapshot is part of the stored summary, so each later request has the same bytes.
	summary = StripTodoSnapshot(summary)
	if c.Todo != nil {
		if snap := c.Todo(ctx, s.ID); snap != "" {
			summary += "\n\n" + snap
		}
	}
	if _, err := c.DB.ExecContext(context.WithoutCancel(ctx), `INSERT INTO compactions
		(session_id, from_message_id, upto_message_id, summary, created_at) VALUES (?, ?, ?, ?, ?)`,
		s.ID, from, upto, summary, time.Now().UnixMilli()); err != nil {
		return Result{}, comps, c.fail(s.ID, fmt.Errorf("save the summary: %w", err))
	}
	c.mu.Lock()
	delete(c.failures, s.ID)
	c.mu.Unlock()
	c.compactedNow(s.ID, force)
	after := make([]StoredView, 0, len(view)-(end-start)+1)
	after = append(after, view[:start]...)
	after = append(after, summaryView(Compaction{Summary: summary}))
	after = append(after, view[end:]...)
	// With no fixed, for example in the first /compact after a restart, a provider count in
	// before includes the system prompt and the tools. The same parts then go into after.
	afterFixed := fixed
	if afterFixed <= 0 && last > 0 {
		afterFixed = fixedFromCount(last, at, view)
	}
	res = Result{Replaced: end - start, TokensBefore: before, TokensAfter: ViewSize(0, 0, afterFixed, after)}
	c.logger().Info("compaction done", "session", s.ID, "from", from, "upto", upto, "messages", end-start,
		"tokens_before", res.TokensBefore, "tokens_after", res.TokensAfter)
	// The hook runs only after the save, so each saved compaction gets one review of the
	// range that it replaces. The call is in this goroutine, so the hook reads the state of
	// the turn before the turn continues.
	if c.OnCompact != nil {
		c.OnCompact(context.WithoutCancel(ctx), s, msgs, start, end, OutsideIn(stored, from, upto))
	}
	return res, nil, nil
}

// OutsideIn returns the sorted union of the outside sources of the stored messages whose id is
// from to upto, both included. A compaction summary has the flags of the messages that it
// replaces, so a review of a compacted range still sees them.
func OutsideIn(stored []sessions.StoredMessage, from, upto int64) []string {
	set := map[string]bool{}
	for _, m := range stored {
		if m.ID < from || m.ID > upto {
			continue
		}
		for _, src := range m.Meta.Outside {
			set[src] = true
		}
	}
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for src := range set {
		out = append(out, src)
	}
	sort.Strings(out)
	return out
}

// View returns the model view of the session: the stored messages with the latest
// compaction applied.
func (c *Compactor) View(ctx context.Context, sessionID string) ([]StoredView, error) {
	stored, err := c.Store.Messages(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("compaction: %w", err)
	}
	comps, err := LatestCompaction(ctx, c.DB, sessionID)
	if err != nil {
		return nil, err
	}
	return BuildStoredView(stored, comps), nil
}

// summarize sends msgs to prov and returns the summary text. sessionID is the session
// that the summary call records its usage to. The call also sends it as the OpenCode
// session, not as a cache key, because the summary prefix differs from the chat prefix.
func (c *Compactor) summarize(ctx context.Context, prov provider.Provider, sessionID string, msgs []provider.Message, trigger int) (string, error) {
	lo, hi := c.summaryTokenLimits()
	target := min(max(int(c.Cfg.SummaryTargetRatio*float64(trigger)), lo), hi)
	body := fmt.Sprintf("Make the checkpoint summary of the conversation turns below. Target about %d tokens.\n\nTURNS TO SUMMARIZE:\n\n%s",
		target, serialize(msgs))
	cctx, cancel := context.WithTimeout(ctx, c.summaryTimeLimit())
	defer cancel()
	ch, err := prov.Stream(cctx, provider.Request{
		System:    SummaryPrompt,
		Messages:  []provider.Message{{Role: provider.RoleUser, Content: body}},
		MaxTokens: target * 13 / 10,
		Session:   sessionID,
	})
	if err != nil {
		return "", err
	}
	res, err := provider.Collect(ch, nil)
	if err != nil {
		return "", err
	}
	// The provider billed the call, also when the text is empty. Record the usage before the
	// empty-text check.
	if c.Record != nil {
		c.Record(ctx, sessionID, "compaction", prov, res)
	}
	text := strings.TrimSpace(res.Text)
	if text == "" {
		return "", errors.New("the model sent an empty summary")
	}
	return text, nil
}

// fail counts one failure of the session. It returns an error that wraps
// ErrCompactionFailed at each context.compact_max_failures-th failure in a row (maxFailures
// when the key is 0), else nil.
func (c *Compactor) fail(sessionID string, cause error) error {
	limit := c.failureLimit()
	c.mu.Lock()
	if c.failures == nil {
		c.failures = map[string]int{}
	}
	c.failures[sessionID]++
	n := c.failures[sessionID]
	if n >= limit {
		delete(c.failures, sessionID)
	}
	c.mu.Unlock()
	c.logger().Warn("compaction failed; the turn continues without compaction", "session", sessionID, "failures", n, "err", cause.Error())
	if n < limit {
		return nil
	}
	return fmt.Errorf("%w %d times in a row; the conversation continues without compaction: %v", ErrCompactionFailed, n, cause)
}

// failureLimit returns the failures in a row after which the user is told.
func (c *Compactor) failureLimit() int {
	if c.Cfg.CompactMaxFailures > 0 {
		return c.Cfg.CompactMaxFailures
	}
	return maxFailures
}

// IneffectiveLimit returns the ineffective compactions in a row that stop the automatic
// compaction (context.compact_max_ineffective, or 2 when the key is 0).
func (c *Compactor) IneffectiveLimit() int {
	if c.Cfg.CompactMaxIneffective > 0 {
		return c.Cfg.CompactMaxIneffective
	}
	return maxIneffective
}

// summaryTokenLimits returns the lowest and the highest size of a summary in tokens.
func (c *Compactor) summaryTokenLimits() (lo, hi int) {
	lo, hi = minSummaryTokens, maxSummaryTokens
	if c.Cfg.SummaryMinTokens > 0 {
		lo = c.Cfg.SummaryMinTokens
	}
	if c.Cfg.SummaryMaxTokens > 0 {
		hi = c.Cfg.SummaryMaxTokens
	}
	return lo, hi
}

// summaryTimeLimit returns the time limit of one summary call.
func (c *Compactor) summaryTimeLimit() time.Duration {
	if c.Cfg.SummaryTimeoutS > 0 {
		return time.Duration(c.Cfg.SummaryTimeoutS) * time.Second
	}
	return summaryTimeout
}

// timesText returns n as the words of a count of times: "one time", "two times", "3 times".
func timesText(n int) string {
	switch n {
	case 1:
		return "one time"
	case 2:
		return "two times"
	}
	return fmt.Sprintf("%d times", n)
}

func (c *Compactor) logger() *slog.Logger {
	if c.Log == nil {
		return slog.Default()
	}
	return c.Log
}

// LoadCompactions returns the compactions of the session in id order.
func LoadCompactions(ctx context.Context, d *db.DB, sessionID string) ([]Compaction, error) {
	return loadCompactions(ctx, d, sessionID, `SELECT id, from_message_id, upto_message_id, summary, created_at
		FROM compactions WHERE session_id = ? ORDER BY id`)
}

// LatestCompaction returns the latest compaction of the session, or no compaction. The
// model view uses only the latest compaction, because each summary also holds the
// previous summary. Thus the read does not get the old summaries.
func LatestCompaction(ctx context.Context, d *db.DB, sessionID string) ([]Compaction, error) {
	return loadCompactions(ctx, d, sessionID, `SELECT id, from_message_id, upto_message_id, summary, created_at
		FROM compactions WHERE session_id = ? ORDER BY id DESC LIMIT 1`)
}

// loadCompactions returns the compactions that query gives for the session.
func loadCompactions(ctx context.Context, d *db.DB, sessionID, query string) ([]Compaction, error) {
	if d == nil {
		return nil, nil
	}
	rows, err := d.QueryContext(ctx, query, sessionID)
	if err != nil {
		return nil, fmt.Errorf("compaction: read the compactions of %s: %w", sessionID, err)
	}
	defer rows.Close()
	var out []Compaction
	for rows.Next() {
		var (
			c  Compaction
			at int64
		)
		if err := rows.Scan(&c.ID, &c.FromMessageID, &c.UptoMessageID, &c.Summary, &at); err != nil {
			return nil, fmt.Errorf("compaction: read the compactions of %s: %w", sessionID, err)
		}
		c.CreatedAt = time.UnixMilli(at).UTC()
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("compaction: read the compactions of %s: %w", sessionID, err)
	}
	return out, nil
}

// StoredSize returns the size in tokens of the model view of stored with the compaction
// comps. It is the size that MaybeStoredView compares with the compaction trigger. fixed is the
// estimate of the system prompt and the tool schemas (EstimateFixed), or 0.
func StoredSize(stored []sessions.StoredMessage, comps []Compaction, fixed int) int {
	view := BuildStoredView(stored, comps)
	last, at := lastPrompt(stored, comps)
	return ViewSize(last, at, fixed, view)
}

// lastPrompt returns the prompt tokens of the last response, and the id before that
// response, so ViewSize also counts the response text. A response from before the latest
// compaction does not count, because its prompt held the messages that the summary
// replaced. The prompt tokens are the input, the cache reads, and the cache writes.
func lastPrompt(stored []sessions.StoredMessage, comps []Compaction) (tokens int, atMessage int64) {
	var after time.Time
	if len(comps) > 0 {
		after = comps[len(comps)-1].CreatedAt
	}
	for i := len(stored) - 1; i >= 0; i-- {
		m := stored[i]
		if len(comps) > 0 && !m.At.After(after) {
			return 0, 0
		}
		if m.Msg.Role != provider.RoleAssistant {
			continue
		}
		if n := m.Meta.Usage.PromptTokens(); n > 0 {
			return n, m.ID - 1
		}
	}
	return 0, 0
}

// fixedFromCount estimates the size of the system prompt and the tools from the provider
// count tokens of the prompt that held the messages of view up to the id atMessage. The
// summary message has id 0, so it counts as a message of that prompt.
func fixedFromCount(tokens int, atMessage int64, view []StoredView) int {
	var sent []provider.Message
	for _, v := range view {
		if v.ID <= atMessage {
			sent = append(sent, v.Msg)
		}
	}
	return max(tokens-EstimateChars(sent), 0)
}

// summaryIndex returns the index of the summary message in view, or -1.
func summaryIndex(view []StoredView) int {
	for i, v := range view {
		if v.ID == 0 && strings.HasPrefix(v.Msg.Content, SummaryPrefix) {
			return i
		}
	}
	return -1
}

// rangeIDs returns the first and the last stored message id that part covers. When part
// holds the previous summary, the range starts where the previous compaction started. Other
// messages with id 0, for example a synthetic tool result, do not change the range.
func rangeIDs(part []StoredView, comps []Compaction) (from, upto int64) {
	for _, v := range part {
		if v.ID == 0 {
			isSummary := strings.HasPrefix(v.Msg.Content, SummaryPrefix)
			if isSummary && len(comps) > 0 && (from == 0 || comps[len(comps)-1].FromMessageID < from) {
				from = comps[len(comps)-1].FromMessageID
			}
			continue
		}
		if from == 0 || v.ID < from {
			from = v.ID
		}
		upto = max(upto, v.ID)
	}
	if upto == 0 && len(comps) > 0 {
		upto = comps[len(comps)-1].UptoMessageID
	}
	return from, upto
}

// serialize returns msgs as labeled text for the summary request (Hermes
// _serialize_for_summary). The tool results are already redacted by the agent loop.
func serialize(msgs []provider.Message) string {
	parts := make([]string, 0, len(msgs))
	for _, m := range msgs {
		content := cutMiddle(m.Content)
		switch {
		case m.Role == provider.RoleUser && strings.HasPrefix(m.Content, SummaryPrefix):
			// The old snapshot does not go to the summary model. Maybe adds a new one.
			parts = append(parts, "[PREVIOUS SUMMARY]:\n"+StripTodoSnapshot(strings.TrimPrefix(m.Content, SummaryPrefix)))
		case m.Role == provider.RoleTool:
			parts = append(parts, fmt.Sprintf("[TOOL RESULT %s]: %s", m.ToolCallID, content))
		case m.Role == provider.RoleAssistant:
			if len(m.ToolCalls) > 0 {
				calls := make([]string, len(m.ToolCalls))
				for i, tc := range m.ToolCalls {
					args := tc.Args
					if len(args) > argsMax {
						args = SanitizeUTF8(args[:argsHead]) + "..."
					}
					calls[i] = "  " + tc.Name + "(" + args + ")"
				}
				content += "\n[Tool calls:\n" + strings.Join(calls, "\n") + "\n]"
			}
			parts = append(parts, "[ASSISTANT]: "+content)
		default:
			parts = append(parts, "["+strings.ToUpper(string(m.Role))+"]: "+content)
		}
	}
	return strings.Join(parts, "\n\n")
}

// cutMiddle keeps the head and the tail of a long message body.
func cutMiddle(s string) string {
	if len(s) <= contentMax {
		return s
	}
	return SanitizeUTF8(s[:contentHead]) + "\n...[truncated]...\n" + SanitizeUTF8(s[len(s)-contentTail:])
}
