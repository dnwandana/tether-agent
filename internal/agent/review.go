package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/skills"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// ReviewAllowedTools are the only tools that a review run can call. The run
// sees the tool schemas of the parent, so the dispatcher enforces this list.
var ReviewAllowedTools = []string{"memory", "skill_view", "skill_manage"}

// reviewDeny is the tool result of a call to a tool outside ReviewAllowedTools.
const reviewDeny = "review runs may only use memory, skill_view, skill_manage"

// reviewMaxTurns is the default of review.max_rounds. It limits the tool rounds of a review
// run (Hermes max_iterations=16).
const reviewMaxTurns = 16

// reviewSkillCap is the tool result of a skill_manage call after the review limit. The value is
// skills.review_max_changes.
const reviewSkillCap = "A review makes at most %d skill changes. Stop, and keep the most useful changes."

// reviewMaxSkillChanges is the default of skills.review_max_changes.
const reviewMaxSkillChanges = 3

// reviewSkillLimit returns skills.review_max_changes, or reviewMaxSkillChanges for 0 or less.
func (a *Agent) reviewSkillLimit() int {
	if n := a.config().Skills.ReviewMaxChanges; n > 0 {
		return n
	}
	return reviewMaxSkillChanges
}

// ReviewRequest describes one background review.
type ReviewRequest struct {
	Session *sessions.Session
	// View is a copy of the model view of the parent session.
	View []provider.Message
	// System and Tools are the system prompt and the tool schemas of the last parent
	// request. The review sends the same bytes, so the prompt cache hits.
	System string
	Tools  []provider.ToolSchema
	// Memory and Skills select the review prompts.
	Memory, Skills bool
	// FocusRange is View[start:end], the part that a compaction removes. It can be nil.
	FocusRange *[2]int
	// Outside holds the outside sources of the range that the review checks, with no terminal
	// source. The review turn starts with them, so a memory write of the review waits for the
	// owner.
	Outside []string
	// Notify receives the text of the change line after the review, when Card is nil. It can
	// be nil.
	Notify func(text string)
	// Card receives the change line of the review, and one held card for each memory write
	// that waits for the owner. It can be nil.
	Card func(Notice)
	// ParentEnv gives the work dir, the data dir, and the logger of the parent. It can be nil.
	ParentEnv *tools.Env
}

// ErrReviewProviderDown is the error of RunReview when each provider entry of the session
// failed in its wait time. The review starts no session and makes no call.
var ErrReviewProviderDown = errors.New("agent: no review now, because each provider entry failed recently")

// maxConcurrentReviews is the default of review.max_concurrent: the number of background
// reviews that run at the same time.
// Each review sends the full parent view to the provider. The other reviews wait.
const maxConcurrentReviews = 2

// RunReview runs one review: a fork of the parent conversation that can only save memory
// and skills. The parent session never changes. It returns the notices of the saved
// changes, for the log, and sends one change line of them to r.Card (or its text to
// r.Notify).
func (a *Agent) RunReview(ctx context.Context, r ReviewRequest) (saved []string, err error) {
	if r.Session == nil {
		return nil, errors.New("agent: the review has no session")
	}
	if r.Session.Kind == KindReview {
		return nil, errors.New("agent: no reviews inside review runs")
	}
	if !r.Memory && !r.Skills {
		return nil, errors.New("agent: the review has nothing to do; set Memory or Skills")
	}
	// A review with no working provider entry fails, so it does not make a review session.
	if a.reviewProviderDown(r.Session) {
		return nil, ErrReviewProviderDown
	}
	sess, err := a.forkSession(ctx, r.Session, KindReview, "review", r.Session.ModelOverride)
	if err != nil {
		return nil, err
	}
	allow := map[string]bool{}
	if a.Tools != nil {
		for _, name := range ReviewAllowedTools {
			if _, ok := a.Tools.Get(name); ok {
				allow[name] = true
			}
		}
	}
	var (
		mu     sync.Mutex
		seen   = map[string]bool{}
		copies []skills.Copy
		held   []heldCall
	)
	onResult := func(c provider.ToolCall, res tools.Result) {
		n := reviewNotice(c, res)
		mu.Lock()
		defer mu.Unlock()
		if n != "" && !seen[n] {
			seen[n] = true
			saved = append(saved, n)
		}
		if c.Name == "skill_manage" && !res.IsError {
			var args struct{ Action, Name string }
			if json.Unmarshal([]byte(c.Args), &args) == nil {
				copies = append(copies, skills.Copy{Name: strings.TrimSpace(args.Name), Action: args.Action})
			}
		}
		if h, ok := heldOf(c, res); ok {
			held = append(held, h)
		}
	}
	limits := delegationLimits(a.config())
	cctx, cancel := context.WithTimeout(ctx, time.Duration(limits.ChildTimeoutS)*time.Second)
	defer cancel()
	env := childEnv(r.ParentEnv, sess, tools.TodoLimits{MaxItems: a.config().Todo.MaxItems, MaxChars: a.config().Todo.MaxItemChars})
	defer releaseApprovals(env)
	// The defer also sends the change line when the review fails or times out.
	defer func() {
		mu.Lock()
		defer mu.Unlock()
		refs := tools.Edits(env)
		n := 0
		for _, ref := range refs {
			if ref.Kind != "skill" {
				continue
			}
			// The n-th skill ref belongs to the n-th kept skill call.
			if n < len(copies) {
				copies[n].ID = ref.ID
			}
			n++
		}
		// The line goes out also when the review ends with a canceled context, so its reads
		// of the history must not stop.
		a.sendCard(context.WithoutCancel(ctx), r.Session.Key, callerReview, refs, copies, held, tools.Outside(env), r.Card, r.Notify)
	}()
	_, err = a.RunTurn(cctx, Turn{
		Session:  sess,
		UserText: reviewPrompt(r.Memory, r.Skills, r.FocusRange),
		Env:      env,
		System:   r.System,
		Outside:  r.Outside,
		MaxTurns: a.reviewRounds(),
		review: &reviewOpts{
			history:    append([]provider.Message(nil), r.View...),
			schemas:    r.Tools,
			allow:      allow,
			deny:       reviewDeny,
			onResult:   onResult,
			skillLimit: a.reviewSkillLimit(),
		},
	})
	if err != nil {
		return saved, fmt.Errorf("agent: review of %s: %w", r.Session.ID, err)
	}
	return saved, nil
}

// reviewPrompt returns the last user message of a review run.
func reviewPrompt(mem, skills bool, focus *[2]int) string {
	var p string
	switch {
	case mem && skills:
		p = CombinedReviewPrompt
	case mem:
		p = MemoryReviewPrompt
	default:
		p = SkillReviewPrompt
	}
	if focus != nil && focus[1] > focus[0] {
		p += fmt.Sprintf(CompactionFocusNote, focus[0]+1, focus[1])
	}
	return p + reviewProvenanceNote + reviewToolNote
}

// tools returns the tools of a review run, or the inputs when o is nil.
func (o *reviewOpts) tools(visible map[string]bool, schemas []provider.ToolSchema, deny string) (map[string]bool, []provider.ToolSchema, string) {
	if o == nil {
		return visible, schemas, deny
	}
	return o.allow, o.schemas, o.deny
}

// gate returns ctx with the cap on skill_manage calls, or ctx when o is nil or has no limit.
func (o *reviewOpts) gate(ctx context.Context) context.Context {
	if o == nil || o.skillLimit <= 0 {
		return ctx
	}
	return withCallGate(ctx, func(c provider.ToolCall) string {
		if c.Name == "skill_manage" && int(o.skillCalls.Add(1)) > o.skillLimit {
			return fmt.Sprintf(reviewSkillCap, o.skillLimit)
		}
		return ""
	})
}

// observe gives each call and its result to onResult. It does nothing when o is nil.
func (o *reviewOpts) observe(calls []provider.ToolCall, results []tools.Result) {
	if o == nil || o.onResult == nil {
		return
	}
	for i, c := range calls {
		o.onResult(c, results[i])
	}
}
