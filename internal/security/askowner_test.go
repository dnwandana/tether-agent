package security

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// askReq returns the request that the ask tests share.
func askReq() ApprovalRequest {
	req := logReq("rm -rf build/")
	req.PatternID = "recursive_delete"
	req.Description = "recursive delete"
	return req
}

func TestAskParity(t *testing.T) {
	denyText := "BLOCKED by user: recursive delete. " + noConsent + " " + blockSentence
	for _, c := range []struct {
		name                     string
		prep                     func(g *Gate)
		req                      func(r ApprovalRequest) ApprovalRequest
		ctx                      func() (context.Context, context.CancelFunc)
		p                        func(cancel context.CancelFunc, g *Gate) Prompter
		err                      string
		decision, source, answer string
	}{
		{name: "nil prompter",
			p: func(context.CancelFunc, *Gate) Prompter { return nil },
			err: "BLOCKED: Command flagged as dangerous (recursive delete), and no user is present to approve it. " +
				"Find an alternative approach that avoids this command.",
			decision: DecisionBlocked, source: "no-prompter"},
		{name: "no prompt in a script",
			ctx: func() (context.Context, context.CancelFunc) {
				return context.WithCancel(WithNoPrompt(context.Background(), "no prompt in a script"))
			},
			p:   func(context.CancelFunc, *Gate) Prompter { return &countingPrompter{answer: ScopeOnce} },
			err: "no prompt in a script", decision: DecisionDenied, source: "script-denied"},
		{name: "once", p: func(context.CancelFunc, *Gate) Prompter { return &countingPrompter{answer: ScopeOnce} },
			decision: DecisionAllowed, source: "owner", answer: "once"},
		{name: "session", p: func(context.CancelFunc, *Gate) Prompter { return &countingPrompter{answer: ScopeSession} },
			decision: DecisionAllowed, source: "owner", answer: "session"},
		{name: "always with no bind", p: func(context.CancelFunc, *Gate) Prompter { return &countingPrompter{answer: ScopeAlways} },
			decision: DecisionAllowed, source: "owner", answer: "session"},
		{name: "always with no session",
			req:      func(r ApprovalRequest) ApprovalRequest { r.NoSession = true; return r },
			p:        func(context.CancelFunc, *Gate) Prompter { return &countingPrompter{answer: ScopeAlways} },
			decision: DecisionAllowed, source: "owner", answer: "once"},
		{name: "redacted", p: func(context.CancelFunc, *Gate) Prompter { return &countingPrompter{answer: ScopeRedacted} },
			err: denyText, decision: DecisionDenied, source: "owner"},
		{name: "deny", p: func(context.CancelFunc, *Gate) Prompter { return &countingPrompter{answer: ScopeDeny} },
			err: denyText, decision: DecisionDenied, source: "owner"},
		{name: "timeout",
			prep: func(g *Gate) { g.Timeout = 20 * time.Millisecond },
			p:    func(context.CancelFunc, *Gate) Prompter { return neverAnswers{} },
			err: "BLOCKED: approval denied (timeout): recursive delete. The user did not answer in time. " +
				noConsent + " Silence is not consent.",
			decision: DecisionDenied, source: "timeout"},
		{name: "stop",
			p:        func(cancel context.CancelFunc, _ *Gate) Prompter { return logCancelPrompter{cancel: cancel} },
			err:      "BLOCKED: the approval request for recursive delete stopped (context canceled). Do NOT retry.",
			decision: DecisionDenied, source: "stopped"},
		{name: "prompt error",
			p:        func(context.CancelFunc, *Gate) Prompter { return &countingPrompter{err: errors.New("send failed")} },
			err:      "BLOCKED: Failed to send the approval request to the user (send failed). Do NOT retry.",
			decision: DecisionDenied, source: "prompt-error"},
		{name: "read-only after the wait",
			p:        func(_ context.CancelFunc, g *Gate) Prompter { return logModeFlipper{g: g} },
			err:      "BLOCKED: The mode of this topic changed to read-only while the approval waited.",
			decision: DecisionBlocked, source: "mode-read-only"},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newGate(t, "manual", "deny")
			if c.prep != nil {
				c.prep(g)
			}
			req := askReq()
			if c.req != nil {
				req = c.req(req)
			}
			cctx, cancel := context.WithCancel(context.Background())
			if c.ctx != nil {
				cctx, cancel = c.ctx()
			}
			defer cancel()
			err := g.ask(cctx, req, c.p(cancel, g), nil)
			switch {
			case c.err == "" && err != nil:
				t.Fatalf("error = %v, want nil", err)
			case c.err != "" && (err == nil || err.Error() != c.err):
				t.Fatalf("error = %v, want %q", err, c.err)
			}
			rows := newestLog(t, g)
			if len(rows) == 0 {
				t.Fatal("no log row")
			}
			if r := rows[0]; r.Decision != c.decision || r.Source != c.source || r.Answer != c.answer {
				t.Fatalf("row = %s/%s/%q, want %s/%s/%q", r.Decision, r.Source, r.Answer,
					c.decision, c.source, c.answer)
			}
		})
	}
}

// childText returns the block text of a child for the rule description desc.
func childText(desc string) string {
	return "BLOCKED: a subagent cannot ask the owner (" + desc + "). Do not try this step again. " +
		"Put the step and its reason in your final report. The parent agent can run it."
}

func TestAskOwnerChildInAutoChat(t *testing.T) {
	child := func(scope string) ApprovalRequest {
		r := askReq()
		r.Kind, r.Scope, r.SessionID, r.RootSessionID = "subagent", scope, "c1", "s"
		return r
	}
	for _, c := range []struct {
		name     string
		mode     string // approvals.mode
		chatMode string // the stored mode of the scope
		req      func(r ApprovalRequest) ApprovalRequest
		wantCard bool
	}{
		{name: "child in an auto chat", mode: "manual", chatMode: ModeAuto},
		{name: "child in a guarded chat", mode: "manual", chatMode: ModeGuarded, wantCard: true},
		{name: "approvals.mode off", mode: "off", chatMode: ModeAuto, wantCard: true},
		{name: "member child", mode: "manual", chatMode: ModeAuto, wantCard: true,
			req: func(r ApprovalRequest) ApprovalRequest { r.Member = true; return r }},
		{name: "chat session", mode: "manual", chatMode: ModeAuto, wantCard: true,
			req: func(r ApprovalRequest) ApprovalRequest { r.Kind = "chat"; return r }},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newGate(t, c.mode, "deny")
			g.ChatMode = "guarded"
			if err := g.SetMode(ctx, autoScope, c.chatMode); err != nil {
				t.Fatal(err)
			}
			req := child(autoScope)
			if c.req != nil {
				req = c.req(req)
			}
			p := &countingPrompter{answer: ScopeOnce}
			out := g.askOwner(ctx, req, p, askPolicy{maxScope: ScopeOnce})
			if c.wantCard {
				if out.reason != askAllowed || p.n != 1 {
					t.Fatalf("outcome = %+v, prompts = %d", out, p.n)
				}
				return
			}
			if out.reason != askChild || out.scope != ScopeDeny || p.n != 0 {
				t.Fatalf("outcome = %+v, prompts = %d", out, p.n)
			}
			rows, err := g.ListLog(ctx, autoScope, false, 1)
			if err != nil || len(rows) != 1 || rows[0].Decision != DecisionBlocked || rows[0].Source != "child" {
				t.Fatal(err, rows)
			}
		})
	}
	// The default auto of a single-owner scope counts too: the mode is read at that moment.
	g := newGate(t, "manual", "deny")
	g.ChatMode = "auto"
	p := &countingPrompter{answer: ScopeOnce}
	if out := g.askOwner(ctx, child("cli"), p, askPolicy{maxScope: ScopeOnce}); out.reason != askChild || p.n != 0 {
		t.Fatalf("outcome = %+v, prompts = %d", out, p.n)
	}
	// A pre-check still decides first.
	out := g.askOwner(ctx, child("cli"), p, askPolicy{maxScope: ScopeSession, preCheck: func() (Scope, bool) { return ScopeSession, true }})
	if out.reason != askPreCheck || p.n != 0 {
		t.Fatalf("outcome = %+v", out)
	}
}

func TestAskOwnerTable(t *testing.T) {
	findings := []Finding{{}}
	for _, c := range []struct {
		name       string
		answer     Scope
		maxScope   Scope
		redacted   bool
		findings   bool
		wantScope  Scope
		wantReason askReason
	}{
		{"once", ScopeOnce, ScopeOnce, false, false, ScopeOnce, askAllowed},
		{"session cut to once", ScopeSession, ScopeOnce, false, false, ScopeOnce, askAllowed},
		{"always cut to once", ScopeAlways, ScopeOnce, false, false, ScopeOnce, askAllowed},
		{"session", ScopeSession, ScopeSession, false, false, ScopeSession, askAllowed},
		{"always cut to session", ScopeAlways, ScopeSession, false, false, ScopeSession, askAllowed},
		{"always with no save", ScopeAlways, ScopeAlways, false, false, ScopeSession, askAllowed},
		{"deny", ScopeDeny, ScopeAlways, false, false, ScopeDeny, askOwnerDeny},
		{"redacted not allowed", ScopeRedacted, ScopeAlways, false, true, ScopeDeny, askOwnerDeny},
		{"redacted with no findings", ScopeRedacted, ScopeAlways, true, false, ScopeDeny, askOwnerDeny},
		{"redacted with findings", ScopeRedacted, ScopeAlways, true, true, ScopeRedacted, askAllowed},
		{"timeout", ScopeTimeout, ScopeAlways, false, false, ScopeDeny, askTimeout},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newGate(t, "manual", "deny")
			req := askReq()
			if c.findings {
				req.Findings = findings
			}
			p := &countingPrompter{answer: c.answer}
			out := g.askOwner(context.Background(), req, p, askPolicy{maxScope: c.maxScope, redacted: c.redacted})
			if out.scope != c.wantScope || out.reason != c.wantReason {
				t.Fatalf("outcome = (%q, %d), want (%q, %d)", out.scope, out.reason, c.wantScope, c.wantReason)
			}
		})
	}
	t.Run("always saves", func(t *testing.T) {
		g := newGate(t, "manual", "deny")
		saved := 0
		out := g.askOwner(context.Background(), askReq(), &countingPrompter{answer: ScopeAlways},
			askPolicy{maxScope: ScopeAlways, saveAlways: func() error { saved++; return nil }})
		if out.scope != ScopeAlways || saved != 1 {
			t.Fatalf("scope = %q, saved = %d", out.scope, saved)
		}
	})
	t.Run("always save error", func(t *testing.T) {
		g := newGate(t, "manual", "deny")
		out := g.askOwner(context.Background(), askReq(), &countingPrompter{answer: ScopeAlways},
			askPolicy{maxScope: ScopeAlways, saveAlways: func() error { return errors.New("disk") }})
		if out.scope != ScopeSession || out.reason != askAllowed {
			t.Fatalf("outcome = %+v", out)
		}
	})
	t.Run("pre check", func(t *testing.T) {
		g := newGate(t, "manual", "deny")
		p := &countingPrompter{answer: ScopeOnce}
		out := g.askOwner(context.Background(), askReq(), p,
			askPolicy{maxScope: ScopeAlways, preCheck: func() (Scope, bool) { return ScopeSession, true }})
		if out.reason != askPreCheck || out.scope != ScopeSession || p.n != 0 {
			t.Fatalf("outcome = %+v, prompts = %d", out, p.n)
		}
	})
}

func TestChildMCPAndPinCards(t *testing.T) {
	g := newGate(t, "manual", "deny")
	g.ChatMode = "guarded"
	if err := g.SetMode(ctx, autoScope, ModeAuto); err != nil {
		t.Fatal(err)
	}
	p := &countingPrompter{answer: ScopeOnce}
	row := func() LogRow {
		t.Helper()
		rows, err := g.ListLog(ctx, autoScope, false, 1)
		if err != nil || len(rows) != 1 {
			t.Fatal(err, rows)
		}
		return rows[0]
	}
	// The MCP send card.
	send := ApprovalRequest{SessionID: "c1", RootSessionID: "s", Kind: "subagent", Scope: autoScope,
		Tool: "mcp:gh.create_issue", PatternID: "mcp_write", Description: "an MCP write call"}
	redacted, err := g.mcpAsk(ctx, send, mcpCall("gh", "create_issue", "write"), p, nil)
	if reason := blockedReason(t, err); reason != childText("an MCP write call") || redacted != nil || p.n != 0 {
		t.Fatal(reason, p.n)
	}
	if r := row(); r.Decision != DecisionBlocked || r.Source != "child" {
		t.Fatalf("%+v", r)
	}
	// The pin card.
	pin := pinReq()
	pin.Kind, pin.Scope, pin.SessionID, pin.RootSessionID = "subagent", autoScope, "c1", "s"
	ok, err := g.AskPin(ctx, pin, p)
	if ok || !errors.Is(err, ErrChildCannotAsk) || p.n != 0 {
		t.Fatal(ok, err, p.n)
	}
	if r := row(); r.Decision != DecisionBlocked || r.Source != "child" || r.Tool != "exec_secret_pin" {
		t.Fatalf("%+v", r)
	}
	// A child in a guarded chat still gets the two cards.
	if err := g.SetMode(ctx, autoScope, ModeGuarded); err != nil {
		t.Fatal(err)
	}
	if _, err := g.mcpAsk(ctx, send, mcpCall("gh", "create_issue", "write"), p, nil); err != nil || p.n != 1 {
		t.Fatal(err, p.n)
	}
	if ok, err := g.AskPin(ctx, pin, p); !ok || err != nil || p.n != 2 {
		t.Fatal(ok, err, p.n)
	}
}

// adapterCase is one prompter setup of the adapter parity tests.
type adapterCase struct {
	name string
	prep func(g *Gate)
	req  func(r ApprovalRequest) ApprovalRequest
	ctx  func() (context.Context, context.CancelFunc)
	p    func(cancel context.CancelFunc, g *Gate) Prompter
}

func answerP(s Scope) func(context.CancelFunc, *Gate) Prompter {
	return func(context.CancelFunc, *Gate) Prompter { return &countingPrompter{answer: s} }
}

func nilP(context.CancelFunc, *Gate) Prompter { return nil }

func stopP(cancel context.CancelFunc, _ *Gate) Prompter { return logCancelPrompter{cancel: cancel} }

func flipP(_ context.CancelFunc, g *Gate) Prompter { return logModeFlipper{g: g} }

func errP(context.CancelFunc, *Gate) Prompter {
	return &countingPrompter{err: errors.New("send failed")}
}

func hangP(context.CancelFunc, *Gate) Prompter { return neverAnswers{} }

func shortTimeout(g *Gate) { g.Timeout = 20 * time.Millisecond }

func noPromptCtx() (context.Context, context.CancelFunc) {
	return context.WithCancel(WithNoPrompt(context.Background(), "t"))
}

func memberReq(r ApprovalRequest) ApprovalRequest { r.Member = true; return r }

func withFindings(r ApprovalRequest) ApprovalRequest { r.Findings = []Finding{{}}; return r }

// runAdapter sets up the gate and the context of c, then calls f.
func runAdapter(t *testing.T, c adapterCase, f func(ctx context.Context, g *Gate, req ApprovalRequest, p Prompter)) *Gate {
	t.Helper()
	g := newGate(t, "manual", "deny")
	if c.prep != nil {
		c.prep(g)
	}
	req := askReq()
	if c.req != nil {
		req = c.req(req)
	}
	cctx, cancel := context.WithCancel(context.Background())
	if c.ctx != nil {
		cctx, cancel = c.ctx()
	}
	defer cancel()
	f(cctx, g, req, c.p(cancel, g))
	return g
}

func wantRow(t *testing.T, g *Gate, decision, source, answer string) {
	t.Helper()
	rows := newestLog(t, g)
	if len(rows) == 0 {
		t.Fatal("no log row")
	}
	if r := rows[0]; r.Decision != decision || r.Source != source || r.Answer != answer {
		t.Fatalf("row = %s/%s/%q, want %s/%s/%q", r.Decision, r.Source, r.Answer, decision, source, answer)
	}
}

func TestMCPAskParity(t *testing.T) {
	desc := "recursive delete"
	denyText := "BLOCKED by user: " + desc + ". " + noConsent + " " + blockSentence
	redacted := json.RawMessage(`{"redacted":true}`)
	for _, c := range []struct {
		adapterCase
		err                      string
		redacted                 bool
		always                   bool
		decision, source, answer string
	}{
		{adapterCase: adapterCase{name: "nil prompter", p: nilP},
			err: "BLOCKED: MCP call flagged for approval (" + desc + "), and no user is present to approve it. " +
				"Find an alternative approach that avoids this call.",
			decision: DecisionBlocked, source: "no-prompter"},
		{adapterCase: adapterCase{name: "once", p: answerP(ScopeOnce)},
			decision: DecisionAllowed, source: "owner", answer: "once"},
		{adapterCase: adapterCase{name: "session", p: answerP(ScopeSession)},
			decision: DecisionAllowed, source: "owner", answer: "session"},
		{adapterCase: adapterCase{name: "always", p: answerP(ScopeAlways)}, always: true,
			decision: DecisionAllowed, source: "owner", answer: "always"},
		{adapterCase: adapterCase{name: "redacted with findings", req: withFindings, p: answerP(ScopeRedacted)},
			redacted: true, decision: DecisionAllowed, source: "owner", answer: "redacted"},
		{adapterCase: adapterCase{name: "redacted with no findings", p: answerP(ScopeRedacted)},
			err: denyText, decision: DecisionDenied, source: "owner"},
		{adapterCase: adapterCase{name: "redacted read-only after the wait", p: func(_ context.CancelFunc, g *Gate) Prompter {
			return &mcpPrompter{fn: func(c context.Context, req ApprovalRequest) (Scope, error) {
				return ScopeRedacted, g.SetMode(c, req.Scope, ModeReadOnly)
			}}
		}},
			err:      "BLOCKED: The mode of this topic changed to read-only while the approval waited.",
			decision: DecisionBlocked, source: "mode-read-only"},
		{adapterCase: adapterCase{name: "deny", p: answerP(ScopeDeny)},
			err: denyText, decision: DecisionDenied, source: "owner"},
		{adapterCase: adapterCase{name: "timeout", prep: shortTimeout, p: hangP},
			err: "BLOCKED: approval denied (timeout): " + desc + ". The user did not answer in time. " +
				noConsent + " Silence is not consent.",
			decision: DecisionDenied, source: "timeout"},
		{adapterCase: adapterCase{name: "stop", p: stopP},
			err:      "BLOCKED: the approval request for " + desc + " stopped (context canceled). Do NOT retry.",
			decision: DecisionDenied, source: "stopped"},
		{adapterCase: adapterCase{name: "prompt error", p: errP},
			err:      "BLOCKED: Failed to send the approval request to the user (send failed). Do NOT retry.",
			decision: DecisionDenied, source: "prompt-error"},
		{adapterCase: adapterCase{name: "read-only after the wait", p: flipP},
			err:      "BLOCKED: The mode of this topic changed to read-only while the approval waited.",
			decision: DecisionBlocked, source: "mode-read-only"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got json.RawMessage
			var err error
			call := mcpCall("gh", "create_issue", "write")
			g := runAdapter(t, c.adapterCase, func(ctx context.Context, g *Gate, req ApprovalRequest, p Prompter) {
				got, err = g.mcpAsk(ctx, req, call, p, redacted)
			})
			switch {
			case c.err == "" && err != nil:
				t.Fatalf("error = %v, want nil", err)
			case c.err != "" && (err == nil || err.Error() != c.err):
				t.Fatalf("error = %v, want %q", err, c.err)
			}
			if c.redacted != (string(got) == string(redacted)) {
				t.Fatalf("result = %s, redacted = %v", got, c.redacted)
			}
			wantRow(t, g, c.decision, c.source, c.answer)
			if c.always {
				if rows, lerr := g.ListAlways(ctx); lerr != nil || len(rows) != 1 {
					t.Fatalf("grant rows = %v, %v", rows, lerr)
				}
			}
		})
	}
}

func TestAskPinParity(t *testing.T) {
	for _, c := range []struct {
		adapterCase
		ok                       bool
		err                      error
		blocked                  bool
		decision, source, answer string
	}{
		{adapterCase: adapterCase{name: "nil prompter", p: nilP}, err: ErrNoPrompter,
			decision: DecisionBlocked, source: "no-prompter"},
		{adapterCase: adapterCase{name: "nil prompter and member", req: memberReq, p: nilP}, err: ErrNoPrompter,
			decision: DecisionBlocked, source: "no-prompter"},
		{adapterCase: adapterCase{name: "member", req: memberReq, p: answerP(ScopeOnce)},
			decision: DecisionBlocked, source: "member"},
		{adapterCase: adapterCase{name: "once", p: answerP(ScopeOnce)}, ok: true,
			decision: DecisionAllowed, source: "owner", answer: "once"},
		{adapterCase: adapterCase{name: "session", p: answerP(ScopeSession)}, ok: true,
			decision: DecisionAllowed, source: "owner", answer: "once"},
		{adapterCase: adapterCase{name: "always", p: answerP(ScopeAlways)}, ok: true,
			decision: DecisionAllowed, source: "owner", answer: "once"},
		{adapterCase: adapterCase{name: "deny", p: answerP(ScopeDeny)},
			decision: DecisionDenied, source: "owner"},
		{adapterCase: adapterCase{name: "redacted", p: answerP(ScopeRedacted)},
			decision: DecisionDenied, source: "owner"},
		{adapterCase: adapterCase{name: "timeout", prep: shortTimeout, p: hangP},
			decision: DecisionDenied, source: "timeout"},
		{adapterCase: adapterCase{name: "prompt error", p: errP},
			decision: DecisionDenied, source: "prompt-error"},
		{adapterCase: adapterCase{name: "stop", p: stopP}, err: context.Canceled,
			decision: DecisionDenied, source: "stopped"},
		{adapterCase: adapterCase{name: "read-only after the wait", p: flipP},
			decision: DecisionBlocked, source: "mode-read-only"},
		{adapterCase: adapterCase{name: "no prompt in a script", ctx: noPromptCtx, p: answerP(ScopeOnce)}, blocked: true,
			decision: DecisionDenied, source: "script-denied"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var ok bool
			var err error
			g := runAdapter(t, c.adapterCase, func(ctx context.Context, g *Gate, req ApprovalRequest, p Prompter) {
				ok, err = g.AskPin(ctx, req, p)
			})
			if ok != c.ok {
				t.Fatalf("allowed = %v, want %v", ok, c.ok)
			}
			var be *BlockedError
			switch {
			case c.blocked:
				if !errors.As(err, &be) || be.Error() != "t" {
					t.Fatalf("error = %v, want a BlockedError t", err)
				}
			case !errors.Is(err, c.err) || (c.err == nil) != (err == nil):
				t.Fatalf("error = %v, want %v", err, c.err)
			}
			wantRow(t, g, c.decision, c.source, c.answer)
		})
	}
}

func TestAskACPParity(t *testing.T) {
	for _, c := range []struct {
		adapterCase
		scope                    Scope
		err                      string
		decision, source, answer string
	}{
		{adapterCase: adapterCase{name: "nil prompter", p: nilP}, scope: ScopeDeny,
			decision: DecisionBlocked, source: "no-prompter"},
		{adapterCase: adapterCase{name: "once", p: answerP(ScopeOnce)}, scope: ScopeOnce,
			decision: DecisionAllowed, source: "owner", answer: "once"},
		{adapterCase: adapterCase{name: "session", p: answerP(ScopeSession)}, scope: ScopeSession,
			decision: DecisionAllowed, source: "owner", answer: "session"},
		{adapterCase: adapterCase{name: "always", p: answerP(ScopeAlways)}, scope: ScopeSession,
			decision: DecisionAllowed, source: "owner", answer: "session"},
		{adapterCase: adapterCase{name: "member and session", req: memberReq, p: answerP(ScopeSession)}, scope: ScopeOnce,
			decision: DecisionAllowed, source: "owner", answer: "once"},
		{adapterCase: adapterCase{name: "deny", p: answerP(ScopeDeny)}, scope: ScopeDeny,
			decision: DecisionDenied, source: "owner"},
		{adapterCase: adapterCase{name: "redacted", p: answerP(ScopeRedacted)}, scope: ScopeDeny,
			decision: DecisionDenied, source: "owner"},
		{adapterCase: adapterCase{name: "timeout", prep: shortTimeout, p: hangP}, scope: ScopeTimeout,
			decision: DecisionDenied, source: "timeout"},
		{adapterCase: adapterCase{name: "stop", p: stopP}, scope: ScopeTimeout, err: "context canceled",
			decision: DecisionDenied, source: "stopped"},
		{adapterCase: adapterCase{name: "prompt error", p: errP}, scope: ScopeDeny, err: "send failed",
			decision: DecisionDenied, source: "prompt-error"},
		{adapterCase: adapterCase{name: "read-only after the wait", p: flipP}, scope: ScopeDeny,
			decision: DecisionBlocked, source: "mode-read-only"},
		{adapterCase: adapterCase{name: "no prompt in a script", ctx: noPromptCtx, p: answerP(ScopeOnce)}, scope: ScopeDeny,
			decision: DecisionDenied, source: "script-denied"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var scope Scope
			var err error
			g := runAdapter(t, c.adapterCase, func(ctx context.Context, g *Gate, req ApprovalRequest, p Prompter) {
				scope, err = g.AskACP(ctx, req, p)
			})
			if scope != c.scope {
				t.Fatalf("scope = %q, want %q", scope, c.scope)
			}
			if (err == nil) != (c.err == "") || err != nil && err.Error() != c.err {
				t.Fatalf("error = %v, want %q", err, c.err)
			}
			wantRow(t, g, c.decision, c.source, c.answer)
		})
	}
}

func TestAskACPSecondCallUsesGrant(t *testing.T) {
	g := newGate(t, "manual", "deny")
	p := &countingPrompter{answer: ScopeSession}
	for i := range 2 {
		if scope, err := g.AskACP(context.Background(), askReq(), p); scope != ScopeSession || err != nil {
			t.Fatalf("call %d = (%q, %v)", i, scope, err)
		}
	}
	if p.n != 1 {
		t.Fatalf("prompts = %d, want 1", p.n)
	}
	wantRow(t, g, DecisionAllowed, "grant", "")
}
