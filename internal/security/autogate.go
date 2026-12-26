package security

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"
)

// autoLatchedReason is the reason of a check case after the owner denied the card of the limit.
const autoLatchedReason = "the owner denied an earlier blocked command, so each command of this kind waits for a new message of the owner"

// autoLimitReason is the reason for a subagent when the root session is at the limit of blocks.
const autoLimitReason = "auto mode blocked too many commands of this task"

// autoScriptFolder is the folder text of the check input for a script, which has no folder in
// its request.
const autoScriptFolder = "The script runs in a new scratch folder. The folder holds only the script and its " +
	"tether_tools module, and it goes away after the run."

// autoBlockText is the block text of auto mode for the model.
const autoBlockText = "BLOCKED by auto mode: %s. The owner did not see this command. Go on with the other steps of the task."

// autoReason returns the reason of a check as one clean line, redacted, with at most 300 runes
// and with no final period.
func (g *Gate) autoReason(reason string) string {
	reason = strings.TrimSpace(cleanReason(g.Redactor, reason))
	reason = strings.TrimSpace(strings.TrimSuffix(reason, "."))
	if reason == "" {
		return "the check gave no reason"
	}
	return reason
}

// autoRefuse writes the block row with its reason and returns the block error. It changes no state.
func (g *Gate) autoRefuse(ctx context.Context, req ApprovalRequest, source, reason string) error {
	g.recordReason(ctx, req, DecisionBlocked, source, "", reason)
	return endBlock(req, autoBlockText, reason)
}

// autoBlock handles one block of the check: it adds the blocked action to the state of the root
// session, writes the row, and returns the block error. seen is the newest owner message that
// the check knew. A block for an older message blocks its command and changes no state.
func (g *Gate) autoBlock(ctx context.Context, req ApprovalRequest, p Prompter, seen int64, source, reason string) error {
	root := autoRoot(req)
	if !childRequest(req) && g.auto.ownerSeen(root) <= seen && g.auto.atLimit(root) {
		return g.autoCard(ctx, req, p, seen, reason)
	}
	preview := g.logPreview(req)
	g.auto.addBlock(root, seen, sha256Hex(req.Command), preview, reason)
	g.autoNotice(ctx, p, seen, source, AutoBlock{Req: req, Reason: reason, Preview: preview})
	return g.autoRefuse(ctx, req, source, reason)
}

// autoNoticeTimeout is the time limit of one block notice.
const autoNoticeTimeout = 30 * time.Second

// autoNoticeRun starts one block notice. A test sets it to a direct call.
var autoNoticeRun = func(f func()) { go f() }

// autoNotice shows one block to the owner through p, when p can show it and the state of the
// root session permits one more notice. It does not wait for the send.
func (g *Gate) autoNotice(ctx context.Context, p Prompter, seen int64, source string, n AutoBlock) {
	noticer, ok := p.(BlockNoticer)
	if !ok {
		return
	}
	send, last := g.auto.notice(autoRoot(n.Req), seen, source == sourceAutoNoAnswer)
	if !send {
		return
	}
	n.Last = last
	autoNoticeRun(func() {
		nctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoNoticeTimeout)
		defer cancel()
		noticer.NoticeBlock(nctx, n)
	})
}

// autoCard asks the owner about a command that the check blocked at the limit. The card has the
// answers Once and Deny. A Deny, or no answer, stops each later check case of the root session
// until a new owner message. seen is the newest owner message that the check knew. An answer to
// a card of an older message changes no state.
func (g *Gate) autoCard(ctx context.Context, req ApprovalRequest, p Prompter, seen int64, reason string) error {
	req.Description = "auto mode blocked this command: " + reason
	req.NoSession, req.NoAlways = true, true
	err := g.ask(ctx, req, p, nil)
	if err == nil {
		g.auto.allowed(autoRoot(req), seen)
		return nil
	}
	if ctx.Err() == nil {
		g.auto.deny(autoRoot(req), seen)
	}
	return err
}

// autoStopped writes the row of a stopped check case and returns the block error. It changes
// no state and sends no notice.
func (g *Gate) autoStopped(ctx context.Context, req ApprovalRequest) error {
	g.record(ctx, req, DecisionDenied, sourceStopped, "")
	return blocked("BLOCKED: the approval request for %s stopped (%v). Do NOT retry.", req.Description, ctx.Err())
}

// autoRecheckKey marks a context of the second pass of the gate after a mode change.
type autoRecheckKey struct{}

// autoCheck decides one check case of an auto chat with the check model. pats holds the rules
// of the check case. Nil means that the command runs.
func (g *Gate) autoCheck(ctx context.Context, req ApprovalRequest, p Prompter, pats []Pattern) error {
	orig := req
	if req.PatternID == "" && len(pats) > 0 {
		req.PatternID = pats[0].ID
		req.Description = pats[0].Description
	}
	root := autoRoot(req)
	var (
		words   []string
		wordErr error
	)
	// The id can go down when a session loses its steers. The state then keeps its higher id,
	// and so does this check, so that its block still counts. A failed read gives no id.
	seen := g.auto.ownerSeen(root)
	if g.OwnerWords != nil {
		var newest int64
		words, newest, wordErr = g.OwnerWords(ctx, root)
		if wordErr != nil {
			if ctx.Err() != nil {
				return g.autoStopped(ctx, req)
			}
			g.logf("auto check: cannot read the owner words, so the command gets a block",
				"pattern", req.PatternID, "err", wordErr)
		} else {
			seen = max(seen, newest)
			g.auto.owner(root, seen)
		}
	}
	if reason, ok := g.auto.repeat(root, sha256Hex(req.Command)); ok {
		return g.autoRefuse(ctx, req, sourceAutoBlock, reason)
	}
	if g.auto.latched(root) {
		return g.autoRefuse(ctx, req, sourceAutoBlock, autoLatchedReason)
	}
	if childRequest(req) && g.auto.atLimit(root) {
		return g.autoRefuse(ctx, req, sourceAutoBlock, autoLimitReason)
	}
	if wordErr != nil {
		return g.autoBlock(ctx, req, p, seen, sourceAutoNoAnswer, "the check gave no answer (provider error)")
	}
	if utf8.RuneCountInString(req.Command) > g.scriptMax() {
		return g.autoBlock(ctx, req, p, seen, sourceAutoBlock, "too long for the check")
	}
	prev := g.auto.previews(root)
	folder := req.Workdir
	if req.Tool == "execute_code" {
		folder = autoScriptFolder
	}
	ownerWords := make([]string, len(words))
	for i, w := range words {
		ownerWords[i] = g.Redactor.Redact(w)
	}
	rules := make([]string, len(pats))
	for i, pat := range pats {
		rules[i] = pat.Description
	}
	in := AutoInput{
		RootSessionID: root,
		OwnerWords:    ownerWords,
		Blocked:       prev,
		ChildGoal:     g.Redactor.Redact(req.ChildGoal),
		Workdir:       folder,
		Tool:          req.Tool,
		Command:       g.Redactor.RedactExact(req.Command),
		Rules:         rules,
		Outside:       req.OutsideFrom,
	}
	allow, reason, ok, cause := false, "", false, "provider error"
	if g.AutoCheck != nil {
		w, _ := ctx.Value(promptWaitKey{}).(PromptWait)
		if w.Start != nil {
			w.Start()
		}
		allow, reason, ok, cause = g.AutoCheck.Check(ctx, in)
		if w.End != nil {
			// PromptAllowed for each result: a block of the check is not a denial of the owner.
			w.End(PromptAllowed)
		}
	}
	if ctx.Err() != nil {
		return g.autoStopped(ctx, req)
	}
	if !ok {
		g.logf("auto check: the check gave no answer, so the command gets a block",
			"pattern", req.PatternID, "cause", cause)
		return g.autoBlock(ctx, req, p, seen, sourceAutoNoAnswer, "the check gave no answer ("+cause+")")
	}
	reason = g.autoReason(reason)
	if !allow {
		return g.autoBlock(ctx, req, p, seen, sourceAutoBlock, reason)
	}
	g.auto.allowed(root, seen)
	mode := g.ModeOf(ctx, req.Scope)
	if mode == ModeReadOnly {
		g.record(ctx, req, DecisionBlocked, sourceModeReadOnly, "")
		return blocked("BLOCKED: The mode of this topic changed to read-only while the check ran.")
	}
	if mode != ModeAuto {
		if _, ok := ctx.Value(autoRecheckKey{}).(bool); !ok {
			rctx := context.WithValue(ctx, autoRecheckKey{}, true)
			if req.PatternID == ScriptPatternID {
				return g.CheckScript(rctx, orig, p)
			}
			return g.Check(rctx, orig, p)
		}
	}
	g.recordReason(ctx, req, DecisionAllowed, sourceAutoCheck, "", reason)
	return nil
}
