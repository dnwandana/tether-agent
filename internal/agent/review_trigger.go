package agent

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// reviewMinUserTurns is the default of review.min_user_turns: the number of user turns that
// a session needs before a review at compaction or at /new.
const reviewMinUserTurns = 6

// ReviewCounters counts, for each session, the user turns and the tool rounds since the
// last review. It also keeps the system prompt, the tool schemas, the tool
// context, and the notice function of the last turn of each session. A review at
// compaction or at /new uses them, so its prompt cache hits. The zero value is ready to
// use. It is safe for concurrent use.
type ReviewCounters struct {
	mu sync.Mutex
	m  map[string]*reviewState
}

// reviewState is the review data of one session.
type reviewState struct {
	userTurns, toolRounds int
	// hydrated is true when userTurns includes the user turns before this process.
	hydrated bool
	// haveShape is true when system and schemas are set.
	haveShape bool
	system    string
	schemas   []provider.ToolSchema
	env       *tools.Env
	notify    func(string)
	card      func(Notice)
	// mode is the /mode value of the last turn.
	mode string
}

// state returns the data of the session. The caller holds c.mu.
func (c *ReviewCounters) state(id string) *reviewState {
	if c.m == nil {
		c.m = map[string]*reviewState{}
	}
	st := c.m[id]
	if st == nil {
		st = &reviewState{}
		c.m[id] = st
	}
	return st
}

// remember keeps the request shape and the notice function of the current turn.
func (c *ReviewCounters) remember(id, system string, schemas []provider.ToolSchema, env *tools.Env, notify func(string), card func(Notice), mode string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.state(id)
	st.haveShape, st.system, st.schemas, st.env, st.mode = true, system, schemas, env, mode
	if notify != nil {
		st.notify = notify
	}
	if card != nil {
		st.card = card
	}
}

// shape returns a copy of the data of the session. It adds no entry for an unknown
// session, because /compact can read a session that has no turn in this process.
func (c *ReviewCounters) shape(id string) reviewState {
	c.mu.Lock()
	defer c.mu.Unlock()
	if st := c.m[id]; st != nil {
		return *st
	}
	return reviewState{}
}

// reset sets both counters of the session to 0, because a full review starts.
func (c *ReviewCounters) reset(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if st := c.m[id]; st != nil {
		st.userTurns, st.toolRounds = 0, 0
	}
}

// Len returns the number of sessions that have review data.
func (c *ReviewCounters) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.m)
}

// Forget removes the data of the session. A later turn of the session reads its user
// turns from the store again.
func (c *ReviewCounters) Forget(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.m, id)
}

type noReviewKey struct{}

// WithNoReview returns a copy of ctx that stops each background review that starts from it.
func WithNoReview(ctx context.Context) context.Context {
	return context.WithValue(ctx, noReviewKey{}, true)
}

// NoReview reports whether ctx comes from WithNoReview.
func NoReview(ctx context.Context) bool {
	v, _ := ctx.Value(noReviewKey{}).(bool)
	return v
}

// noReviews reports whether a session of the kind never gets a review.
func noReviews(kind string) bool {
	return kind == "cron" || kind == KindSubagent || kind == KindReview || kind == sessions.KindTidy
}

// MaybeStartReviews counts the turn and starts a background review when a count is
// reached. These rules apply:
//   - A memory review is due after memory.review_interval_turns user turns.
//   - A skill review is due after skills.review_interval_tool_rounds tool rounds.
//   - Two reviews that are due together run as one.
//   - A review starts only after a turn with a final answer.
//   - A cron, subagent, or review session never gets a review.
//   - A context from WithNoReview starts no review.
//   - A count needs its tool (memory or skill_manage) in lastReq.Tools.
//   - A turn that called the tool itself resets the count of the tool (Hermes). A memory
//     search or read does not count.
//   - A turn that continues work after a limit (Turn.Limit) adds no user turn. It still adds
//     its tool rounds.
//
// The review gets notify and card. MaybeStartReviews does not wait for the review.
func (a *Agent) MaybeStartReviews(ctx context.Context, sess *sessions.Session, lastReq provider.Request, res TurnResult, notify func(string), card func(Notice)) {
	if sess == nil || noReviews(sess.Kind) || NoReview(ctx) {
		return
	}
	cfg := a.config()
	memEvery, skillEvery := cfg.Memory.ReviewIntervalTurns, cfg.Skills.ReviewIntervalToolRounds
	memOn := memEvery > 0 && hasSchema(lastReq.Tools, "memory")
	skillOn := skillEvery > 0 && hasSchema(lastReq.Tools, "skill_manage")
	if !memOn && !skillOn {
		return
	}
	// Read this before c.mu, because the provider check takes the locks of the chain.
	down := a.reviewProviderDown(sess)
	c := &a.Reviews
	c.mu.Lock()
	hydrated := c.state(sess.ID).hydrated
	c.mu.Unlock()
	prior := 0
	if !hydrated && memOn {
		// A new process starts the count from the stored user turns, and keeps the
		// 1-in-N cadence (Hermes). The turn that just ended is not a prior turn. The row of
		// LimitNote is not in n.
		if n, err := a.userTurns(ctx, sess.ID); err == nil && n > 0 {
			if !res.limitNote {
				n--
			}
			prior = n % memEvery
		} else if err != nil {
			a.logger().Warn("agent: cannot count the user turns", "session", sess.ID, "err", err.Error())
		}
	}

	c.mu.Lock()
	st := c.state(sess.ID)
	if !st.hydrated {
		st.hydrated = true
		st.userTurns = prior
	}
	if memOn {
		if !res.limitTurn {
			st.userTurns++
		}
		if res.usedMemory {
			st.userTurns = 0
		}
	}
	if skillOn {
		st.toolRounds += res.ToolRounds
		if res.usedSkills {
			st.toolRounds = 0
		}
	}
	mem := memOn && st.userTurns >= memEvery
	skill := skillOn && st.toolRounds >= skillEvery
	// A due review waits for a turn with a final answer.
	// A due review also waits while each provider entry is down. The counters stay, so the
	// review starts after a later turn when the provider works again.
	if res.Final == "" || !mem && !skill || down {
		c.mu.Unlock()
		return
	}
	if mem {
		st.userTurns = 0
	}
	if skill {
		st.toolRounds = 0
	}
	env := st.env
	c.mu.Unlock()

	a.startReview(ctx, ReviewRequest{Session: sess, System: lastReq.System, Tools: lastReq.Tools,
		Memory: mem, Skills: skill, Notify: notify, Card: card, ParentEnv: env})
}

// ReviewOnCompaction starts one memory and skill review of the part of the view that a
// compaction replaces: view[start:end]. The outside sources of the replaced rows come in
// outside. It needs a session with review.min_user_turns or
// more user turns. It returns at once, and the review runs in the background. It is the
// Compactor.OnCompact hook. A context from WithNoReview starts no review.
func (a *Agent) ReviewOnCompaction(ctx context.Context, sess *sessions.Session, view []provider.Message, start, end int, outside []string) {
	if sess == nil || noReviews(sess.Kind) || NoReview(ctx) {
		return
	}
	// Read the shape now: the turn rebuilds its prompt after the compaction.
	r, ok := a.fullReview(ctx, sess)
	if !ok {
		return
	}
	r.View = append([]provider.Message(nil), view...)
	r.FocusRange = &[2]int{start, end}
	r.Outside = tools.HoldSources(tools.OutsideFacts{Sources: outside})
	a.goReview(ctx, func(ctx context.Context) {
		if !a.enoughTurns(ctx, sess) {
			return
		}
		a.Reviews.reset(sess.ID)
		a.startReview(ctx, r)
	})
}

// ReviewBeforeNew starts one memory and skill review of a session that /new replaces.
// It needs a session with review.min_user_turns or more user turns. It returns at once,
// and the review runs in the background. It is the gateway.Deps.BeforeNew hook. A context
// from WithNoReview starts no review.
func (a *Agent) ReviewBeforeNew(ctx context.Context, old *sessions.Session) {
	if old == nil || noReviews(old.Kind) {
		return
	}
	if NoReview(ctx) {
		// The session ends here, so its counters go.
		a.Reviews.Forget(old.ID)
		return
	}
	r, ok := a.fullReview(ctx, old)
	// The session ends here, so its counters go.
	a.Reviews.Forget(old.ID)
	if !ok {
		return
	}
	a.goReview(ctx, func(ctx context.Context) {
		if !a.enoughTurns(ctx, old) {
			return
		}
		a.startReview(ctx, r)
	})
}

// fullReview returns a memory and skill review request of the session with the request
// shape of its last turn. ok is false when the registry has neither the memory tool nor
// skill_manage.
func (a *Agent) fullReview(ctx context.Context, sess *sessions.Session) (r ReviewRequest, ok bool) {
	mem, skill := a.hasTool("memory"), a.hasTool("skill_manage")
	if !mem && !skill {
		return r, false
	}
	st := a.Reviews.shape(sess.ID)
	mode := st.mode
	if !st.haveShape && a.Prompts != nil {
		mode = a.Prompts.storedMode(sess.ID)
	}
	if mode == security.ModeReadOnly {
		return r, false
	}
	r = ReviewRequest{Session: sess, Memory: mem, Skills: skill, Notify: st.notify, Card: st.card}
	r.System, r.Tools, r.ParentEnv = a.reviewShape(ctx, sess)
	return r, true
}

// reviewShape returns the system prompt, the tool schemas, and the tool context of the last turn
// of the session. With no turn in this process, it uses the frozen prompt and the tools of the channel.
func (a *Agent) reviewShape(ctx context.Context, sess *sessions.Session) (system string, schemas []provider.ToolSchema, env *tools.Env) {
	st := a.Reviews.shape(sess.ID)
	system, schemas, env = st.system, st.schemas, st.env
	if st.haveShape {
		return system, schemas, env
	}
	// No turn of this session ran in this process: use the frozen prompt and the
	// tools of the channel. A member session keeps its member prompt and tools.
	var mode string
	member := false
	if a.Prompts != nil {
		mode, member = a.Prompts.storedMode(sess.ID), a.Prompts.storedMember(sess.ID)
		system, _ = a.Prompts.Get(ctx, sess, a.promptKey(ctx, sess, member, mode), sess.Source)
	}
	if a.Tools != nil {
		cfg := a.config()
		sets := tools.Resolve(cfg.Toolsets[sess.Source], nil, nil)
		if member {
			sets = tools.MemberToolsets(cfg.Toolsets[sess.Source], cfg.Toolsets["member"])
		}
		_, schemas = a.Tools.Visible(sets, nil)
	}
	return system, schemas, env
}

// reviewProviderDown reports whether each provider entry of the session failed recently.
func (a *Agent) reviewProviderDown(sess *sessions.Session) bool {
	c, ok := a.ProviderFor(sess).(*provider.Chain)
	return ok && c.Down()
}

// reviewRounds returns the tool round limit of a review run (review.max_rounds).
func (a *Agent) reviewRounds() int {
	if n := a.config().Review.MaxRounds; n > 0 {
		return n
	}
	return reviewMaxTurns
}

// reviewConcurrency returns the number of reviews that run at the same time
// (review.max_concurrent).
func (a *Agent) reviewConcurrency() int {
	if n := a.config().Review.MaxConcurrent; n > 0 {
		return n
	}
	return maxConcurrentReviews
}

// reviewMinTurns returns the user turns that a review at compaction or at /new needs
// (review.min_user_turns).
func (a *Agent) reviewMinTurns() int {
	if n := a.config().Review.MinUserTurns; n > 0 {
		return n
	}
	return reviewMinUserTurns
}

// enoughTurns reports whether the session has review.min_user_turns or more user turns.
func (a *Agent) enoughTurns(ctx context.Context, sess *sessions.Session) bool {
	n, err := a.userTurns(ctx, sess.ID)
	if err != nil {
		a.logger().Warn("agent: cannot count the user turns; no review", "session", sess.ID, "err", err.Error())
		return false
	}
	return n >= a.reviewMinTurns()
}

// startReview runs the review in its own goroutine. A request without a view gets the
// current model view of the session.
func (a *Agent) startReview(ctx context.Context, r ReviewRequest) {
	a.goReview(ctx, func(ctx context.Context) {
		// Check the provider before the history read, so an outage costs no read.
		if a.reviewProviderDown(r.Session) {
			a.logger().Info("review not started: each provider entry failed recently", "session", r.Session.ID)
			return
		}
		var newest int64
		if r.FocusRange == nil && a.DB != nil {
			view, outside, n, err := a.reviewRange(ctx, r.Session.ID)
			if err != nil {
				a.logger().Warn("agent: review not started", "session", r.Session.ID, "err", err.Error())
				return
			}
			if r.View == nil {
				r.View = view
			}
			r.Outside = tools.HoldSources(tools.OutsideFacts{Sources: outside})
			newest = n
		} else if r.View == nil {
			v, err := a.View(ctx, r.Session.ID)
			if err != nil {
				a.logger().Warn("agent: review not started", "session", r.Session.ID, "err", err.Error())
				return
			}
			r.View = v
		}
		if a.reviewHook != nil {
			a.reviewHook(r)
			a.saveReadMark(ctx, r.Session.ID, newest)
			return
		}
		a.logger().Info("review start", "session", r.Session.ID, "memory", r.Memory, "skills", r.Skills, "compaction", r.FocusRange != nil)
		saved, err := a.RunReview(ctx, r)
		if err != nil {
			a.logger().Warn("review failed", "session", r.Session.ID, "err", err.Error())
			return
		}
		a.saveReadMark(ctx, r.Session.ID, newest)
		a.logger().Info("review done", "session", r.Session.ID, "saved", len(saved))
	})
}

// goReview runs f in a background goroutine that WaitReviews counts. The context of f
// keeps the values of ctx, but the end of ctx does not stop f. The end of Agent.Background
// stops f. After the end of Agent.Background, goReview does not start f. At most
// review.max_concurrent f run at the same time, and the others wait in their goroutines.
func (a *Agent) goReview(ctx context.Context, f func(context.Context)) {
	base := a.Background
	if base == nil {
		base = context.Background()
	}
	a.reviewMu.Lock()
	if base.Err() != nil {
		a.reviewMu.Unlock()
		return
	}
	a.reviewWG.Add(1)
	if a.reviewSlots == nil {
		a.reviewSlots = make(chan struct{}, a.reviewConcurrency())
	}
	slots := a.reviewSlots
	a.reviewMu.Unlock()
	rctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(base, cancel)
	go func() {
		defer a.reviewWG.Done()
		defer stop()
		defer cancel()
		// At most review.max_concurrent reviews run. The end of Agent.Background also ends
		// the wait.
		select {
		case slots <- struct{}{}:
		case <-rctx.Done():
			return
		}
		defer func() { <-slots }()
		f(rctx)
	}()
}

// WaitReviews waits until every background review returns, or until timeout. It returns
// false at the timeout. Cancel Agent.Background first, else the running reviews go on.
func (a *Agent) WaitReviews(timeout time.Duration) bool {
	// A goReview that passed its check under the lock has called reviewWG.Add before
	// this point, so the wait starts after that reviewWG.Add.
	a.reviewMu.Lock()
	//lint:ignore SA2001 The empty section orders the wait after each Add.
	a.reviewMu.Unlock()
	return waitTimeout(&a.reviewWG, timeout)
}

// userTurns returns the number of user messages of the session. Observed group messages and
// the rows with LimitNote do not count.
func (a *Agent) userTurns(ctx context.Context, sessionID string) (int, error) {
	if a.DB != nil {
		var n int
		err := a.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages
			WHERE session_id = ? AND role = 'user' AND observed = 0 AND instr(content, ?) = 0`,
			sessionID, LimitNote).Scan(&n)
		return n, err
	}
	msgs, err := a.Store.Messages(ctx, sessionID)
	n := 0
	for _, m := range msgs {
		if m.Msg.Role == provider.RoleUser && !m.Meta.Observed && !strings.Contains(m.Msg.Content, LimitNote) {
			n++
		}
	}
	return n, err
}

// hasTool reports whether the registry has the tool.
func (a *Agent) hasTool(name string) bool {
	if a.Tools == nil {
		return false
	}
	_, ok := a.Tools.Get(name)
	return ok
}

// hasSchema reports whether the schemas include the tool.
func hasSchema(schemas []provider.ToolSchema, name string) bool {
	for _, s := range schemas {
		if s.Name == name {
			return true
		}
	}
	return false
}

// reviewReadKey is the kv key prefix of the newest message id that a review of the session read.
const reviewReadKey = "review.last_read."

// reviewRange reads the stored messages of the session one time. It returns the model view, the
// union of the outside sources of the messages after the newest message that the previous review
// read (all messages for the first review), and the newest stored message id.
func (a *Agent) reviewRange(ctx context.Context, sessionID string) (view []provider.Message, outside []string, newest int64, err error) {
	msgs, err := a.Store.Messages(ctx, sessionID)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("agent: read the history: %w", err)
	}
	var after int64
	v, ok, err := a.DB.KVGet(ctx, reviewReadKey+sessionID)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("agent: read the review mark: %w", err)
	}
	if ok {
		if after, err = strconv.ParseInt(v, 10, 64); err != nil {
			a.logger().Warn("agent: the review mark is not a number; the review checks the whole session", "session", sessionID, "value", v)
			after = 0
		}
	}
	seen := map[string]bool{}
	for _, m := range msgs {
		newest = max(newest, m.ID)
		if m.ID <= after {
			continue
		}
		for _, s := range m.Meta.Outside {
			seen[s] = true
		}
	}
	for s := range seen {
		outside = append(outside, s)
	}
	sort.Strings(outside)
	stored, err := a.viewOf(ctx, sessionID, msgs, nil)
	if err != nil {
		return nil, nil, 0, err
	}
	return plain(withObserved(stored, lastAddressed(stored))), outside, newest, nil
}

// saveReadMark stores the newest message id that a finished review read. A zero id stores nothing.
func (a *Agent) saveReadMark(ctx context.Context, sessionID string, newest int64) {
	if newest == 0 || a.DB == nil {
		return
	}
	if err := a.DB.KVSet(ctx, reviewReadKey+sessionID, strconv.FormatInt(newest, 10)); err != nil {
		a.logger().Warn("agent: cannot save the review mark", "session", sessionID, "err", err.Error())
	}
}
