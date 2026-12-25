package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/dnwandana/tether-agent/internal/limitwait"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// namedTool is a tool with a given name and toolset. It records the env values of its
// last call.
type namedTool struct {
	name, set string
	mu        *sync.Mutex
	seen      *tools.Env
}

func newNamed(name, set string) namedTool {
	return namedTool{name: name, set: set, mu: &sync.Mutex{}, seen: &tools.Env{}}
}

func (n namedTool) Name() string       { return n.name }
func (n namedTool) Toolset() string    { return n.set }
func (n namedTool) ParallelSafe() bool { return false }
func (n namedTool) Schema() provider.ToolSchema {
	return provider.ToolSchema{Name: n.name, Description: n.name, Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (n namedTool) Run(_ context.Context, _ json.RawMessage, env *tools.Env) (string, error) {
	n.mu.Lock()
	*n.seen = *env
	n.mu.Unlock()
	return n.name + " ran", nil
}

// newAgentWithHistory returns an Agent and a parent session with n messages.
func newAgentWithHistory(t *testing.T, fp *fakeProv, n int) (*Agent, *sessions.Session) {
	t.Helper()
	a, parent := newAgent(t, fp, echoTool{})
	seedHistory(t, a, parent.ID, n)
	return a, parent
}

// newAgentAllTools returns an Agent with echo and every tool that a child must not see.
func newAgentAllTools(t *testing.T, fp *fakeProv) (*Agent, *sessions.Session) {
	t.Helper()
	sets := map[string]string{"delegate_task": tools.SetDelegation, "clarify": tools.SetAsk, "memory": tools.SetMemory,
		"execute_code": tools.SetCodeExecution, "cronjob": tools.SetCron}
	var ts []tools.Tool
	for name, set := range sets {
		ts = append(ts, newNamed(name, set))
	}
	return newAgent(t, fp, append(ts, echoTool{})...)
}

// schemaNames returns the tool names of req.
func schemaNames(req provider.Request) map[string]bool {
	out := map[string]bool{}
	for _, s := range req.Tools {
		out[s.Name] = true
	}
	return out
}

// childSessions returns the sessions whose parent is parentID.
func childSessions(t *testing.T, a *Agent, parentID string) []sessions.Session {
	t.Helper()
	rows, err := a.DB.QueryContext(ctx, `SELECT id FROM sessions WHERE parent_id = ? ORDER BY id`, parentID)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	var out []sessions.Session
	for _, id := range ids {
		s, err := a.Store.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, *s)
	}
	return out
}

func TestChildFreshConversationAndOwnSession(t *testing.T) {
	fp := scripted(text("child done"))
	a, parent := newAgentWithHistory(t, fp, 10)
	r := a.RunChild(ctx, ChildSpec{Goal: "scrape mens", Context: "site: example.com", ParentSession: parent, ParentToolsets: all(), Name: "1/1"})
	if r.Status != "ok" || r.Summary != "child done" || r.Error != "" || r.DurationS <= 0 {
		t.Fatalf("%+v", r)
	}
	req := fp.requests[0]
	if len(req.Messages) != 1 || req.Messages[0].Content != "scrape mens" {
		t.Fatal("no parent history")
	}
	if !strings.Contains(req.System, "YOUR TASK:\nscrape mens") || !strings.Contains(req.System, "CONTEXT:\nsite: example.com") {
		t.Fatal(req.System)
	}
	rows := childSessions(t, a, parent.ID)
	if len(rows) != 1 || rows[0].Kind != "subagent" || rows[0].Source != parent.Source {
		t.Fatal(rows)
	}
	if n := len(messages(t, a, parent.ID)); n != 10 {
		t.Fatal("the parent session does not change", n)
	}
}

func TestBlockedToolsHidden(t *testing.T) {
	fp := scripted(text("ok"))
	a, parent := newAgentAllTools(t, fp)
	a.RunChild(ctx, ChildSpec{Goal: "x", ParentSession: parent, ParentToolsets: all()})
	names := schemaNames(fp.requests[0])
	for _, n := range ChildBlockedTools {
		if names[n] {
			t.Fatal(n)
		}
	}
	if !names["echo"] {
		t.Fatal("the other tools stay visible")
	}
}

func TestOrchestratorKeepsDelegateOnlyBelowDepth(t *testing.T) {
	for _, tc := range []struct {
		max, depth int
		role       string
		want       bool
	}{{1, 0, "orchestrator", false}, {2, 0, "orchestrator", true}, {2, 1, "orchestrator", false}, {2, 0, "leaf", false}} {
		fp := scripted(text("ok"))
		a, parent := newAgentAllTools(t, fp)
		a.Cfg.Delegation.MaxSpawnDepth = tc.max
		a.RunChild(ctx, ChildSpec{Goal: "x", Role: tc.role, Depth: tc.depth, ParentSession: parent, ParentToolsets: all()})
		req := fp.requests[0]
		if got := schemaNames(req)["delegate_task"]; got != tc.want {
			t.Fatalf("%+v: delegate_task visible = %v", tc, got)
		}
		if got := strings.Contains(req.System, "Orchestrator Role"); got != tc.want {
			t.Fatalf("%+v: orchestrator note = %v", tc, got)
		}
		if schemaNames(req)["memory"] || schemaNames(req)["clarify"] {
			t.Fatal("an orchestrator keeps the other blocks")
		}
	}
}

func TestChildToolsetsOnlyNarrow(t *testing.T) {
	fp := scripted(text("ok"), text("ok"))
	a, parent := newAgent(t, fp, echoTool{}, newNamed("web_x", tools.SetWeb))
	parentSets := tools.Resolve([]string{tools.SetWeb}, nil, nil)
	a.RunChild(ctx, ChildSpec{Goal: "x", Toolsets: []string{tools.SetTerminal}, ParentSession: parent, ParentToolsets: parentSets})
	if names := schemaNames(fp.requests[0]); names["echo"] || names["web_x"] {
		t.Fatal("terminal is not in the parent sets", names)
	}
	a.RunChild(ctx, ChildSpec{Goal: "x", Toolsets: []string{tools.SetWeb, tools.SetTerminal}, ParentSession: parent, ParentToolsets: parentSets})
	if names := schemaNames(fp.requests[1]); names["echo"] || !names["web_x"] {
		t.Fatal(names)
	}
}

func TestChildTimeoutReturnsPartial(t *testing.T) {
	fp := scripted(step{text: "partial work", calls: []provider.ToolCall{tc("c1", "slow", `{}`)}})
	a, parent := newAgent(t, fp, slowTool{name: "slow", d: 30 * time.Second})
	a.Cfg.Delegation.ChildTimeoutS = 1
	start := time.Now()
	r := a.RunChild(ctx, ChildSpec{Goal: "x", ParentSession: parent, ParentToolsets: all()})
	if time.Since(start) > 5*time.Second {
		t.Fatal("the timeout must end the child")
	}
	if r.Status != "timeout" || !strings.Contains(r.Summary, "partial work") || !strings.Contains(r.Summary, "[activity:") || r.ToolCalls != 1 {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(r.Error, "timed out after 1s") {
		t.Fatal(r.Error)
	}
}

func TestChildCancelled(t *testing.T) {
	fp := scripted(step{text: "partial", calls: []provider.ToolCall{tc("c1", "slow", `{}`)}})
	a, parent := newAgent(t, fp, slowTool{name: "slow", d: 30 * time.Second})
	cctx, cancel := context.WithCancel(ctx)
	time.AfterFunc(100*time.Millisecond, cancel)
	if r := a.RunChild(cctx, ChildSpec{Goal: "x", ParentSession: parent, ParentToolsets: all()}); r.Status != "cancelled" {
		t.Fatalf("%+v", r)
	}
}

func TestChildMaxIterations50(t *testing.T) {
	fp := scriptedForever(toolCalls(tc("c", "echo", `{"s":"x"}`)))
	a, parent := newAgent(t, fp, echoTool{})
	a.Cfg.Agent.MaxTurns = 3
	r := a.RunChild(ctx, ChildSpec{Goal: "x", ParentSession: parent, ParentToolsets: all()})
	// 50 rounds, the summary call, and the retry.
	if a.Cfg.Delegation.MaxIterations != 50 || len(fp.requests) != 52 {
		t.Fatal(len(fp.requests))
	}
	if r.Status != "ok" || r.ToolCalls != 50 || !strings.HasSuffix(r.Summary, NoteStopped) || strings.Contains(r.Summary, "could not write a summary") {
		t.Fatalf("%+v", r)
	}
}

func TestChildLimitSummary(t *testing.T) {
	fp := echoRounds(2, text("found it"))
	a, parent := newAgent(t, fp, echoTool{})
	a.Cfg.Delegation.MaxIterations = 2
	r := a.RunChild(ctx, ChildSpec{Goal: "x", ParentSession: parent, ParentToolsets: all()})
	if r.Status != "ok" || r.Summary != "found it\n\n"+NoteStopped || r.ToolCalls != 2 || len(fp.requests) != 3 {
		t.Fatalf("%+v", r)
	}
}

func TestChildSummaryCallFails(t *testing.T) {
	fp := echoRounds(1, step{err: errors.New("provider down")})
	a, parent := newAgent(t, fp, echoTool{})
	a.Cfg.Delegation.MaxIterations = 1
	r := a.RunChild(ctx, ChildSpec{Goal: "x", ParentSession: parent, ParentToolsets: all()})
	if r.Status != "error" || !strings.Contains(r.Error, "provider down") || !strings.Contains(r.Error, "the model call to") {
		t.Fatalf("%+v", r)
	}
}

func TestChildEnvAndProvider(t *testing.T) {
	prim := scripted()
	cheap := &fakeProv{name: "cheap", model: "cheap-m", script: []step{toolCalls(tc("c1", "rec", `{}`)), text("ok")}}
	rec := newNamed("rec", tools.SetFile)
	a, parent := newAgent(t, prim, rec)
	useProviders(t, a, map[string]provider.Provider{"primary": prim, "cheap": cheap})
	a.Cfg.Agent.DelegationProvider = "cheap"
	parentEnv := &tools.Env{DataDir: "/data", WorkDir: "/work", Session: tools.NewSessionState(tools.TodoLimits{})}
	r := a.RunChild(ctx, ChildSpec{Goal: "x", ParentSession: parent, ParentToolsets: all(), Name: "2/3", Depth: 0, ParentEnv: parentEnv})
	if r.Status != "ok" || len(prim.requests) != 0 || len(cheap.requests) != 2 {
		t.Fatalf("the delegation provider runs the child: %+v", r)
	}
	seen := rec.seen
	if seen.ChildName != "2/3" || seen.Depth != 1 || seen.DataDir != "/data" || seen.WorkDir != "/work" {
		t.Fatalf("%+v", seen)
	}
	if seen.Kind != "subagent" || seen.SessionID == parent.ID || seen.Session == parentEnv.Session {
		t.Fatalf("the child has its own session and state: %+v", seen)
	}
}

func TestChildEnvKeepsRootKind(t *testing.T) {
	cronEnv := &tools.Env{Kind: "cron"}
	child := childEnv(cronEnv, &sessions.Session{ID: "c1", Kind: KindSubagent}, tools.TodoLimits{})
	if child.Kind != KindSubagent || child.RootKind != "cron" {
		t.Fatalf("%+v", child)
	}
	grand := childEnv(child, &sessions.Session{ID: "c2", Kind: KindSubagent}, tools.TodoLimits{})
	if grand.RootKind != "cron" {
		t.Fatalf("a grandchild keeps the root kind: %+v", grand)
	}
	if top := childEnv(&tools.Env{Kind: "chat"}, &sessions.Session{ID: "c3", Kind: KindSubagent}, tools.TodoLimits{}); top.RootKind != "chat" {
		t.Fatalf("%+v", top)
	}
	if none := childEnv(nil, &sessions.Session{ID: "c4", Kind: KindSubagent}, tools.TodoLimits{}); none.RootKind != "" {
		t.Fatalf("%+v", none)
	}
}

// resetGate is a tools.Gate that records the ResetSession calls.
type resetGate struct {
	tools.NopGate
	mu    sync.Mutex
	reset []string
}

func (g *resetGate) CheckCommand(context.Context, *tools.Env, tools.CommandCheck) error { return nil }

func (g *resetGate) ResetSession(id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.reset = append(g.reset, id)
}

func TestChildReleasesApprovalSession(t *testing.T) {
	a, parent := newAgent(t, scripted(text("done")), echoTool{})
	gate := &resetGate{}
	r := a.RunChild(ctx, ChildSpec{Goal: "x", ParentSession: parent, ParentToolsets: all(), ParentEnv: &tools.Env{Gate: gate}})
	kids := childSessions(t, a, parent.ID)
	if r.Status != ChildOK || len(kids) != 1 || len(gate.reset) != 1 || gate.reset[0] != kids[0].ID {
		t.Fatalf("%+v %v", r, gate.reset)
	}
}

func TestChildSystemPromptPort(t *testing.T) {
	p := ChildSystemPrompt("fix the build", "", "")
	if !strings.HasPrefix(p, "You are a focused subagent working on a specific delegated task.") ||
		strings.Contains(p, "CONTEXT:") || !strings.Contains(p, "- Any files you created or modified") {
		t.Fatal(p)
	}
}

func TestChildGoalAndRootReachTheEnv(t *testing.T) {
	// A goal of 2500 runes is cut to 2000 runes.
	goal := strings.Repeat("é", 2500)
	for _, c := range []struct {
		name      string
		parentEnv func(parentID string) *tools.Env
		wantRoot  func(parentID string) string
	}{
		{"child of a chat session",
			func(id string) *tools.Env { return &tools.Env{SessionID: id, Kind: "chat"} },
			func(id string) string { return id }},
		// A child of a child keeps the root of the first run.
		{"child of a child",
			func(string) *tools.Env { return &tools.Env{SessionID: "mid", Kind: "subagent", RootSessionID: "root0"} },
			func(string) string { return "root0" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := newNamed("rec", tools.SetFile)
			a, parent := newAgent(t, scripted(toolCalls(tc("c1", "rec", `{}`)), text("ok")), rec)
			r := a.RunChild(ctx, ChildSpec{Goal: goal, ParentSession: parent, ParentToolsets: all(), Name: "1/1",
				ParentEnv: c.parentEnv(parent.ID)})
			if r.Status != "ok" {
				t.Fatalf("%+v", r)
			}
			seen := rec.seen
			if n := utf8.RuneCountInString(seen.ChildGoal); n != 2000 || !strings.HasPrefix(goal, seen.ChildGoal) {
				t.Fatalf("the goal has %d runes", n)
			}
			if seen.RunRootSession() != c.wantRoot(parent.ID) || seen.SessionID == parent.ID {
				t.Fatalf("root %q, session %q", seen.RunRootSession(), seen.SessionID)
			}
		})
	}
}

func TestChildSystemPromptBlockedStep(t *testing.T) {
	p := ChildSystemPrompt("fix the build", "", "")
	const sentence = "When a step is blocked, do not try it in another form. List each blocked step in your final report."
	if strings.Count(p, sentence) != 1 || !strings.HasSuffix(p, "Be thorough but concise -- your response is returned to the parent agent as a summary.") {
		t.Fatal(p)
	}
}

func TestChildTakesParentEffort(t *testing.T) {
	fp := scripted(text("child done"))
	a, parent := newAgent(t, fp)
	parent.Effort = "low"
	if r := a.RunChild(ctx, ChildSpec{Goal: "x", ParentSession: parent, ParentToolsets: all()}); r.Status != "ok" {
		t.Fatalf("%+v", r)
	}
	rows := childSessions(t, a, parent.ID)
	if len(rows) != 1 || rows[0].Effort != "low" {
		t.Fatalf("%+v", rows)
	}
	if fp.requests[0].Effort != "low" {
		t.Fatal(fp.requests[0].Effort)
	}
}

func TestChildBlocksACPDelegate(t *testing.T) {
	if !slices.Contains(ChildBlockedTools, "acp_delegate") {
		t.Fatal("a delegate_task child must not see acp_delegate")
	}
}

func TestChildBlocksRequestSecret(t *testing.T) {
	if !slices.Contains(ChildBlockedTools, "request_secret") {
		t.Fatal("a delegate_task child must not see request_secret")
	}
	fp := scripted(text("ok"))
	a, parent := newAgent(t, fp, newNamed("request_secret", tools.SetTerminal), echoTool{})
	a.RunChild(ctx, ChildSpec{Goal: "x", ParentSession: parent, ParentToolsets: all(), Role: "orchestrator"})
	if schemaNames(fp.requests[0])["request_secret"] {
		t.Fatal("an orchestrator child must not see request_secret either")
	}
}

func TestKindAliases(t *testing.T) {
	if KindSubagent != sessions.KindSubagent || KindReview != sessions.KindReview {
		t.Fatal(KindSubagent, KindReview)
	}
}

// memberPrompter records the approval requests and denies each one.
type memberPrompter struct{ reqs []security.ApprovalRequest }

func (p *memberPrompter) PromptApproval(_ context.Context, req security.ApprovalRequest) (security.Scope, error) {
	p.reqs = append(p.reqs, req)
	return security.ScopeDeny, nil
}

// scopePrompter answers each question with scope.
type scopePrompter struct{ scope security.Scope }

func (p scopePrompter) PromptApproval(context.Context, security.ApprovalRequest) (security.Scope, error) {
	return p.scope, nil
}

func TestChildOfMemberTurnIgnoresAlwaysRow(t *testing.T) {
	d := openTestDB(t)
	g := &security.Gate{Mode: "manual", Timeout: 5 * time.Second, DB: d}
	c := tools.CommandCheck{Command: "rm -rf build", Workdir: t.TempDir(), Path: os.Getenv("PATH")}
	saver := tools.GateApprover{Gate: g, Prompter: scopePrompter{scope: security.ScopeAlways}}
	if err := saver.CheckCommand(ctx, &tools.Env{SessionID: "p0"}, c); err != nil {
		t.Fatal(err)
	}
	p := &memberPrompter{}
	gate := tools.GateApprover{Gate: g, Prompter: p}
	child := &sessions.Session{ID: "c", Kind: "child"}

	member := childEnv(&tools.Env{SessionID: "p", Gate: gate, Member: true}, child, tools.TodoLimits{})
	if err := gate.CheckCommand(ctx, member, c); err == nil {
		t.Fatal("the denied member child command ran")
	}
	if len(p.reqs) != 1 || !p.reqs[0].Member {
		t.Fatalf("%+v", p.reqs)
	}
	// An owner parent: the row covers the child, and the prompter is not called.
	owner := childEnv(&tools.Env{SessionID: "p", Gate: gate}, child, tools.TodoLimits{})
	if err := gate.CheckCommand(ctx, owner, c); err != nil || len(p.reqs) != 1 {
		t.Fatal(err, len(p.reqs))
	}
}

// modeGate is a tools.Gate with a fixed /mode value. It records the scopes that it reads.
type modeGate struct {
	tools.NopGate
	mode   string
	mu     sync.Mutex
	scopes []string
}

func (g *modeGate) CheckCommand(context.Context, *tools.Env, tools.CommandCheck) error { return nil }

func (g *modeGate) ModeCheck(_ context.Context, scope string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.scopes = append(g.scopes, scope)
	return g.mode, nil
}

// classedTool is a namedTool with an MCP class.
type classedTool struct {
	namedTool
	class string
}

func (c classedTool) MCPClass() string { return c.class }

func TestChildInReadOnlyScopeHidesDeniedTools(t *testing.T) {
	for _, mode := range []string{security.ModeReadOnly, security.ModeAuto, ""} {
		fp := scripted(text("ok"))
		a, parent := newAgent(t, fp, echoTool{},
			newNamed("terminal", tools.SetFile), newNamed("write_file", tools.SetFile), newNamed("read_file", tools.SetFile),
			classedTool{newNamed("mcp_gh_search", tools.SetFile), "read"},
			classedTool{newNamed("mcp_gh_create_issue", tools.SetFile), "write"})
		gate := &modeGate{mode: mode}
		parentEnv := &tools.Env{Gate: gate, ModeScope: "telegram:-100:7"}
		a.RunChild(ctx, ChildSpec{Goal: "x", ParentSession: parent, ParentToolsets: all(), ParentEnv: parentEnv})
		names := schemaNames(fp.requests[0])
		ro := mode == security.ModeReadOnly
		for _, denied := range []string{"terminal", "write_file", "mcp_gh_create_issue"} {
			if names[denied] == ro {
				t.Fatalf("mode %q: %s visible=%v", mode, denied, names[denied])
			}
		}
		if !names["read_file"] || !names["mcp_gh_search"] || !names["echo"] {
			t.Fatalf("mode %q: the allowed tools stay visible: %v", mode, names)
		}
		if !slices.Equal(gate.scopes, []string{"telegram:-100:7"}) {
			t.Fatalf("mode %q: the child reads the mode of the parent scope one time: %v", mode, gate.scopes)
		}
	}
	if slices.Contains(ChildBlockedTools, "terminal") {
		t.Fatal("the read-only names must not go into ChildBlockedTools")
	}
}

func TestChildWithNoScopeReadsNoMode(t *testing.T) {
	fp := scripted(text("ok"))
	a, parent := newAgent(t, fp, echoTool{}, newNamed("terminal", tools.SetFile))
	gate := &modeGate{mode: security.ModeReadOnly}
	a.RunChild(ctx, ChildSpec{Goal: "x", ParentSession: parent, ParentToolsets: all(), ParentEnv: &tools.Env{Gate: gate}})
	if len(gate.scopes) != 0 || !schemaNames(fp.requests[0])["terminal"] {
		t.Fatalf("an empty scope makes no query: %v", gate.scopes)
	}
}

func TestChildEnvCopiesTheScopes(t *testing.T) {
	parent := &tools.Env{ModeScope: "telegram:-100:7", LogScope: "telegram:-100:1"}
	child := childEnv(parent, &sessions.Session{ID: "c1", Kind: KindSubagent}, tools.TodoLimits{})
	if child.ModeScope != "telegram:-100:7" || child.LogScope != "telegram:-100:1" {
		t.Fatalf("%+v", child)
	}
	grand := childEnv(child, &sessions.Session{ID: "c2", Kind: KindSubagent}, tools.TodoLimits{})
	if grand.ModeScope != "telegram:-100:7" || grand.LogScope != "telegram:-100:1" {
		t.Fatalf("a grandchild keeps the scopes: %+v", grand)
	}
}

func TestReleaseApprovalsWithNoEnv(t *testing.T) {
	releaseApprovals(nil)
}

func TestChildModeWithNoGateIsReadOnly(t *testing.T) {
	got := (&Agent{}).childMode(context.Background(), &tools.Env{ModeScope: "telegram:1:"})
	if got != security.ModeReadOnly {
		t.Fatalf("childMode = %q, want %q", got, security.ModeReadOnly)
	}
}

func TestChildEnvGetsItsOwnState(t *testing.T) {
	parent := &tools.Env{Session: tools.NewSessionState(tools.TodoLimits{})}
	env := childEnv(parent, &sessions.Session{ID: "c", Kind: KindSubagent}, tools.TodoLimits{MaxItems: 4})
	if env.Session == nil || env.Session == parent.Session {
		t.Fatal("the child needs its own session state")
	}
	if env.Depth != 0 {
		t.Fatalf("Depth stays empty: %+v", env)
	}
}

// afterCalls answers like fakeProv for the first n calls, and then fails with err.
type afterCalls struct {
	*fakeProv
	n   int
	err error
}

func (p *afterCalls) Stream(c context.Context, req provider.Request) (<-chan provider.Event, error) {
	if p.reqCount() >= p.n {
		return nil, p.err
	}
	return p.fakeProv.Stream(c, req)
}

// A child that stops at a limit tells the parent when to delegate again. The partial text stays.
func TestChildLimitTexts(t *testing.T) {
	reset := time.Now().Add(72 * time.Hour)
	status := func(se *provider.HTTPStatusError) error {
		return errors.Join(provider.ErrBeforeFirstByte, se)
	}
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"known reset", usedUp("primary", reset),
			"the quota of `primary` is used up; it resets at " + limitwait.ResetText(reset, time.Now()) + ". Delegate this task again after the reset."},
		{"unknown reset", usedUp("primary", time.Time{}), "`primary` refuses more calls now. Delegate this task again later."},
		{"busy", status(&provider.HTTPStatusError{Code: 429, Body: "too many requests"}), "`primary` refuses more calls now. Delegate this task again later."},
		{"no credit", status(&provider.HTTPStatusError{Code: 402, Body: "payment required"}),
			"the account of `primary` has no credit. Do not delegate this task again."},
	} {
		t.Run(c.name, func(t *testing.T) {
			fp := scripted(step{text: "found one file", calls: []provider.ToolCall{tc("c1", "echo", `{"s":"x"}`)}})
			a, parent := newAgent(t, fp, echoTool{})
			useProviders(t, a, map[string]provider.Provider{"primary": &afterCalls{fakeProv: fp, n: 1, err: c.err}})
			a.Chains.Health.Sleep = func(context.Context, time.Duration) error { return nil }
			r := a.RunChild(ctx, ChildSpec{Goal: "x", ParentSession: parent, ParentToolsets: all()})
			if r.Status != ChildError || r.Error != c.want || r.Summary != "found one file" || r.ToolCalls != 1 {
				t.Fatalf("%+v\nwant %q", r, c.want)
			}
		})
	}
}
