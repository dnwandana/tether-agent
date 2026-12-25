package gateway

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/ctxmgr"
	"github.com/dnwandana/tether-agent/internal/mcp"
	"github.com/dnwandana/tether-agent/internal/memory"
	"github.com/dnwandana/tether-agent/internal/obs"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// cmdCtx returns a command context for key over a new store, and the buffer of its replies.
func cmdCtx(t *testing.T, key string) (*CommandCtx, *bytes.Buffer) {
	t.Helper()
	var out bytes.Buffer
	d := testDeps(t, &fakeProv{})
	return &CommandCtx{Deps: d, Key: key, Source: "cli", Owner: true, Reply: func(s string) { fmt.Fprintln(&out, s) }}, &out
}

// run runs one command line in c.
func run(t *testing.T, c *CommandCtx, text string) {
	t.Helper()
	name, args, ok := IsCommand(text)
	if !ok {
		t.Fatalf("%q is not a command", text)
	}
	cmd, ok := Commands()[name]
	if !ok {
		t.Fatalf("no command %s", name)
	}
	if err := cmd.Run(context.Background(), c, args); err != nil {
		t.Fatal(err)
	}
}

// active returns the id of the active session of the key of c.
func active(t *testing.T, c *CommandCtx) string {
	t.Helper()
	s, err := c.Deps.Store.Active(context.Background(), c.Key)
	if err != nil || s == nil {
		t.Fatal(s, err)
	}
	return s.ID
}

func TestNewResumeRenameArchiveDelete(t *testing.T) {
	ctx := context.Background()
	c, out := cmdCtx(t, "cli:t")
	run(t, c, "/new")
	first := c.Session.ID
	run(t, c, "/new")
	if c.Session.ID == first || active(t, c) != c.Session.ID {
		t.Fatal("new")
	}
	run(t, c, "/sessions")
	if !strings.Contains(out.String(), first) || !strings.Contains(out.String(), "**▸ New session** · now _(current)_") {
		t.Fatal(out)
	}
	run(t, c, "/resume "+first)
	if active(t, c) != first || c.Session.ID != first {
		t.Fatal("resume")
	}
	run(t, c, "/rename scrape   allsaints")
	if s, _ := c.Deps.Store.Get(ctx, first); s.Title != "scrape allsaints" {
		t.Fatal(s.Title)
	}
	// A turn keeps the review data of the session, and /archive frees it.
	if _, err := c.Deps.Agent.RunTurn(ctx, agent.Turn{Session: c.Session, UserText: "hi"}); err != nil {
		t.Fatal(err)
	}
	if c.Deps.Agent.Reviews.Len() != 1 {
		t.Fatal("the turn kept no review data")
	}
	run(t, c, "/archive")
	if c.Deps.Agent.Reviews.Len() != 0 {
		t.Fatal("/archive must forget the review data")
	}
	out.Reset()
	run(t, c, "/sessions")
	if strings.Contains(out.String(), first) {
		t.Fatal("archived session listed:", out)
	}
	c.Deps.Agent.Prompts = agent.NewPromptCache(func(context.Context, *sessions.Session, agent.PromptKey, string) (string, time.Time) {
		return "p", time.Now()
	})
	c.Deps.Agent.Prompts.Get(ctx, &sessions.Session{ID: first}, agent.PromptKey{SessionID: first}, "cli")
	c.Confirm = func(string) bool { return true }
	run(t, c, "/delete "+first)
	if _, err := c.Deps.Store.Get(ctx, first); err == nil {
		t.Fatal("deleted")
	}
	if c.Deps.Agent.Prompts.Len() != 0 {
		t.Fatal("the prompt of the deleted session must be forgotten")
	}
	if c.Session != nil {
		t.Fatal("the deleted session must not stay current")
	}
}

func TestCommandsActOnOwnKeyOnly(t *testing.T) {
	ctx := context.Background()
	c, out := cmdCtx(t, "cli:t")
	other, _ := c.Deps.Store.Create(ctx, sessions.Session{Key: "telegram:dm:9", Source: "telegram"})
	c.Confirm = func(string) bool { return true }
	run(t, c, "/resume "+other.ID)
	run(t, c, "/delete "+other.ID)
	if strings.Count(out.String(), "This chat has no session `"+other.ID+"`.") != 2 {
		t.Fatal(out)
	}
	if _, err := c.Deps.Store.Get(ctx, other.ID); err != nil {
		t.Fatal("the session of another key must stay")
	}
}

func TestDeleteWithoutConfirmNeedsConfirmWord(t *testing.T) {
	ctx := context.Background()
	c, out := cmdCtx(t, "telegram:dm:1")
	s, _ := c.Deps.Store.Create(ctx, sessions.Session{Key: c.Key})
	run(t, c, "/delete "+s.ID)
	want := "🗑 **Delete \"New session\"?**\nThis deletes 0 messages. You cannot undo this.\n" +
		"To delete it, send: /delete " + s.ID + " confirm\n"
	if out.String() != want {
		t.Fatalf("got:\n%s", out)
	}
	if _, err := c.Deps.Store.Get(ctx, s.ID); err != nil {
		t.Fatal("deleted without a confirm step")
	}
	run(t, c, "/delete "+s.ID+" confirm")
	if _, err := c.Deps.Store.Get(ctx, s.ID); err == nil {
		t.Fatal("not deleted")
	}
	c.Confirm = func(string) bool { return false }
	s2, _ := c.Deps.Store.Create(ctx, sessions.Session{Key: c.Key})
	run(t, c, "/delete "+s2.ID)
	if _, err := c.Deps.Store.Get(ctx, s2.ID); err != nil || !strings.Contains(out.String(), "Not deleted.") {
		t.Fatal("a no answer must keep the session")
	}
}

func TestChannelIsTheSource(t *testing.T) {
	for _, src := range []string{"cli", "telegram", "dashboard", ""} {
		c := &CommandCtx{Source: src, Send: func(Reply) {}}
		if got := c.channel(); got != src {
			t.Errorf("Source %q: channel %q", src, got)
		}
	}
}

func TestNewCallsBeforeNewHook(t *testing.T) {
	c, _ := cmdCtx(t, "telegram:dm:1")
	run(t, c, "/new")
	old := c.Session
	var got *sessions.Session
	c.Deps.BeforeNew = func(_ context.Context, s *sessions.Session) { got = s }
	run(t, c, "/reset")
	if got == nil || got.ID != old.ID || c.Session.ID == old.ID {
		t.Fatal(got, old)
	}
	if c.Session.Source != "telegram" {
		t.Fatalf("%+v", c.Session)
	}
}

func TestModelAndPromptOverrides(t *testing.T) {
	ctx := context.Background()
	c, out := cmdCtx(t, "cli:t")
	run(t, c, "/model cheap:glm-4.7-flash")
	run(t, c, "/prompt set Answer in Indonesian.")
	s, _ := c.Deps.Store.Get(ctx, c.Session.ID)
	if s.ModelOverride != "cheap:glm-4.7-flash" || s.PromptOverride != "Answer in Indonesian." {
		t.Fatal(s)
	}
	run(t, c, "/prompt show")
	if !strings.Contains(out.String(), "Answer in Indonesian.") {
		t.Fatal(out)
	}
	run(t, c, "/prompt clear")
	run(t, c, "/model clear")
	s, _ = c.Deps.Store.Get(ctx, c.Session.ID)
	if s.PromptOverride != "" || s.ModelOverride != "" {
		t.Fatal(s)
	}
	run(t, c, "/model cheap config")
	if s, _ = c.Deps.Store.Get(ctx, c.Session.ID); s.ModelOverride != "cheap" {
		t.Fatal(s)
	}
}

func TestModelUnknownProviderRejected(t *testing.T) {
	ctx := context.Background()
	c, out := cmdCtx(t, "cli:t")
	run(t, c, "/model nope")
	if out.String() != "⚠️ **Unknown provider: nope**\nThe providers are: cheap, primary.\n" {
		t.Fatal(out)
	}
	if s, _ := c.Deps.Store.Get(ctx, c.Session.ID); s.ModelOverride != "" {
		t.Fatal(s)
	}
}

func TestIsCommandStripsBotName(t *testing.T) {
	if n, a, ok := IsCommand("/new@tether_bot now"); !ok || n != "new" || a != "now" {
		t.Fatal(n, a, ok)
	}
	for _, in := range []string{"hello", "/etc/hosts is odd", "/", "/@bot", " /"} {
		if _, _, ok := IsCommand(in); ok {
			t.Fatal(in)
		}
	}
	if n, a, ok := IsCommand("/Prompt set\nline two"); !ok || n != "prompt" || a != "set\nline two" {
		t.Fatalf("%q %q %v", n, a, ok)
	}
}

func TestForkCommandSwitchesKey(t *testing.T) {
	ctx := context.Background()
	c, out := cmdCtx(t, "cli:t")
	run(t, c, "/new")
	orig := c.Session.ID
	if _, err := c.Deps.Store.Append(ctx, orig, provider.Message{Role: provider.RoleUser, Content: "hi"}, sessions.MessageMeta{}); err != nil {
		t.Fatal(err)
	}
	run(t, c, "/fork try B")
	f := active(t, c)
	want := "🍴 **Copied to \"try B\"**\nYou are in the copy now. \"New session\" did not change.\n" +
		"Send /resume " + orig + " to go back."
	if f == orig || c.Session.ID != f || !strings.Contains(out.String(), want) {
		t.Fatal(out)
	}
	s, _ := c.Deps.Store.Get(ctx, f)
	if s.ParentID != orig || s.Title != "try B" {
		t.Fatalf("%+v", s)
	}
	if msgs, _ := c.Deps.Store.Messages(ctx, f); len(msgs) != 1 {
		t.Fatal(len(msgs))
	}
}

// cmdCtxDB returns cmdCtx with Agent.DB set to the database of the session store.
func cmdCtxDB(t *testing.T, key string) (*CommandCtx, *bytes.Buffer) {
	t.Helper()
	c, out := cmdCtx(t, key)
	d := openTestDB(t)
	c.Deps.Store = sessions.New(d)
	c.Deps.Agent.Store = c.Deps.Store
	c.Deps.Agent.DB = d
	return c, out
}

func TestUsageCommand(t *testing.T) {
	ctx := context.Background()
	c, out := cmdCtxDB(t, "cli:t")
	run(t, c, "/new")
	st := c.Deps.Store
	st.Append(ctx, c.Session.ID, provider.Message{Role: provider.RoleAssistant, Content: "a"},
		sessions.MessageMeta{Model: "glm-4.7", Provider: "primary", Usage: provider.Usage{InputTokens: 188000, OutputTokens: 10}})
	other, _ := st.Create(ctx, sessions.Session{Key: "cli:other"})
	st.Append(ctx, other.ID, provider.Message{Role: provider.RoleAssistant, Content: "b"},
		sessions.MessageMeta{Model: "z-ai/glm-4.7", Provider: "openrouter", CostUSD: new(0.07)})

	run(t, c, "/usage")
	for _, want := range []string{"📊 **Usage: today · all chats**\n", "glm-4.7", "188k", "z-ai/glm-4.7", "$0.07", "tok/s"} {
		if !strings.Contains(out.String(), want) {
			t.Fatal(want, "\n", out)
		}
	}
	if strings.Contains(out.String(), "flat") {
		t.Fatal(out)
	}
	out.Reset()
	run(t, c, "/usage session")
	if strings.Contains(out.String(), "z-ai") || !strings.Contains(out.String(), "glm-4.7") || !strings.Contains(out.String(), "Compactions: 0") {
		t.Fatal(out)
	}
	if !strings.HasSuffix(out.String(), "\nCompactions: 0\nRanges: /usage today|7d|30d|all|session\n") {
		t.Fatal(out)
	}
	out.Reset()
	run(t, c, "/usage 1y")
	if out.String() != "⚠️ **Unknown range: 1y**\nThe ranges are: today, 7d, 30d, all, session.\n" {
		t.Fatal(out)
	}
}

// seedUsage writes the calls of the /usage examples to the session of c and returns the
// usage rows of today.
func seedUsage(t *testing.T, c *CommandCtx) []obs.UsageRow {
	t.Helper()
	ctx := context.Background()
	s, err := c.current(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []sessions.MessageMeta{
		{Model: "anthropic/claude-sonnet-5", Provider: "openrouter", CostUSD: new(1.62), Usage: provider.Usage{InputTokens: 412300, OutputTokens: 21700}},
		{Model: "zai/glm-4.6", Provider: "primary", Usage: provider.Usage{InputTokens: 88100, OutputTokens: 4200}},
	} {
		if _, err := c.Deps.Store.Append(ctx, s.ID, provider.Message{Role: provider.RoleAssistant, Content: "a"}, m); err != nil {
			t.Fatal(err)
		}
	}
	since, _ := obs.UsageSince("today", time.Now())
	rows, _, err := obs.UsageReport(ctx, c.Deps.Agent.DB, since, "")
	if err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	return rows
}

// wantUsageButtons returns the two rows of range buttons of /usage with a check mark on the
// button at i. The index counts across both rows.
func wantUsageButtons(i int) [][]Button {
	all := []Button{{Text: "Today", Data: "/usage today"}, {Text: "7 days", Data: "/usage 7d"},
		{Text: "30 days", Data: "/usage 30d"}, {Text: "All", Data: "/usage all"}, {Text: "Session", Data: "/usage session"}}
	all[i].Text = "✓ " + all[i].Text
	return [][]Button{all[:3], all[3:]}
}

func TestUsageCommandRichReply(t *testing.T) {
	c, sent := interactiveCtx(t)
	rows := seedUsage(t, c)
	run(t, c, "/usage")
	r := lastSent(t, sent)
	if want := "📊 **Usage: today · all chats**\n\n" + obs.FormatUsageMarkdown(rows); r.Rich != want {
		t.Fatalf("got:\n%s\nwant:\n%s", r.Rich, want)
	}
	if want := "📊 **Usage: today · all chats**\n```\n" + obs.FormatUsageNarrow(rows) + "\n```"; r.Text != want {
		t.Fatalf("got:\n%s\nwant:\n%s", r.Text, want)
	}
	if !reflect.DeepEqual(r.Buttons, wantUsageButtons(0)) || r.Edit {
		t.Fatalf("%+v", r)
	}
	run(t, c, "/usage 7d")
	r = lastSent(t, sent)
	if !strings.HasPrefix(r.Rich, "📊 **Usage: 7 days · all chats**\n\n| Model |") || !strings.HasPrefix(r.Text, "📊 **Usage: 7 days · all chats**\n```\n") ||
		!r.Edit || !reflect.DeepEqual(r.Buttons, wantUsageButtons(1)) {
		t.Fatalf("%+v", r)
	}
	run(t, c, "/usage 30d")
	if r := lastSent(t, sent); !strings.HasPrefix(r.Text, "📊 **Usage: 30 days · all chats**\n") || !reflect.DeepEqual(r.Buttons, wantUsageButtons(2)) {
		t.Fatalf("%+v", r)
	}
	run(t, c, "/usage all")
	if r := lastSent(t, sent); !strings.HasPrefix(r.Rich, "📊 **Usage: all time · all chats**\n\n| Model |") ||
		!strings.HasPrefix(r.Text, "📊 **Usage: all time · all chats**\n```\n") || !reflect.DeepEqual(r.Buttons, wantUsageButtons(3)) {
		t.Fatalf("%+v", r)
	}
}

func TestUsageCommandSessionReply(t *testing.T) {
	c, sent := interactiveCtx(t)
	c.Session = titled(t, c, "my_trip", 0)
	rows := seedUsage(t, c)
	run(t, c, "/usage session")
	r := lastSent(t, sent)
	head := "📊 **Usage: this session, \"my\\_trip\"**"
	if want := head + "\n\n" + obs.FormatUsageMarkdown(rows) + "\n\nCompactions: 0"; r.Rich != want {
		t.Fatalf("got:\n%s\nwant:\n%s", r.Rich, want)
	}
	if want := head + "\n```\n" + obs.FormatUsageNarrow(rows) + "\n```\nCompactions: 0"; r.Text != want {
		t.Fatalf("got:\n%s\nwant:\n%s", r.Text, want)
	}
	if !reflect.DeepEqual(r.Buttons, wantUsageButtons(4)) || !r.Edit {
		t.Fatalf("%+v", r)
	}
}

func TestUsageCommandSessionEmpty(t *testing.T) {
	c, sent := interactiveCtx(t)
	c.Session = titled(t, c, "Plan the Bali trip", 0)
	run(t, c, "/usage session")
	r := lastSent(t, sent)
	if r.Text != "📊 **Usage: this session, \"Plan the Bali trip\"**\nNo model calls yet. 0 compactions." || r.Rich != "" {
		t.Fatalf("%+v", r)
	}
	if !reflect.DeepEqual(r.Buttons, wantUsageButtons(4)) {
		t.Fatalf("%+v", r.Buttons)
	}
}

func TestUsageCommandRangeEmpty(t *testing.T) {
	c, sent := interactiveCtx(t)
	run(t, c, "/usage")
	r := lastSent(t, sent)
	if r.Text != "📊 **Usage: today · all chats**\nNo model calls in this range." || r.Rich != "" || !reflect.DeepEqual(r.Buttons, wantUsageButtons(0)) {
		t.Fatalf("%+v", r)
	}
}

func TestUsageCommandCLIKeepsWideTable(t *testing.T) {
	c, out := cmdCtxDB(t, "cli:t")
	rows := seedUsage(t, c)
	run(t, c, "/usage")
	if want := "📊 **Usage: today · all chats**\n" + obs.FormatUsage(rows) + "\nRanges: /usage today|7d|30d|all|session\n"; out.String() != want || !strings.Contains(want, "tok/s") {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
}

// The ranges of /usage, without session, must be the ranges of obs, so that a new range goes
// into both lists.
func TestUsageRangesMatchObs(t *testing.T) {
	var args []string
	for _, u := range usageRanges {
		if u.arg != "session" {
			args = append(args, u.arg)
		}
	}
	if !reflect.DeepEqual(args, obs.UsageRanges) {
		t.Fatal(args, obs.UsageRanges)
	}
}

func TestUsageCommandCLIRangesLine(t *testing.T) {
	c, out := cmdCtxDB(t, "cli:t")
	run(t, c, "/usage all")
	want := "📊 **Usage: all time · all chats**\nNo model calls in this range.\nRanges: /usage today|7d|30d|all|session\n"
	if out.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
}

func TestUsageCommandNoAgent(t *testing.T) {
	c, out := cmdCtx(t, "cli:t")
	c.Deps.Agent = nil
	run(t, c, "/usage")
	if out.String() != "📊 **Usage is not available**\n" {
		t.Fatalf("%q", out)
	}
}

// seedTurns appends n user and assistant pairs to the session.
func seedTurns(t *testing.T, st *sessions.Store, id string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		for _, role := range []provider.Role{provider.RoleUser, provider.RoleAssistant} {
			if _, err := st.Append(context.Background(), id, provider.Message{Role: role, Content: string(role) + " " + strings.Repeat("x", 20)}, sessions.MessageMeta{}); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestNewStartsBackgroundReviewOfOldSession(t *testing.T) {
	ctx := context.Background()
	c, out := cmdCtxDB(t, "cli:t")
	m, err := memory.Open(t.TempDir(), 2200, 1375, 1000)
	if err != nil {
		t.Fatal(err)
	}
	c.Deps.Agent.Tools.Register(tools.MemoryTool{Store: m})
	fp := c.Deps.Agent.Chains.Raw["primary"].(*fakeProv)
	fp.delay = 300 * time.Millisecond
	// app sets this hook in production. cmdNew has no fallback to the agent.
	c.Deps.BeforeNew = c.Deps.Agent.ReviewBeforeNew
	run(t, c, "/new")
	old := c.Session
	seedTurns(t, c.Deps.Store, old.ID, 6)
	start := time.Now()
	run(t, c, "/new")
	if time.Since(start) > 200*time.Millisecond || !strings.Contains(out.String(), "✨ Starting new session.") {
		t.Fatal("the reply must not wait for the review:", time.Since(start), out)
	}
	// The review runs in the background over the old session. With no skill_manage, it is
	// a memory review.
	var review string
	waitFor(t, func() bool {
		var n int
		row := c.Deps.Agent.DB.QueryRowContext(ctx, `SELECT id, (SELECT COUNT(*) FROM messages WHERE session_id = s.id)
			FROM sessions s WHERE parent_id = ? AND kind = 'review'`, old.ID)
		return row.Scan(&review, &n) == nil && n >= 2
	})
	texts := fp.lastUserTexts()
	if len(texts) != 1 || !strings.HasPrefix(texts[0], agent.MemoryReviewPrompt) {
		t.Fatal(texts)
	}
}

func TestNewReviewNeedsSixUserTurns(t *testing.T) {
	c, _ := cmdCtxDB(t, "cli:t")
	m, err := memory.Open(t.TempDir(), 2200, 1375, 1000)
	if err != nil {
		t.Fatal(err)
	}
	c.Deps.Agent.Tools.Register(tools.MemoryTool{Store: m})
	run(t, c, "/new")
	seedTurns(t, c.Deps.Store, c.Session.ID, 5)
	run(t, c, "/new")
	time.Sleep(50 * time.Millisecond)
	if n := len(c.Deps.Agent.Chains.Raw["primary"].(*fakeProv).lastUserTexts()); n != 0 {
		t.Fatal("5 user turns must not start a review:", n)
	}
}

// compactView returns the stored view of the session with the compaction in use applied.
func compactView(ctx context.Context, c *ctxmgr.Compactor, id string) ([]ctxmgr.StoredView, error) {
	stored, err := c.Store.Messages(ctx, id)
	if err != nil {
		return nil, err
	}
	sel, err := ctxmgr.SelectCompaction(ctx, c.DB, id, stored, 0, 0)
	if err != nil {
		return nil, err
	}
	return ctxmgr.BuildStoredView(stored, sel.Comps), nil
}

func TestCompactCommand(t *testing.T) {
	c, out := cmdCtxDB(t, "cli:t")
	run(t, c, "/compact")
	if out.String() != "🗜 **Compaction is not available**\n" {
		t.Fatal(out)
	}
	c.Deps.Agent.Compactor = &ctxmgr.Compactor{Store: c.Deps.Store, DB: c.Deps.Agent.DB, Cfg: c.Deps.Cfg.Context}
	out.Reset()
	run(t, c, "/new")
	run(t, c, "/compact")
	if !strings.Contains(out.String(), "🗜 **Nothing to compact**\nThis session is still short.\n") {
		t.Fatal(out)
	}
	seedTurns(t, c.Deps.Store, c.Session.ID, 15)
	before, err := compactView(context.Background(), c.Deps.Agent.Compactor, c.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	c.Deps.Agent.Chains.Raw["primary"].(*fakeProv).script = []step{{text: "## Goal\nok\n## Active State\nok\n## Critical Context\nok"}}
	out.Reset()
	run(t, c, "/compact")
	after, err := compactView(context.Background(), c.Deps.Agent.Compactor, c.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("🗜 **Compacted**\n7 messages → 1 summary. Context: ~%s → ~%s tokens. The session keeps the context.\n",
		obs.HumanTokens(ctxmgr.ViewSize(0, 0, 0, before)), obs.HumanTokens(ctxmgr.ViewSize(0, 0, 0, after)))
	if out.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
}

func TestReloadMCPCommand(t *testing.T) {
	c, out := cmdCtx(t, "cli:t")
	defer Register(ReloadMCPCommand(nil))
	run(t, c, "/reload-mcp")
	if out.String() != "🔌 **No MCP servers**\nAdd a server under `mcp.servers` in config.yaml.\n" {
		t.Fatal(out)
	}
	m := &mcp.Manager{CacheDir: t.TempDir()}
	if err := m.Init(context.Background(), c.Deps.Agent.Tools); err != nil {
		t.Fatal(err)
	}
	Register(ReloadMCPCommand(m))
	out.Reset()
	run(t, c, "/reload-mcp")
	want := "🔌 **MCP servers reloaded**\nNo MCP servers are enabled.\n" +
		"_The changes apply from your next message. That message does not use the prompt cache._\n"
	if out.String() != want || m.Generation() != 1 {
		t.Fatalf("%q %d", out, m.Generation())
	}

	// A filter hides tools, and the reply counts them.
	s := config.DefaultMCPServer()
	s.Command = []string{"/nonexistent/tether-mcp-test-server"}
	s.ConnectTimeoutS = 5
	s.Tools.Exclude = []string{"old_*", "gone"}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gh.json"), []byte(`{"server":"gh","tools":[{"name":"search"},{"name":"old_list"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	m2 := &mcp.Manager{Servers: map[string]config.MCPServer{"gh": s}, CacheDir: dir}
	if err := m2.Init(context.Background(), c.Deps.Agent.Tools); err != nil {
		t.Fatal(err)
	}
	Register(ReloadMCPCommand(m2))
	out.Reset()
	run(t, c, "/reload-mcp")
	for _, line := range []string{
		"• gh: 1 tool hidden by tools.include or tools.exclude\n",
		"⚠️ gh: tools.exclude entry \"gone\" matches no tool\n",
	} {
		if !strings.Contains(out.String(), line) {
			t.Fatalf("no line %q in:\n%s", line, out)
		}
	}
}

func TestReloadMCPReplyHintTools(t *testing.T) {
	const last = "_The changes apply from your next message. That message does not use the prompt cache._"
	twelve := []string{"t01", "t02", "t03", "t04", "t05", "t06", "t07", "t08", "t09", "t10", "t11", "t12"}
	res := mcp.ReloadResult{Reloaded: []string{"fs", "my_gh", "notes"}, Servers: 3, Tools: 20,
		Hidden:    map[string]int{"fs": 1},
		HintTools: map[string][]string{"notes": twelve, "fs": {"summarize"}, "my_gh": {"render_*page*", "sum_up"}},
		Warnings:  []string{`fs: tools.exclude entry "old" matches no tool`}}
	got := reloadMCPReply(res, nil)
	want := "🔌 **MCP servers reloaded**\n" +
		"• Reloaded: fs, my\\_gh, notes\n" +
		"20 tools from 3 servers.\n" +
		"• fs: 1 tool hidden by tools.include or tools.exclude\n" +
		"• fs: 1 tool is read-class only from the hint of the server: summarize\n" +
		"• my\\_gh: 2 tools are read-class only from the hint of the server: render\\_\\*page\\*, sum\\_up\n" +
		"• notes: 12 tools are read-class only from the hint of the server: " +
		"t01, t02, t03, t04, t05, t06, t07, t08, t09, t10, and 2 more\n" +
		"⚠️ fs: tools.exclude entry \"old\" matches no tool\n" +
		last
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	// A server with an empty list gets no line.
	got = reloadMCPReply(mcp.ReloadResult{Reloaded: []string{"gh"}, Servers: 1, Tools: 1,
		HintTools: map[string][]string{"gh": nil}}, nil)
	if want := "🔌 **MCP servers reloaded**\n• Reloaded: gh\n1 tool from 1 server.\n" + last; got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestReloadMCPReply(t *testing.T) {
	const last = "_The changes apply from your next message. That message does not use the prompt cache._"
	got := reloadMCPReply(mcp.ReloadResult{Reloaded: []string{"github"}, Added: []string{"notion"}, Servers: 2, Tools: 14}, nil)
	want := "🔌 **MCP servers reloaded**\n• Reloaded: github\n• Added: notion\n14 tools from 2 servers.\n" + last
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	res := mcp.ReloadResult{Reloaded: []string{"fs", "gh"}, Added: []string{"web"}, Removed: []string{"old"},
		Servers: 3, Tools: 7, Skipped: []string{"mcp_gh_read_file"}}
	got = reloadMCPReply(res, errors.New("mcp web: connection refused"))
	want = "🔌 **MCP servers reloaded**\n" +
		"• Reloaded: fs, gh\n" +
		"• Added: web\n" +
		"• Removed: old\n" +
		"7 tools from 3 servers.\n" +
		"• Not added, because another tool has the same name: mcp\\_gh\\_read\\_file\n" +
		"⚠️ Some servers did not reload. They keep their last tool lists: mcp web: connection refused\n" +
		last
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	got = reloadMCPReply(mcp.ReloadResult{}, fmt.Errorf("%w: bad yaml", mcp.ErrServerList))
	if got != "⚠️ **MCP reload failed**\nmcp: cannot read the server list: bad yaml\nThe MCP tools did not change." {
		t.Fatal(got)
	}
	got = reloadMCPReply(mcp.ReloadResult{Removed: []string{"gh"}}, nil)
	want = "🔌 **MCP servers reloaded**\n• Removed: gh\nNo MCP servers are enabled.\n" + last
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	got = reloadMCPReply(mcp.ReloadResult{Reloaded: []string{"gh"}, Servers: 1, Tools: 1}, nil)
	want = "🔌 **MCP servers reloaded**\n• Reloaded: gh\n1 tool from 1 server.\n" + last
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	res = mcp.ReloadResult{Reloaded: []string{"my_gh"}, Servers: 1, Tools: 3, Skipped: []string{"mcp_x"},
		Hidden:   map[string]int{"my_gh": 2, "fs": 1},
		Warnings: []string{`my_gh: tools.exclude entry "old_*" matches no tool`, `my_gh: tools.class entry "create_refund" is ignored, because the tool is human-only`}}
	got = reloadMCPReply(res, errors.New("mcp web: connection refused"))
	want = "🔌 **MCP servers reloaded**\n" +
		"• Reloaded: my\\_gh\n" +
		"3 tools from 1 server.\n" +
		"• Not added, because another tool has the same name: mcp\\_x\n" +
		"• fs: 1 tool hidden by tools.include or tools.exclude\n" +
		"• my\\_gh: 2 tools hidden by tools.include or tools.exclude\n" +
		"⚠️ my\\_gh: tools.exclude entry \"old\\_\\*\" matches no tool\n" +
		"⚠️ my\\_gh: tools.class entry \"create\\_refund\" is ignored, because the tool is human-only\n" +
		"⚠️ Some servers did not reload. They keep their last tool lists: mcp web: connection refused\n" +
		last
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestHelpTelegram(t *testing.T) {
	c, sent := interactiveCtx(t)
	want := "📖 **Commands**\n\n**Sessions**\n/new · start a new session\n/sessions · see and resume sessions\n" +
		"/rename · change the title\n/fork · copy this session\n/archive · hide this session\n/delete · delete a session\n\n" +
		"**This session**\n/model · change the model\n/effort · change the reasoning effort\n/prompt · change the prompt\n/compact · make the context shorter\n" +
		"/usage · see tokens and cost\n/trace · see the time and cost of a turn\n/rollback · undo the file changes of a turn\n\n**The current task**\n/stop · stop it\n/steer · send it a note\n/now · run your waiting message now\n/wait · see or stop the wait for a limit\n" +
		"/goal · keep working toward a goal\n/todo · see the task list\n" +
		"/approve · /deny · answer an approval\n\n**Memory and skills**\n/memory · see and change the memory\n/skills · see stale and archived skills\n\n**Setup**\n/sethome · send cron results to this chat\n/jobs · see and control the cron jobs\n/brief · see what needs you\n/approvals · see and remove the Always answers\n/approvals log [all] · see the approval decisions\n/mode · set the approval mode of this chat or topic\n/secrets · see and save the bound secrets\n/reload_mcp · reload the MCP servers\n/doctor · check the install\n/restart · restart the gateway"
	run(t, c, "/help")
	if r := lastSent(t, sent); r.Text != want || r.Buttons != nil {
		t.Fatalf("got:\n%s", r.Text)
	}
	if cmd := Commands()["help"]; !cmd.WhileBusy || cmd.Help != "Show all commands: /help [skills]" {
		t.Fatalf("%+v", cmd)
	}
}

func TestHelpCLI(t *testing.T) {
	c, out := cmdCtx(t, "cli:t")
	run(t, c, "/help")
	want := "📖 **Commands**\n\n**Sessions**\n/new · start a new session\n/sessions · see and resume sessions\n" +
		"/rename · change the title\n/fork · copy this session\n/archive · hide this session\n/delete · delete a session\n\n" +
		"**This session**\n/model · change the model\n/effort · change the reasoning effort\n/prompt · change the prompt\n/compact · make the context shorter\n" +
		"/usage · see tokens and cost\n/trace · see the time and cost of a turn\n/rollback · undo the file changes of a turn\n\n**The current task**\n/stop · stop it\n/steer · send it a note\n/now · run your waiting message now\n/wait · see or stop the wait for a limit\n" +
		"/goal · keep working toward a goal\n/todo · see the task list\n\n" +
		"**Memory and skills**\n/memory · see and change the memory\n/skills · see stale and archived skills\n\n" +
		"**Setup**\n/jobs · see and control the cron jobs\n/brief · see what needs you\n/approvals · see and remove the Always answers\n/approvals log [all] · see the approval decisions\n/mode · set the approval mode of this chat\n/secrets · see and save the bound secrets\n/reload-mcp · reload the MCP servers\n/exit · leave the chat\n"
	if out.String() != want {
		t.Fatalf("got:\n%s", out)
	}
	if strings.Contains(out.String(), "/approve ·") || strings.Contains(out.String(), "/sethome") {
		t.Fatal(out)
	}
}

func TestDeleteCallsAfterDeleteHook(t *testing.T) {
	c, _ := cmdCtx(t, "cli:t")
	var got []string
	c.Deps.AfterDelete = func(id string) { got = append(got, id) }
	run(t, c, "/new")
	id := c.Session.ID
	run(t, c, "/delete "+id+" "+confirmWord)
	if len(got) != 1 || got[0] != id {
		t.Fatal(got)
	}
	// A refused delete does not call the hook.
	run(t, c, "/delete nope "+confirmWord)
	if len(got) != 1 {
		t.Fatal(got)
	}
}

// interactiveCtx returns a command context for telegram:dm:1 that records each sent Reply.
func interactiveCtx(t *testing.T) (*CommandCtx, *[]Reply) {
	t.Helper()
	c, _ := cmdCtxDB(t, "telegram:dm:1")
	c.Source = "telegram"
	var sent []Reply
	c.Send = func(r Reply) { sent = append(sent, r) }
	return c, &sent
}

// setNow fixes the clock of the commands at now for the test.
func setNow(t *testing.T, now time.Time) {
	t.Helper()
	old := nowFunc
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = old })
}

// lastSent returns the last Reply in sent.
func lastSent(t *testing.T, sent *[]Reply) Reply {
	t.Helper()
	if len(*sent) == 0 {
		t.Fatal("no reply")
	}
	return (*sent)[len(*sent)-1]
}

// titled creates a session of the key of c with the title and n messages.
func titled(t *testing.T, c *CommandCtx, title string, n int) *sessions.Session {
	t.Helper()
	ctx := context.Background()
	s, err := c.Deps.Store.Create(ctx, sessions.Session{Key: c.Key, Title: title})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		if _, err := c.Deps.Store.Append(ctx, s.ID, provider.Message{Role: provider.RoleUser, Content: "x"}, sessions.MessageMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func TestSessionsCommandUsesList(t *testing.T) {
	c, sent := interactiveCtx(t)
	setNow(t, time.Now())
	titled(t, c, "One", 0)
	titled(t, c, "Two", 0)
	run(t, c, "/sessions")
	if r := lastSent(t, sent); !strings.HasPrefix(r.Text, "📋 **Your sessions** · 1–2 of 2\n") {
		t.Fatalf("got:\n%s", r.Text)
	}
	run(t, c, "/sessions archived")
	if r := lastSent(t, sent); r.Text != "🗄 **No archived sessions**" {
		t.Fatalf("got:\n%s", r.Text)
	}
	run(t, c, "/sessions 2")
	if r := lastSent(t, sent); !r.Edit || !strings.HasPrefix(r.Text, "📋 **Your sessions** · 1–2 of 2\n") {
		t.Fatalf("%+v", r)
	}
}

func TestResumeByIDReply(t *testing.T) {
	c, sent := interactiveCtx(t)
	now := time.Date(2026, 10, 28, 22, 0, 0, 0, time.Local)
	setNow(t, now)
	s := titled(t, c, "Docker cleanup", 15)
	setLastActive(t, c, s, time.Date(2026, 10, 28, 21, 40, 0, 0, time.Local))
	run(t, c, "/resume "+s.ID)
	r := lastSent(t, sent)
	if want := "↩️ **Back to \"Docker cleanup\"**\n15 messages. Last message today at 21:40."; r.Text != want || r.Buttons != nil {
		t.Fatalf("got:\n%s", r.Text)
	}
	if active(t, c) != s.ID || c.Session.ID != s.ID {
		t.Fatal("resume must set the active session")
	}

	one := titled(t, c, "", 1)
	setLastActive(t, c, one, time.Date(2025, 10, 12, 9, 5, 0, 0, time.Local))
	run(t, c, "/resume "+one.ID)
	if r := lastSent(t, sent); r.Text != "↩️ **Back to \"New session\"**\n1 message. Last message Oct 12, 2025 at 09:05." {
		t.Fatalf("got:\n%s", r.Text)
	}
	empty := titled(t, c, "a_b", 0)
	run(t, c, "/resume "+empty.ID)
	if r := lastSent(t, sent); r.Text != "↩️ **Back to \"a\\_b\"**\nNo messages yet." {
		t.Fatalf("got:\n%s", r.Text)
	}
}

func TestResumeClearsArchive(t *testing.T) {
	ctx := context.Background()
	c, sent := interactiveCtx(t)
	s := titled(t, c, "Plan the Bali trip", 2)
	if err := c.Deps.Store.Archive(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	run(t, c, "/resume "+s.ID)
	if got, _ := c.Deps.Store.Get(ctx, s.ID); got.Archived || c.Session.Archived {
		t.Fatal("resume must clear the archive flag")
	}
	if r := lastSent(t, sent); !strings.HasPrefix(r.Text, "↩️ **Back to \"Plan the Bali trip\"**\n") {
		t.Fatalf("got:\n%s", r.Text)
	}
}

func TestResumeDeletedSessionNotFound(t *testing.T) {
	ctx := context.Background()
	c, sent := interactiveCtx(t)
	s := titled(t, c, "Gone", 0)
	if err := c.Deps.Store.Delete(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	run(t, c, "/resume "+s.ID)
	want := "⚠️ **Session not found**\nThis chat has no session `" + s.ID + "`. Send /sessions to see your sessions."
	if r := lastSent(t, sent); r.Text != want {
		t.Fatalf("got:\n%s", r.Text)
	}
}

func TestResumeNoArgShowsResumeList(t *testing.T) {
	c, sent := interactiveCtx(t)
	titled(t, c, "Plan the Bali trip", 0)
	titled(t, c, "Fix nginx config", 0)
	run(t, c, "/resume")
	if r := lastSent(t, sent); !strings.HasPrefix(r.Text, "↩️ **Resume a session** · ") {
		t.Fatalf("got:\n%s", r.Text)
	}
	run(t, c, "/resume bali")
	if r := lastSent(t, sent); !strings.HasPrefix(r.Text, "↩️ **Sessions with \"bali\"** · 1 found\n") {
		t.Fatalf("got:\n%s", r.Text)
	}
}

func TestDeleteNoArgShowsDeleteList(t *testing.T) {
	c, sent := interactiveCtx(t)
	titled(t, c, "Fix nginx config", 0)
	run(t, c, "/delete")
	if r := lastSent(t, sent); !strings.HasPrefix(r.Text, "🗑 **Delete a session** · ") {
		t.Fatalf("got:\n%s", r.Text)
	}
	run(t, c, "/delete nginx")
	if r := lastSent(t, sent); !strings.HasPrefix(r.Text, "🗑 **Sessions with \"nginx\"** · 1 found\n") {
		t.Fatalf("got:\n%s", r.Text)
	}
}

func TestDeleteAsksWithButtons(t *testing.T) {
	c, sent := interactiveCtx(t)
	s := titled(t, c, "Fix nginx config", 12)
	run(t, c, "/delete "+s.ID)
	r := lastSent(t, sent)
	if want := "🗑 **Delete \"Fix nginx config\"?**\nThis deletes 12 messages. You cannot undo this."; r.Text != want || r.Edit {
		t.Fatalf("got:\n%s", r.Text)
	}
	want := [][]Button{{{Text: "🗑 Delete", Data: "/delete " + s.ID + " confirm"}, {Text: "Cancel", Data: "cancel"}}}
	if !reflect.DeepEqual(r.Buttons, want) {
		t.Fatalf("%+v", r.Buttons)
	}
	if _, err := c.Deps.Store.Get(context.Background(), s.ID); err != nil {
		t.Fatal("the question must not delete")
	}
}

func TestDeleteConfirmEditsMessage(t *testing.T) {
	c, sent := interactiveCtx(t)
	s := titled(t, c, "Fix nginx config", 12)
	run(t, c, "/delete "+s.ID+" confirm")
	r := lastSent(t, sent)
	if r.Text != "🗑 **Deleted \"Fix nginx config\"**" || !r.Edit || r.Buttons != nil {
		t.Fatalf("%+v", r)
	}
	if _, err := c.Deps.Store.Get(context.Background(), s.ID); err == nil {
		t.Fatal("not deleted")
	}
	// A tap after the delete gets the not-found reply.
	run(t, c, "/delete "+s.ID+" confirm")
	if r := lastSent(t, sent); !strings.HasPrefix(r.Text, "⚠️ **Session not found**\n") {
		t.Fatalf("got:\n%s", r.Text)
	}
}

func TestDeleteCLIConfirmQuestion(t *testing.T) {
	c, out := cmdCtxDB(t, "cli:t")
	s := titled(t, c, "Fix nginx config", 12)
	var prompt string
	c.Confirm = func(p string) bool { prompt = p; return false }
	run(t, c, "/delete "+s.ID)
	if prompt != "Delete \"Fix nginx config\"? This deletes 12 messages. You cannot undo this." {
		t.Fatal(prompt)
	}
	if out.String() != "Not deleted.\n" {
		t.Fatalf("%q", out)
	}
	c.Confirm = func(string) bool { return true }
	out.Reset()
	run(t, c, "/delete "+s.ID)
	if out.String() != "🗑 **Deleted \"Fix nginx config\"**\n" {
		t.Fatalf("%q", out)
	}
}

func TestDeleteOtherKeyRefusedWithConfirm(t *testing.T) {
	ctx := context.Background()
	c, sent := interactiveCtx(t)
	other, _ := c.Deps.Store.Create(ctx, sessions.Session{Key: "telegram:dm:9"})
	run(t, c, "/delete "+other.ID+" confirm")
	if r := lastSent(t, sent); !strings.HasPrefix(r.Text, "⚠️ **Session not found**\n") {
		t.Fatalf("got:\n%s", r.Text)
	}
	if _, err := c.Deps.Store.Get(ctx, other.ID); err != nil {
		t.Fatal("the session of another key must stay")
	}
}

func TestArchiveReplyHasUndo(t *testing.T) {
	c, sent := interactiveCtx(t)
	s := titled(t, c, "Plan the Bali trip", 0)
	c.Session = s
	run(t, c, "/archive")
	r := lastSent(t, sent)
	if r.Text != "🗄 **Archived \"Plan the Bali trip\"**\nThe session list does not show it now." {
		t.Fatalf("got:\n%s", r.Text)
	}
	want := [][]Button{{{Text: "↩️ Undo", Data: "/resume " + s.ID}, {Text: "🆕 New session", Data: "/new"}}}
	if !reflect.DeepEqual(r.Buttons, want) {
		t.Fatalf("%+v", r.Buttons)
	}
	// The Undo button takes the session out of the archive.
	run(t, c, r.Buttons[0][0].Data)
	if r := lastSent(t, sent); !strings.HasPrefix(r.Text, "↩️ **Back to \"Plan the Bali trip\"**\n") {
		t.Fatalf("got:\n%s", r.Text)
	}
	if got, _ := c.Deps.Store.Get(context.Background(), s.ID); got.Archived {
		t.Fatal("Undo must clear the archive flag")
	}
}

func TestArchiveCLIUndoHint(t *testing.T) {
	c, out := cmdCtxDB(t, "cli:t")
	s := titled(t, c, "Plan the Bali trip", 0)
	c.Session = s
	run(t, c, "/archive")
	want := "🗄 **Archived \"Plan the Bali trip\"**\nThe session list does not show it now.\nSend /resume " + s.ID + " to undo.\n"
	if out.String() != want {
		t.Fatalf("got:\n%s", out)
	}
}

func TestForkReply(t *testing.T) {
	c, sent := interactiveCtx(t)
	s := titled(t, c, "Plan the Bali trip", 1)
	c.Session = s
	run(t, c, "/fork Bali plan B")
	r := lastSent(t, sent)
	if r.Text != "🍴 **Copied to \"Bali plan B\"**\nYou are in the copy now. \"Plan the Bali trip\" did not change." {
		t.Fatalf("got:\n%s", r.Text)
	}
	want := [][]Button{{{Text: "↩️ Back to \"Plan the Bali trip\"", Data: "/resume " + s.ID}}}
	if !reflect.DeepEqual(r.Buttons, want) {
		t.Fatalf("%+v", r.Buttons)
	}
	c.Session = s
	run(t, c, "/fork")
	if r := lastSent(t, sent); !strings.HasPrefix(r.Text, "🍴 **Copied to \"Plan the Bali trip (fork)\"**\n") {
		t.Fatalf("got:\n%s", r.Text)
	}
}

func TestRenameReplies(t *testing.T) {
	c, sent := interactiveCtx(t)
	c.Session = titled(t, c, "Plan the Bali trip", 0)
	run(t, c, "/rename")
	if r := lastSent(t, sent); r.Text != "✏️ **Title: Plan the Bali trip**\nTo change it, send `/rename <new title>`." {
		t.Fatalf("got:\n%s", r.Text)
	}
	c.Session = titled(t, c, "", 0)
	run(t, c, "/rename")
	if r := lastSent(t, sent); r.Text != "✏️ **Title: none**\nTo change it, send `/rename <new title>`." {
		t.Fatalf("got:\n%s", r.Text)
	}
	// With no session, /rename shows the usage and does not create a session.
	c.Session = nil
	run(t, c, "/rename")
	if r := lastSent(t, sent); r.Text != "✏️ **Title: none**\nTo change it, send `/rename <new title>`." || c.Session != nil {
		t.Fatalf("got:\n%s\nsession %+v", r.Text, c.Session)
	}
	if list, total, err := c.store().ListPage(context.Background(), c.Key, sessions.ListQuery{}); err != nil || total != 2 {
		t.Fatalf("%+v %d %v", list, total, err)
	}
	c.Session = titled(t, c, "", 0)
	run(t, c, "/rename Trip   budget")
	if r := lastSent(t, sent); r.Text != "✏️ **Renamed to \"Trip budget\"**" {
		t.Fatalf("got:\n%s", r.Text)
	}
	run(t, c, "/rename my_project")
	if r := lastSent(t, sent); r.Text != "✏️ **Renamed to \"my\\_project\"**" {
		t.Fatalf("got:\n%s", r.Text)
	}
}

// modelProv is fakeProv with another model name.
type modelProv struct {
	*fakeProv
	model string
}

func (m modelProv) Model() string { return m.model }

// fixTip makes pickTip return tip for the test.
func fixTip(t *testing.T, tip string) {
	t.Helper()
	old := pickTip
	pickTip = func(string) string { return tip }
	t.Cleanup(func() { pickTip = old })
}

func TestNewReplyTipOfChannel(t *testing.T) {
	old := pickTip
	t.Cleanup(func() { pickTip = old })
	pickTip = func(channel string) string { return channel }
	c, sent := interactiveCtx(t)
	run(t, c, "/new")
	if got := lastSent(t, sent).Text; !strings.HasSuffix(got, "💡 Tip: telegram") {
		t.Fatal(got)
	}
	// The CLI gets the tips of the CLI.
	c.Send, c.Source = nil, "cli"
	if got := c.channel(); got != "cli" {
		t.Fatal(got)
	}
	if got := newReply(&Deps{}, "cli"); !strings.HasSuffix(got, "💡 Tip: cli") {
		t.Fatal(got)
	}
}

func TestNewReplyFormat(t *testing.T) {
	fixTip(t, "T")
	c, sent := interactiveCtx(t)
	pc := c.Deps.Cfg.Providers["primary"]
	pc.ContextWindow = 200000
	c.Deps.Cfg.Providers["primary"] = pc
	setProviders(c, map[string]provider.Provider{"primary": modelProv{fakeProv: &fakeProv{}, model: "anthropic/claude-sonnet-5"}})
	want := "✨ Starting new session.\nSend a message to begin.\n\nModel: anthropic/claude-sonnet-5\nContext: 200K tokens\n\n💡 Tip: T"
	for _, cmd := range []string{"/new", "/reset"} {
		run(t, c, cmd)
		if r := lastSent(t, sent); r.Text != want || r.Buttons != nil || r.Edit {
			t.Fatalf("%s: got:\n%s", cmd, r.Text)
		}
	}
	// With no agent, the reply has no model and no context lines.
	c.Deps.Agent = nil
	c.Deps.BeforeNew = func(context.Context, *sessions.Session) {}
	run(t, c, "/new")
	if r := lastSent(t, sent); r.Text != "✨ Starting new session.\nSend a message to begin.\n\n💡 Tip: T" {
		t.Fatalf("got:\n%s", r.Text)
	}
}

// deadProv is a primary provider that fails each call before the first byte.
type deadProv struct{ *fakeProv }

func (deadProv) Model() string { return "glm-5.3" }
func (deadProv) Stream(context.Context, provider.Request) (<-chan provider.Event, error) {
	return nil, fmt.Errorf("%w: %w", &provider.HTTPStatusError{Code: 503}, provider.ErrBeforeFirstByte)
}

// deadModelProv is a deadProv with another model name.
type deadModelProv struct {
	deadProv
	model string
}

func (d deadModelProv) Model() string { return d.model }

// serveFromFallback makes the primary entry of c fail, so the entry "fallback" serves. The
// entry "fallback" is in the set of the agent, but not in the entries of the commands.
func serveFromFallback(t *testing.T, c *CommandCtx) {
	t.Helper()
	raw := make(map[string]provider.Provider, len(c.Deps.Providers)+1)
	maps.Copy(raw, c.Deps.Providers)
	c.Deps.Providers["primary"] = deadProv{&fakeProv{}}
	raw["primary"] = c.Deps.Providers["primary"]
	raw["fallback"] = namedProv{fakeProv: &fakeProv{}, name: "fallback", model: "deepseek/deepseek-v4.1-flash-1017"}
	c.Deps.Cfg.Agent.Fallback = []string{"fallback"}
	set := provider.NewSet(c.Deps.Agent.Cfg, raw)
	c.Deps.Agent.Chains = set
	failPrimary(t, set)
}

// setProviders rebuilds the provider set of the agent of c over raw, and gives raw to the
// commands. A set copies the config values at build, so call it after each change of them.
func setProviders(c *CommandCtx, raw map[string]provider.Provider) *provider.Set {
	c.Deps.Providers = raw
	set := provider.NewSet(c.Deps.Agent.Cfg, raw)
	c.Deps.Agent.Chains = set
	return set
}

// rebuildSet builds the provider set again over the entries of c.Deps.Providers.
func rebuildSet(c *CommandCtx) { setProviders(c, c.Deps.Providers) }

// failPrimary records one failure of the primary entry (a primary entry that fails) in the Health of the
// set, so the fallback entry serves. A chain of the primary alone takes the failure, and the
// clock of the gateway moves to 2 minutes after it, as in the old fixed state.
func failPrimary(t *testing.T, set *provider.Set) {
	t.Helper()
	set.Health.Sleep = func(context.Context, time.Duration) error { return nil }
	c := provider.NewChain([]provider.ChainEntry{{Name: "primary", P: set.Raw["primary"]}}, set.Health, slog.New(slog.DiscardHandler))
	if ch, err := c.Stream(context.Background(), provider.Request{}); err == nil {
		for range ch {
		}
	}
	setNow(t, set.Default.FallbackStatus().FailedAt.Add(2*time.Minute))
}

// namedProv is a provider with the config entry name and the model.
type namedProv struct {
	*fakeProv
	name, model string
}

func (n namedProv) Name() string  { return n.name }
func (n namedProv) Model() string { return n.model }

// fallbackNow is the fixed clock of the fallback tests.
var fallbackNow = time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)

// activeStatus returns a fallback state where glm-5.3 failed 2 minutes before fallbackNow.
func activeStatus() provider.FallbackStatus {
	return provider.FallbackStatus{Active: true, FirstName: "primary", PrimaryModel: "glm-5.3", FallbackName: "fallback",
		FallbackModel: "deepseek/deepseek-v4.1-flash-1017", FailedAt: fallbackNow.Add(-2 * time.Minute), Cause: "HTTP 503"}
}

// fallbackWarningText is the warning for activeStatus at fallbackNow.
const fallbackWarningText = "⚠️ The primary model glm-5.3 failed 2 min ago (HTTP 503). " +
	"Calls go to fallback until the primary answers again."

func TestNewReplyFallback(t *testing.T) {
	fixTip(t, "T")
	c, sent := interactiveCtx(t)
	pc := c.Deps.Cfg.Providers["fallback"]
	pc.ContextWindow = 64000
	c.Deps.Cfg.Providers["fallback"] = pc
	set := setProviders(c, map[string]provider.Provider{
		"primary":  deadProv{&fakeProv{}},
		"fallback": namedProv{fakeProv: &fakeProv{}, name: "fallback", model: "deepseek/deepseek-v4.1-flash-1017"},
	})
	failPrimary(t, set)
	want := "✨ Starting new session.\nSend a message to begin.\n\n" +
		"Model: deepseek/deepseek-v4.1-flash-1017 (fallback)\nContext: 64K tokens\n" +
		fallbackWarningText + "\n\n" +
		"💡 Tip: T"
	run(t, c, "/new")
	if r := lastSent(t, sent); r.Text != want {
		t.Fatalf("got:\n%s", r.Text)
	}
}

func TestNewReplyEscapesModel(t *testing.T) {
	fixTip(t, "T")
	setNow(t, fallbackNow)
	c, sent := interactiveCtx(t)
	setProviders(c, map[string]provider.Provider{"primary": modelProv{fakeProv: &fakeProv{}, model: "glm_5*3"}})
	run(t, c, "/new")
	if r := lastSent(t, sent); !strings.Contains(r.Text, "Model: glm\\_5\\*3\n") {
		t.Fatalf("got:\n%s", r.Text)
	}
	set := setProviders(c, map[string]provider.Provider{
		"primary":  deadModelProv{deadProv{&fakeProv{}}, "glm_5"},
		"fallback": namedProv{fakeProv: &fakeProv{}, name: "fallback", model: "deepseek/deepseek-v4.1-flash-1017"},
	})
	failPrimary(t, set)
	run(t, c, "/new")
	if r := lastSent(t, sent); !strings.Contains(r.Text, "primary model glm\\_5 failed") {
		t.Fatalf("got:\n%s", r.Text)
	}
}

func TestFallbackWarningInactive(t *testing.T) {
	if got := fallbackWarning(provider.FallbackStatus{}, fallbackNow); got != "" {
		t.Fatalf("got %q", got)
	}
	if got := fallbackWarning(activeStatus(), fallbackNow); got != fallbackWarningText {
		t.Fatalf("got %q", got)
	}
}

// modelCtx returns an interactive command context with the providers openrouter, primary,
// and zai. The model of primary is anthropic/claude-sonnet-5.
func modelCtx(t *testing.T) (*CommandCtx, *[]Reply) {
	t.Helper()
	c, sent := interactiveCtx(t)
	fp := &fakeProv{}
	prim := modelProv{fakeProv: fp, model: "anthropic/claude-sonnet-5"}
	c.Deps.Cfg.Providers = map[string]config.Provider{
		"openrouter": {Preset: "openrouter"},
		"primary":    {Preset: "openrouter", Model: "anthropic/claude-sonnet-5"},
		"zai":        {Preset: "zai"},
	}
	setProviders(c, map[string]provider.Provider{"openrouter": fp, "primary": prim, "zai": fp})
	return c, sent
}

func TestEntryLabel(t *testing.T) {
	for _, tc := range []struct{ name, preset, want string }{
		{"primary", "openrouter", "primary (OpenRouter)"},
		{"deepseek", "deepseek", "deepseek"},
		{"openrouter-2", "openrouter", "openrouter-2 (OpenRouter)"},
		{"cheap", "", "cheap"},
		{"glm", "zai-coding", "glm (Z.AI Coding Plan)"},
		{"primary", "opencode-go", "primary (OpenCode Go)"},
		{"glm", "zai", "glm (Z.AI Pay as you go)"},
		{"odd", "no-such-preset", "odd"},
	} {
		if got := entryLabel(tc.name, config.Provider{Preset: tc.preset}); got != tc.want {
			t.Errorf("%s/%s: got %q, want %q", tc.name, tc.preset, got, tc.want)
		}
	}
}

// TestPresetNamesHaveNoMarkdown checks that a preset name needs no escape. The /model reply
// adds the label suffix of entryLabel with no EscapeMarkdown.
func TestPresetNamesHaveNoMarkdown(t *testing.T) {
	for _, p := range config.Presets() {
		if strings.ContainsAny(p.Name(), markdownEscapes) {
			t.Errorf("preset %s: the name %q has a Markdown mark", p.ID, p.Name())
		}
	}
}

func TestModelSetReply(t *testing.T) {
	c, _ := modelCtx(t)
	c.Deps.Cfg.Providers["my_box"] = config.Provider{Preset: "openrouter"}
	r := c.modelSetReply("my_box", "glm_4.6")
	if want := "🧠 **Model: my\\_box (OpenRouter)**\n`glm_4.6`\nThis session uses it from the next message."; r.Text != want || !r.Edit {
		t.Fatalf("got:\n%s\n%+v", r.Text, r)
	}
	if want := [][]Button{{{Text: "↺ Use the default", Data: "/model clear"}}}; !reflect.DeepEqual(r.Buttons, want) {
		t.Fatalf("%+v", r.Buttons)
	}
	// A code span cannot hold a backtick, so the model is escaped text.
	if r := c.modelSetReply("primary", "a`b"); r.Text != "🧠 **Model: primary (OpenRouter)**\na\\`b\nThis session uses it from the next message." {
		t.Fatalf("got:\n%s", r.Text)
	}
	if r := c.modelSetReply("primary", ""); r.Text != "🧠 **Model: primary (OpenRouter)**\nThis session uses it from the next message." {
		t.Fatalf("got:\n%s", r.Text)
	}
}

func TestModelShowWithButtons(t *testing.T) {
	c, sent := modelCtx(t)
	run(t, c, "/model")
	r := lastSent(t, sent)
	if want := "🧠 **Model: default**\n`primary` (OpenRouter) · anthropic/claude-sonnet-5\nTap a provider to see its models."; r.Text != want {
		t.Fatalf("got:\n%s", r.Text)
	}
	want := [][]Button{{{Text: "openrouter", Data: "/model openrouter"}, {Text: "✓ primary (OpenRouter)", Data: "/model primary"}}, {{Text: "zai", Data: "/model zai"}}}
	if !reflect.DeepEqual(r.Buttons, want) {
		t.Fatalf("%+v", r.Buttons)
	}
	run(t, c, "/model zai:glm_4.6")
	run(t, c, "/model")
	r = lastSent(t, sent)
	if want := "🧠 **Model: zai:glm\\_4.6**\n`zai` · glm\\_4.6\nTap a provider to see its models."; r.Text != want {
		t.Fatalf("got:\n%s", r.Text)
	}
	if r.Buttons[1][0].Text != "✓ zai" || r.Buttons[0][1].Text != "primary (OpenRouter)" {
		t.Fatalf("%+v", r.Buttons)
	}
}

// fallbackModelCtx returns modelCtx with a primary that calls its fallback now.
func fallbackModelCtx(t *testing.T) (*CommandCtx, *[]Reply) {
	t.Helper()
	c, sent := modelCtx(t)
	serveFromFallback(t, c)
	return c, sent
}

func TestModelShowFallback(t *testing.T) {
	c, sent := fallbackModelCtx(t)
	run(t, c, "/model")
	r := lastSent(t, sent)
	want := "🧠 **Model: default**\n`fallback` · deepseek/deepseek-v4.1-flash-1017\n" + fallbackWarningText + "\nTap a provider to see its models."
	if r.Text != want {
		t.Fatalf("got:\n%s", r.Text)
	}
	want2 := [][]Button{{{Text: "openrouter", Data: "/model openrouter"}, {Text: "✓ primary (OpenRouter)", Data: "/model primary"}}, {{Text: "zai", Data: "/model zai"}}}
	if !reflect.DeepEqual(r.Buttons, want2) {
		t.Fatalf("%+v", r.Buttons)
	}
}

func TestModelShowNoWarningForOtherEntry(t *testing.T) {
	c, sent := fallbackModelCtx(t)
	run(t, c, "/model zai config")
	run(t, c, "/model")
	r := lastSent(t, sent)
	if strings.Contains(r.Text, "⚠️") || !strings.Contains(r.Text, "`zai`") {
		t.Fatalf("got:\n%s", r.Text)
	}
}

func TestModelShowFallbackCLI(t *testing.T) {
	c, out := cmdCtx(t, "cli:t")
	serveFromFallback(t, c)
	run(t, c, "/model")
	want := "🧠 **Model: default**\n`fallback` · deepseek/deepseek-v4.1-flash-1017\n" + fallbackWarningText +
		"\nSend /model <provider> to see its models. The providers are: cheap, primary.\n"
	if out.String() != want {
		t.Fatalf("got:\n%s", out)
	}
}

func TestModelButtonRowsOfTwo(t *testing.T) {
	c, sent := modelCtx(t)
	fp := &fakeProv{}
	for _, n := range []string{"a", "b", "c", "d"} {
		c.Deps.Providers[n] = fp
	}
	rebuildSet(c)
	run(t, c, "/model")
	r := lastSent(t, sent)
	if len(r.Buttons) != 4 || len(r.Buttons[0]) != 2 || len(r.Buttons[3]) != 1 || r.Buttons[3][0].Text != "zai" {
		t.Fatalf("%+v", r.Buttons)
	}
}

func TestModelShowCLI(t *testing.T) {
	c, out := cmdCtx(t, "cli:t")
	run(t, c, "/model")
	want := "🧠 **Model: default**\n`primary` · fake-model\nSend /model <provider> to see its models. The providers are: cheap, primary.\n"
	if out.String() != want {
		t.Fatalf("got:\n%s", out)
	}
}

func TestModelSetAndClear(t *testing.T) {
	c, sent := modelCtx(t)
	run(t, c, "/model zai:glm-4.6")
	r := lastSent(t, sent)
	if r.Text != "🧠 **Model: zai**\n`glm-4.6`\nThis session uses it from the next message." || !r.Edit {
		t.Fatalf("got:\n%s", r.Text)
	}
	if want := [][]Button{{{Text: "↺ Use the default", Data: "/model clear"}}}; !reflect.DeepEqual(r.Buttons, want) {
		t.Fatalf("%+v", r.Buttons)
	}
	if s, _ := c.Deps.Store.Get(context.Background(), c.Session.ID); s.ModelOverride != "zai:glm-4.6" {
		t.Fatal(s.ModelOverride)
	}
	run(t, c, "/model clear")
	r = lastSent(t, sent)
	if r.Text != "🧠 **Model: default**\nThis session uses the default model again." || r.Buttons != nil {
		t.Fatalf("%+v", r)
	}
}

func TestModelErrors(t *testing.T) {
	c, sent := modelCtx(t)
	run(t, c, "/model foo")
	if r := lastSent(t, sent); r.Text != "⚠️ **Unknown provider: foo**\nThe providers are: openrouter, primary, zai." {
		t.Fatalf("got:\n%s", r.Text)
	}
	run(t, c, "/model my_x")
	if r := lastSent(t, sent); r.Text != "⚠️ **Unknown provider: my\\_x**\nThe providers are: openrouter, primary, zai." {
		t.Fatalf("got:\n%s", r.Text)
	}
	run(t, c, "/model zai:")
	if r := lastSent(t, sent); r.Text != "⚠️ **No model after the colon**\nSend /model <provider> or /model <provider>:<model>." {
		t.Fatalf("got:\n%s", r.Text)
	}
	if s, _ := c.Deps.Store.Get(context.Background(), c.Session.ID); s.ModelOverride != "" {
		t.Fatal(s.ModelOverride)
	}
}

func TestPromptReplies(t *testing.T) {
	c, sent := interactiveCtx(t)
	base := "📝 **Prompt: base prompt**\nTo replace it in this session, send `/prompt set <text>`."
	for _, cmd := range []string{"/prompt", "/prompt show"} {
		run(t, c, cmd)
		if r := lastSent(t, sent); r.Text != base || r.Buttons != nil {
			t.Fatalf("%s: got:\n%s", cmd, r.Text)
		}
	}
	useBase := [][]Button{{{Text: "🧹 Use the base prompt", Data: "/prompt clear"}}}
	run(t, c, "/prompt set Answer in Indonesian.")
	r := lastSent(t, sent)
	if r.Text != "📝 **Custom prompt set**\nIt replaces the base prompt in this session." || !reflect.DeepEqual(r.Buttons, useBase) {
		t.Fatalf("%+v", r)
	}
	run(t, c, "/prompt")
	r = lastSent(t, sent)
	if r.Text != "📝 **Prompt: custom**\n> Answer in Indonesian." || !reflect.DeepEqual(r.Buttons, useBase) {
		t.Fatalf("%+v", r)
	}
	run(t, c, "/prompt set Use *bold* and my_var.\n\nBe short.")
	run(t, c, "/prompt show")
	if r := lastSent(t, sent); r.Text != "📝 **Prompt: custom**\n> Use \\*bold\\* and my\\_var.\n>\n> Be short." {
		t.Fatalf("got:\n%s", r.Text)
	}
	run(t, c, "/prompt clear")
	if r := lastSent(t, sent); r.Text != "📝 **Base prompt again**\nThe custom prompt is removed." || r.Buttons != nil {
		t.Fatalf("%+v", r)
	}
	if s, _ := c.Deps.Store.Get(context.Background(), c.Session.ID); s.PromptOverride != "" {
		t.Fatal(s.PromptOverride)
	}
	help := "📝 **Prompt commands**\n`/prompt` shows the prompt.\n`/prompt set <text>` replaces the base prompt in this session.\n`/prompt clear` goes back to the base prompt."
	for _, cmd := range []string{"/prompt nope", "/prompt set"} {
		run(t, c, cmd)
		if r := lastSent(t, sent); r.Text != help {
			t.Fatalf("%s: got:\n%s", cmd, r.Text)
		}
	}
}

func TestCompactReplies(t *testing.T) {
	const key = "sk_live_0123456789"
	redact := func(s string) string { return strings.ReplaceAll(s, key, "[REDACTED]") }
	remote := &provider.HTTPStatusError{Code: 400, Body: "see [the docs](https://evil.example) for " + key}
	for _, tc := range []struct {
		res    ctxmgr.Result
		err    error
		redact func(string) string
		want   string
	}{
		{ctxmgr.Result{Replaced: 2954, TokensBefore: 210_000, TokensAfter: 38_000}, nil, redact,
			"🗜 **Compacted**\n2954 messages → 1 summary. Context: ~210k → ~38k tokens. The session keeps the context."},
		{ctxmgr.Result{Replaced: 42, TokensBefore: 950, TokensAfter: 3_410_000}, nil, redact,
			"🗜 **Compacted**\n42 messages → 1 summary. Context: ~950 → ~3.41M tokens. The session keeps the context."},
		{ctxmgr.Result{}, nil, redact, "🗜 **Nothing to compact**\nThis session is still short."},
		{ctxmgr.Result{}, &ctxmgr.FailedError{Times: 1, Wait: time.Minute, Cause: remote}, redact,
			"⚠️ **Compaction failed**\nCause: HTTP 400. The chat keeps all its messages."},
		{ctxmgr.Result{}, agent.ErrCompactStopped, redact, "🗜 **Compaction stopped**"},
		{ctxmgr.Result{}, agent.ErrCompactNoRange, redact, "🗜 **Nothing to compact**\nThe protected messages fill this session."},
		// The redactor sees the text before the Markdown escape, so it finds a key with "_".
		{ctxmgr.Result{}, errors.New("read *state* with " + key + "."), redact,
			"⚠️ **Compaction failed**\nCause: read \\*state\\* with \\[REDACTED\\]."},
		{ctxmgr.Result{}, errors.New("database is locked"), nil, "⚠️ **Compaction failed**\nCause: database is locked."},
	} {
		if got := compactReply(tc.res, tc.err, tc.redact); got.Text != tc.want || got.Buttons != nil {
			t.Fatalf("got:\n%s\nwant:\n%s", got.Text, tc.want)
		}
	}
}

// /compact shows the cause of a refused summary, and it runs again at once in the wait.
func TestCompactCommandShowsTheCause(t *testing.T) {
	c, out := cmdCtxDB(t, "cli:t")
	c.Deps.Agent.Compactor = &ctxmgr.Compactor{Store: c.Deps.Store, DB: c.Deps.Agent.DB, Cfg: c.Deps.Cfg.Context}
	run(t, c, "/new")
	seedTurns(t, c.Deps.Store, c.Session.ID, 15)
	for range 2 {
		c.Deps.Agent.Chains.Raw["primary"].(*fakeProv).script = []step{{text: "no heading"}}
		out.Reset()
		run(t, c, "/compact")
		if out.String() != "⚠️ **Compaction failed**\nCause: the summary has no headings. The chat keeps all its messages.\n" {
			t.Fatal(out)
		}
	}
}

func TestFallbackWarningTexts(t *testing.T) {
	now := time.Unix(10_000, 0)
	def := provider.FallbackStatus{Active: true, FirstName: "primary", PrimaryModel: "glm-4.7",
		FallbackName: "openrouter", FallbackModel: "z-ai/glm-4.7", FailedAt: now.Add(-2 * time.Minute), Cause: "HTTP 503"}
	if got, want := fallbackWarning(def, now), "⚠️ The primary model glm-4.7 failed 2 min ago (HTTP 503). Calls go to openrouter until the primary answers again."; got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	pin := provider.FallbackStatus{Active: true, FirstName: "deepseek", PrimaryModel: "deepseek-chat",
		FallbackName: "primary", FallbackModel: "glm-4.7", FailedAt: now.Add(-2 * time.Minute), Cause: "HTTP 429"}
	if got, want := fallbackWarning(pin, now), "⚠️ The model deepseek-chat of deepseek failed 2 min ago (HTTP 429). Calls go to primary until deepseek answers again."; got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	pin.FirstName, pin.FallbackName = "my_box", "open_router"
	if got := fallbackWarning(pin, now); !strings.Contains(got, "of my\\_box failed") || !strings.Contains(got, "go to open\\_router until my\\_box") {
		t.Fatal(got)
	}
}

// chainCtx returns an interactive context whose agent builds its chains from a
// provider.Set. The entries are primary (glm-4.7), deepseek (deepseek-chat), and
// openrouter (z-ai/glm-4.7). The fallback list is [openrouter].
func chainCtx(t *testing.T, edit func(cfg *config.Config)) (*CommandCtx, *[]Reply, *provider.Set) {
	t.Helper()
	c, sent := interactiveCtx(t)
	cfg := c.Deps.Cfg
	cfg.Providers = map[string]config.Provider{
		"primary":    {Format: "openai", BaseURL: "http://p", Model: "glm-4.7"},
		"deepseek":   {Format: "openai", BaseURL: "http://d", Model: "deepseek-chat"},
		"openrouter": {Format: "openai", BaseURL: "http://o", Model: "z-ai/glm-4.7"},
	}
	cfg.Agent.Fallback = []string{"openrouter"}
	if edit != nil {
		edit(cfg)
	}
	set, err := provider.FromConfig(cfg, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ag := c.Deps.Agent
	ag.Cfg, ag.Chains = cfg, set
	c.Deps.Providers = set.All
	return c, sent, set
}

// failProv fails each call before the first byte with HTTP 429.
type failProv struct{ name, model string }

func (f failProv) Name() string  { return f.name }
func (f failProv) Model() string { return f.model }
func (f failProv) Stream(context.Context, provider.Request) (<-chan provider.Event, error) {
	return nil, fmt.Errorf("provider %s: %w: %w", f.name, provider.ErrBeforeFirstByte, &provider.HTTPStatusError{Code: 429})
}

// failEntry records an HTTP 429 of the entry name and model in the Health of set. It sets
// the clock of the commands to 2 minutes after the failure.
func failEntry(t *testing.T, set *provider.Set, name, model string) {
	t.Helper()
	set.Health.Sleep = func(context.Context, time.Duration) error { return nil }
	c := provider.NewChain([]provider.ChainEntry{{Name: name, P: failProv{name, model}}}, set.Health, slog.New(slog.DiscardHandler))
	if _, err := c.Stream(context.Background(), provider.Request{}); err == nil {
		t.Fatal("the call must fail")
	}
	setNow(t, c.FallbackStatus().FailedAt.Add(2*time.Minute))
}

func TestModelShowPinnedChainFallback(t *testing.T) {
	c, sent, set := chainCtx(t, nil)
	failEntry(t, set, "deepseek", "deepseek-chat")
	run(t, c, "/model deepseek config")
	run(t, c, "/model")
	r := lastSent(t, sent)
	want := "🧠 **Model: deepseek**\n`primary` · glm-4.7\n" +
		"⚠️ The model deepseek-chat of deepseek failed 2 min ago (HTTP 429). Calls go to primary until deepseek answers again.\n" +
		"Tap a provider to see its models."
	if r.Text != want {
		t.Fatalf("got:\n%s", r.Text)
	}
	// The buttons mark the entry that the session chose, not the served entry.
	want2 := [][]Button{{{Text: "✓ deepseek", Data: "/model deepseek"}, {Text: "openrouter", Data: "/model openrouter"}}, {{Text: "primary", Data: "/model primary"}}}
	if !reflect.DeepEqual(r.Buttons, want2) {
		t.Fatalf("%+v", r.Buttons)
	}
	// Another session of the same agent has the default chain, and primary answers.
	other := &CommandCtx{Deps: c.Deps, Key: "telegram:dm:2", Owner: true, Send: c.Send}
	run(t, other, "/model")
	if r := lastSent(t, sent); r.Text != "🧠 **Model: default**\n`primary` · glm-4.7\nTap a provider to see its models." {
		t.Fatalf("got:\n%s", r.Text)
	}
}

func TestModelShowDefaultChainFallback(t *testing.T) {
	fixTip(t, "T")
	c, sent, set := chainCtx(t, func(cfg *config.Config) {
		pc := cfg.Providers["openrouter"]
		pc.ContextWindow = 64000
		cfg.Providers["openrouter"] = pc
	})
	failEntry(t, set, "primary", "glm-4.7")
	warn := "⚠️ The primary model glm-4.7 failed 2 min ago (HTTP 429). Calls go to openrouter until the primary answers again."
	run(t, c, "/model")
	if r := lastSent(t, sent); r.Text != "🧠 **Model: default**\n`openrouter` · z-ai/glm-4.7\n"+warn+"\nTap a provider to see its models." {
		t.Fatalf("got:\n%s", r.Text)
	}
	run(t, c, "/new")
	want := "✨ Starting new session.\nSend a message to begin.\n\n" +
		"Model: z-ai/glm-4.7 (fallback)\nContext: 64K tokens\n" + warn + "\n\n💡 Tip: T"
	if r := lastSent(t, sent); r.Text != want {
		t.Fatalf("got:\n%s", r.Text)
	}
	// A pinned model of primary has its own health key, so it shows no warning.
	run(t, c, "/model primary:glm-4.6")
	run(t, c, "/model")
	if r := lastSent(t, sent); r.Text != "🧠 **Model: primary:glm-4.6**\n`primary` · glm-4.6\nTap a provider to see its models." {
		t.Fatalf("got:\n%s", r.Text)
	}
}

const effortLevels = "default, none, minimal, low, medium, high, xhigh, max"

// effortCtx returns an interactive context whose agent has a provider.Set from a config
// with primary at the model glm-5.3 and the effort cfgEffort.
func effortCtx(t *testing.T, cfgEffort string) (*CommandCtx, *[]Reply) {
	t.Helper()
	c, sent, _ := chainCtx(t, func(cfg *config.Config) {
		cfg.Providers = map[string]config.Provider{
			"primary": {Format: "openai", BaseURL: "http://p", Model: "glm-5.3", Effort: cfgEffort},
		}
		cfg.Agent.Fallback = nil
	})
	return c, sent
}

// effortProv rejects a call that has an effort with an HTTP 400 about the effort.
type effortProv struct{ name, model string }

func (e effortProv) Name() string  { return e.name }
func (e effortProv) Model() string { return e.model }
func (e effortProv) Stream(_ context.Context, req provider.Request) (<-chan provider.Event, error) {
	if req.Effort != "" {
		return nil, &provider.HTTPStatusError{Code: 400, Body: `{"error":"thinking is not supported"}`}
	}
	ch := make(chan provider.Event)
	close(ch)
	return ch, nil
}

// markEffortRejected drives one call with an effort through the Health of the agent's Set,
// to an entry that rejects the effort.
func markEffortRejected(t *testing.T, c *CommandCtx, name, model string) {
	t.Helper()
	set := c.Deps.Agent.Chains
	ch := provider.NewChain([]provider.ChainEntry{{Name: name, P: effortProv{name, model}}}, set.Health, slog.New(slog.DiscardHandler))
	if _, err := ch.Stream(context.Background(), provider.Request{Effort: "low"}); err != nil {
		t.Fatal(err)
	}
	if !set.Health.RejectsEffort(name, model) {
		t.Fatal("the entry must reject the effort")
	}
}

func TestEffortShowWithButtons(t *testing.T) {
	c, sent := effortCtx(t, "high")
	run(t, c, "/effort")
	r := lastSent(t, sent)
	if want := "🧠 **Effort: high**\n`primary` · glm-5.3 · from config\nSelect the effort for this session:"; r.Text != want {
		t.Fatalf("got:\n%s", r.Text)
	}
	want := [][]Button{
		{{Text: "default", Data: "/effort default"}, {Text: "none", Data: "/effort none"}, {Text: "low", Data: "/effort low"}, {Text: "medium", Data: "/effort medium"}},
		{{Text: "✓ high", Data: "/effort high"}, {Text: "xhigh", Data: "/effort xhigh"}, {Text: "max", Data: "/effort max"}, {Text: "minimal", Data: "/effort minimal"}},
	}
	if !reflect.DeepEqual(r.Buttons, want) {
		t.Fatalf("%+v", r.Buttons)
	}
	for _, row := range r.Buttons {
		for _, b := range row {
			if len(b.Data) >= 64 {
				t.Fatal(b.Data)
			}
		}
	}
}

func TestEffortShowDefault(t *testing.T) {
	c, sent := effortCtx(t, "")
	run(t, c, "/effort")
	r := lastSent(t, sent)
	if want := "🧠 **Effort: default**\n`primary` · glm-5.3 · provider default\nSelect the effort for this session:"; r.Text != want {
		t.Fatalf("got:\n%s", r.Text)
	}
	if r.Buttons[0][0].Text != "✓ default" || r.Buttons[1][0].Text != "high" {
		t.Fatalf("%+v", r.Buttons)
	}
}

func TestEffortSetDefaultUnknownAndCLI(t *testing.T) {
	c, sent := effortCtx(t, "")
	run(t, c, "/effort  HIGH ")
	r := lastSent(t, sent)
	if want := "🧠 **Effort: high**\nThis session uses it from the next message."; r.Text != want {
		t.Fatalf("got:\n%s", r.Text)
	}
	if !reflect.DeepEqual(r.Buttons, [][]Button{{{Text: "↺ Use the default", Data: "/effort default"}}}) {
		t.Fatal(r.Buttons)
	}
	if s, _ := c.Deps.Store.Get(context.Background(), c.Session.ID); s.Effort != "high" || c.Session.Effort != "high" {
		t.Fatal(s.Effort, c.Session.Effort)
	}
	run(t, c, "/effort")
	if r := lastSent(t, sent); !strings.Contains(r.Text, "· this session") || r.Buttons[1][0].Text != "✓ high" {
		t.Fatal(r.Text)
	}
	run(t, c, "/effort default")
	if r := lastSent(t, sent); r.Text != "🧠 **Effort: default**\nThis session uses the default again." || r.Buttons != nil {
		t.Fatalf("%+v", r)
	}
	if s, _ := c.Deps.Store.Get(context.Background(), c.Session.ID); s.Effort != "" {
		t.Fatal(s.Effort)
	}
	run(t, c, "/effort turbo_x")
	if r := lastSent(t, sent); r.Text != "⚠️ **Unknown effort: turbo\\_x**\nThe levels are: "+effortLevels+"." {
		t.Fatalf("got:\n%s", r.Text)
	}

	cli, out := cmdCtx(t, "cli:local") // a channel with no buttons
	run(t, cli, "/effort")
	if !strings.HasSuffix(strings.TrimSpace(out.String()), "Send /effort <level>. The levels are: "+effortLevels+".") {
		t.Fatal(out.String())
	}
	out.Reset()
	run(t, cli, "/effort max")
	if want := "🧠 **Effort: max**\nThis session uses it from the next message.\nSend /effort default to use the default again.\n"; out.String() != want {
		t.Fatalf("got:\n%s", out)
	}
}

func TestEffortRejectedWarning(t *testing.T) {
	c, sent := effortCtx(t, "none")
	markEffortRejected(t, c, "primary", "glm-5.3")
	run(t, c, "/effort")
	if !strings.Contains(lastSent(t, sent).Text, "\n⚠️ glm-5.3 rejects the effort \"none\". The provider default applies.") {
		t.Fatal(lastSent(t, sent).Text)
	}
}

func TestEffortCommandEntry(t *testing.T) {
	cmd, ok := Commands()["effort"]
	if !ok || cmd.WhileBusy || cmd.Help != "Set the reasoning effort of this session: /effort <level> | default" {
		t.Fatalf("%+v", cmd)
	}
}

// zaiKeyMissing is the Unusable text of a zai entry with no API key.
const zaiKeyMissing = "config: providers.zai needs an API key. Set ZAI_API_KEY in ~/.tether/.env, or set providers.zai.api_key"

// zaiNotUsableReply is the reply to /model zai when zai has the Unusable text zaiKeyMissing.
const zaiNotUsableReply = "⚠️ **zai is not usable**\nproviders.zai needs an API key. Set ZAI\\_API\\_KEY in \\~/.tether/.env, or set providers.zai.api\\_key.\nThis session still uses primary."

// unusableModelCtx returns modelCtx with zai (preset zai-coding, label "zai (Z.AI Coding Plan)") not
// usable, with the Unusable text unusable and the short cause cause.
func unusableModelCtx(t *testing.T, unusable, cause string) (*CommandCtx, *[]Reply) {
	t.Helper()
	c, sent := modelCtx(t)
	c.Deps.Cfg.Providers["zai"] = config.Provider{Preset: "zai-coding", Unusable: unusable, UnusableCause: cause}
	return c, sent
}

// storeOverride saves the model override v for the session of c.
func storeOverride(t *testing.T, c *CommandCtx, v string) {
	t.Helper()
	ctx := context.Background()
	s, err := c.current(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Deps.Store.SetModel(ctx, s.ID, v); err != nil {
		t.Fatal(err)
	}
	s.ModelOverride = v
}

func TestModelShowUnusableMarks(t *testing.T) {
	c, sent := unusableModelCtx(t, zaiKeyMissing, config.UnusableNoKey)
	run(t, c, "/model")
	r := lastSent(t, sent)
	want := "🧠 **Model: default**\n`primary` (OpenRouter) · anthropic/claude-sonnet-5\nTap a provider to see its models. ⚠️ marks a provider that is not usable."
	if r.Text != want {
		t.Fatalf("got:\n%s", r.Text)
	}
	wantB := [][]Button{
		{{Text: "openrouter", Data: "/model openrouter"}, {Text: "✓ primary (OpenRouter)", Data: "/model primary"}},
		{{Text: "⚠️ zai (Z.AI Coding Plan)", Data: "/model zai"}},
	}
	if !reflect.DeepEqual(r.Buttons, wantB) {
		t.Fatalf("%+v", r.Buttons)
	}
	// With no entry that is not usable, the reply has no mark and no sentence about it.
	c.Deps.Cfg.Providers["zai"] = config.Provider{Preset: "zai-coding"}
	run(t, c, "/model")
	r = lastSent(t, sent)
	if !strings.HasSuffix(r.Text, "\nTap a provider to see its models.") || r.Buttons[1][0].Text != "zai (Z.AI Coding Plan)" {
		t.Fatalf("%+v", r)
	}
}

func TestModelShowUnusableCLI(t *testing.T) {
	c, out := cmdCtx(t, "cli:t")
	c.Deps.Providers["zai"] = &fakeProv{}
	c.Deps.Cfg.Providers["zai"] = config.Provider{Preset: "zai-coding", Unusable: zaiKeyMissing, UnusableCause: config.UnusableNoKey}
	rebuildSet(c)
	run(t, c, "/model")
	want := "🧠 **Model: default**\n`primary` · fake-model\nSend /model <provider> to see its models. The providers are: cheap, primary, zai (Z.AI Coding Plan, not usable).\n"
	if out.String() != want {
		t.Fatalf("got:\n%s", out)
	}
	// A label with no provider group gets "not usable" in new brackets.
	out.Reset()
	c.Deps.Cfg.Providers["zai"] = config.Provider{Preset: "zai", Unusable: zaiKeyMissing, UnusableCause: config.UnusableNoKey}
	run(t, c, "/model")
	if !strings.HasSuffix(out.String(), "The providers are: cheap, primary, zai (not usable).\n") {
		t.Fatalf("got:\n%s", out)
	}
}

func TestModelShowStoredUnusableOverride(t *testing.T) {
	for _, tc := range []struct{ unusable, cause, line, reply string }{
		{zaiKeyMissing, config.UnusableNoKey, "⚠️ zai has no API key, so calls go to primary.", zaiNotUsableReply},
		{"config: providers.zai.model is empty. Set the model name", config.UnusableNoModel,
			"⚠️ zai has no model in config.yaml, so calls go to primary.",
			"⚠️ **zai is not usable**\nproviders.zai.model is empty. Set the model name.\nThis session still uses primary."},
	} {
		c, sent := unusableModelCtx(t, tc.unusable, tc.cause)
		storeOverride(t, c, "zai:glm-4.7")
		run(t, c, "/model")
		r := lastSent(t, sent)
		if want := "🧠 **Model: zai:glm-4.7**\n`primary` (OpenRouter) · anthropic/claude-sonnet-5\n" + tc.line; r.Text != want {
			t.Fatalf("got:\n%s", r.Text)
		}
		wantB := [][]Button{
			{{Text: "openrouter", Data: "/model openrouter"}, {Text: "primary (OpenRouter)", Data: "/model primary"}},
			{{Text: "✓ ⚠️ zai (Z.AI Coding Plan)", Data: "/model zai"}},
			{{Text: "↺ Use the default", Data: "/model clear"}},
		}
		if !reflect.DeepEqual(r.Buttons, wantB) {
			t.Fatalf("%+v", r.Buttons)
		}
		// A tap on the zai button gives the full cause and keeps the stored override.
		run(t, c, "/model zai")
		if r := lastSent(t, sent); r.Text != tc.reply {
			t.Fatalf("got:\n%s", r.Text)
		}
		if s, _ := c.Deps.Store.Get(context.Background(), c.Session.ID); s.ModelOverride != "zai:glm-4.7" {
			t.Fatal(s.ModelOverride)
		}
	}
}

func TestModelShowStoredUnusableOverrideCLI(t *testing.T) {
	c, out := cmdCtx(t, "cli:t")
	c.Deps.Providers["zai"] = &fakeProv{}
	c.Deps.Cfg.Providers["primary"] = config.Provider{Model: "fake-model"}
	c.Deps.Cfg.Providers["zai"] = config.Provider{Preset: "zai-coding", Unusable: zaiKeyMissing, UnusableCause: config.UnusableNoKey}
	rebuildSet(c)
	storeOverride(t, c, "zai:glm-4.7")
	run(t, c, "/model")
	want := "🧠 **Model: zai:glm-4.7**\n`primary` · fake-model\n" +
		"⚠️ zai has no API key, so calls go to primary. Send /model zai to see how to fix it, or /model clear.\n" +
		"Send /model <provider> to see its models. The providers are: cheap, primary, zai (Z.AI Coding Plan, not usable).\n"
	if out.String() != want {
		t.Fatalf("got:\n%s", out)
	}
}

func TestModelUnusableEscapes(t *testing.T) {
	box := config.Provider{Preset: "openrouter", UnusableCause: config.UnusableNoKey,
		Unusable: "config: providers.my_box needs an API key. Set OPENROUTER_API_KEY in ~/.tether/.env, or set providers.my_box.api_key"}
	c, sent := modelCtx(t)
	c.Deps.Providers["my_box"] = &fakeProv{}
	c.Deps.Cfg.Providers["my_box"] = box
	rebuildSet(c)
	run(t, c, "/model my_box")
	reply := "⚠️ **my\\_box is not usable**\nproviders.my\\_box needs an API key. Set OPENROUTER\\_API\\_KEY in \\~/.tether/.env, or set providers.my\\_box.api\\_key.\nThis session still uses primary."
	if r := lastSent(t, sent); r.Text != reply {
		t.Fatalf("got:\n%s", r.Text)
	}
	storeOverride(t, c, "my_box:x")
	run(t, c, "/model")
	r := lastSent(t, sent)
	if !strings.HasPrefix(r.Text, "🧠 **Model: my\\_box:x**\n") ||
		!strings.HasSuffix(r.Text, "\n⚠️ my\\_box has no API key, so calls go to primary.") ||
		r.Buttons[0][0].Text != "✓ ⚠️ my_box (OpenRouter)" {
		t.Fatalf("got:\n%s\n%+v", r.Text, r.Buttons)
	}
	cli, out := cmdCtx(t, "cli:t")
	cli.Deps.Providers["my_box"] = &fakeProv{}
	cli.Deps.Cfg.Providers["my_box"] = box
	rebuildSet(cli)
	storeOverride(t, cli, "my_box:x")
	run(t, cli, "/model")
	if !strings.Contains(out.String(), "\n⚠️ my\\_box has no API key, so calls go to primary. Send /model my\\_box to see how to fix it, or /model clear.\n") ||
		!strings.HasSuffix(out.String(), "The providers are: cheap, my\\_box (OpenRouter, not usable), primary.\n") {
		t.Fatalf("got:\n%s", out)
	}
}

func TestModelShowStoredUnusableOverrideFallback(t *testing.T) {
	c, sent, set := chainCtx(t, func(cfg *config.Config) {
		cfg.Providers["zai"] = config.Provider{Format: "openai", BaseURL: "http://z", Model: "glm-4.7",
			Unusable: zaiKeyMissing, UnusableCause: config.UnusableNoKey}
	})
	storeOverride(t, c, "zai:glm-4.7")
	line := "⚠️ zai has no API key, so calls go to primary."
	run(t, c, "/model")
	if r := lastSent(t, sent); r.Text != "🧠 **Model: zai:glm-4.7**\n`primary` · glm-4.7\n"+line {
		t.Fatalf("got:\n%s", r.Text)
	}
	// primary also failed: the line for the stored override comes first, and the fallback warning follows it.
	failEntry(t, set, "primary", "glm-4.7")
	run(t, c, "/model")
	r := lastSent(t, sent)
	want := "🧠 **Model: zai:glm-4.7**\n`openrouter` · z-ai/glm-4.7\n" + line + "\n" +
		"⚠️ The primary model glm-4.7 failed 2 min ago (HTTP 429). Calls go to openrouter until the primary answers again."
	if r.Text != want {
		t.Fatalf("got:\n%s", r.Text)
	}
	wantB := [][]Button{
		{{Text: "deepseek", Data: "/model deepseek"}, {Text: "openrouter", Data: "/model openrouter"}},
		{{Text: "primary", Data: "/model primary"}, {Text: "✓ ⚠️ zai", Data: "/model zai"}},
		{{Text: "↺ Use the default", Data: "/model clear"}},
	}
	if !reflect.DeepEqual(r.Buttons, wantB) {
		t.Fatalf("%+v", r.Buttons)
	}
}

// member returns inb(key, text) from a sender that is not an owner.
func member(key, text string) Inbound {
	in := inb(key, text)
	in.Owner = false
	return in
}

func TestMemberCommandAccess(t *testing.T) {
	ctx := context.Background()
	registerTestCommand(t, Command{Name: "t_noflag", WhileBusy: true,
		Run: func(_ context.Context, c *CommandCtx, _ string) error { c.Reply("ran"); return nil }})
	for name, cmd := range Commands() {
		g := &Gateway{Deps: testDeps(t, &fakeProv{})}
		key := "telegram:group:-100:" + name
		r := &recRenderer{}
		if err := g.Handle(ctx, member(key, "/"+name), func() Renderer { return r }); err != nil {
			t.Fatal(name, err)
		}
		refused := len(r.acks) == 1 && r.acks[0] == "⛔ Only the owner can use /"+EscapeMarkdown(name)+"."
		if refused == cmd.MemberOK {
			t.Fatalf("%s: MemberOK %v, replies %q", name, cmd.MemberOK, r.acks)
		}
		if s, _ := g.Deps.Store.Active(ctx, key); !cmd.MemberOK && s != nil {
			t.Fatalf("%s: a refused command created a session", name)
		}
	}
	for _, name := range []string{"help", "new", "reset", "sessions", "usage"} {
		if !Commands()[name].MemberOK {
			t.Fatal(name, "needs MemberOK")
		}
	}
	for _, name := range []string{"new", "reset"} {
		if !Commands()[name].MemberOwnSession {
			t.Fatal(name, "needs MemberOwnSession")
		}
	}
	// The refusal escapes the command word, and an owner runs the command.
	g := &Gateway{Deps: testDeps(t, &fakeProv{})}
	r := &recRenderer{}
	_ = g.Handle(ctx, member("k", "/t_noflag"), func() Renderer { return r })
	if len(r.acks) != 1 || r.acks[0] != "⛔ Only the owner can use /t\\_noflag." {
		t.Fatalf("%q", r.acks)
	}
	r = &recRenderer{}
	_ = g.Handle(ctx, inb("k", "/t_noflag"), func() Renderer { return r })
	if len(r.acks) != 1 || r.acks[0] != "ran" {
		t.Fatalf("%q", r.acks)
	}
}

func TestMemberSharedSessionCommands(t *testing.T) {
	ctx := context.Background()
	g := &Gateway{Deps: testDeps(t, &fakeProv{})}
	key := "telegram:group:-100:17"
	for _, name := range []string{"new", "reset"} {
		in := member(key, "/"+name)
		in.Shared = true
		r := &recRenderer{}
		_ = g.Handle(ctx, in, func() Renderer { return r })
		if want := "⛔ Only the owner can use /" + name + " in a shared session."; len(r.acks) != 1 || r.acks[0] != want {
			t.Fatalf("%s: %q", name, r.acks)
		}
	}
	if s, _ := g.Deps.Store.Active(ctx, key); s != nil {
		t.Fatal("a refused /new created a session")
	}
	// A member's /sessions in a shared session runs.
	in := member(key, "/sessions")
	in.Shared = true
	r := &recRenderer{}
	_ = g.Handle(ctx, in, func() Renderer { return r })
	if len(r.acks) != 1 || strings.HasPrefix(r.acks[0], "⛔") {
		t.Fatalf("%q", r.acks)
	}
	// In a session of its own, a member starts a new session.
	r = &recRenderer{}
	_ = g.Handle(ctx, member("telegram:group:-100:5", "/new"), func() Renderer { return r })
	if len(r.acks) != 1 || !strings.HasPrefix(r.acks[0], "✨ Starting new session.") {
		t.Fatalf("%q", r.acks)
	}
	// An owner in a shared session starts a new session.
	in = inb(key, "/new")
	in.Shared = true
	r = &recRenderer{}
	_ = g.Handle(ctx, in, func() Renderer { return r })
	if len(r.acks) != 1 || !strings.HasPrefix(r.acks[0], "✨ Starting new session.") {
		t.Fatalf("%q", r.acks)
	}
}

func TestOwnerCheckComesBeforeBusyReply(t *testing.T) {
	g, _, _, _ := busyGateway(t)
	r := &recRenderer{}
	_ = g.Handle(context.Background(), member("k", "/model primary"), func() Renderer { return r })
	if len(r.acks) != 1 || r.acks[0] != "⛔ Only the owner can use /model." {
		t.Fatalf("%q", r.acks)
	}
	// A refused /new does not stop the run.
	in := member("k", "/new")
	in.Shared = true
	_ = g.Handle(context.Background(), in, func() Renderer { return &recRenderer{} })
	if _, ok := g.Running("k"); !ok {
		t.Fatal("the run must go on")
	}
}

func TestCommandCtxGetsOwnerAndShared(t *testing.T) {
	var got []bool
	registerTestCommand(t, Command{Name: "t-flags", MemberOK: true, WhileBusy: true,
		Run: func(_ context.Context, c *CommandCtx, _ string) error {
			got = append(got, c.Owner, c.Shared)
			return nil
		}})
	g := &Gateway{Deps: testDeps(t, &fakeProv{})}
	in := member("k", "/t-flags")
	in.Shared = true
	_ = g.Handle(context.Background(), in, func() Renderer { return &recRenderer{} })
	_ = g.Handle(context.Background(), inb("k", "/t-flags"), func() Renderer { return &recRenderer{} })
	if !reflect.DeepEqual(got, []bool{false, true, true, false}) {
		t.Fatal(got)
	}
}

func TestMemberUsage(t *testing.T) {
	c, sent := interactiveCtx(t)
	c.Owner = false
	seedUsage(t, c)
	run(t, c, "/usage")
	if r := lastSent(t, sent); !strings.HasPrefix(r.Text, "📊 **Usage: this session") || r.Buttons != nil {
		t.Fatalf("%q %+v", r.Text, r.Buttons)
	}
	for _, arg := range []string{"today", "7d", "30d", "all", "1y"} {
		run(t, c, "/usage "+arg)
		if r := lastSent(t, sent); r.Text != "⛔ Only the owner can see the usage of all chats. Send /usage session." || r.Buttons != nil {
			t.Fatalf("%s: %q", arg, r.Text)
		}
	}
	run(t, c, "/usage session")
	if r := lastSent(t, sent); !strings.HasPrefix(r.Text, "📊 **Usage: this session") || r.Buttons != nil {
		t.Fatalf("%q", r.Text)
	}
	// The owner keeps the range form and the buttons.
	c.Owner = true
	run(t, c, "/usage")
	if r := lastSent(t, sent); !strings.HasPrefix(r.Text, "📊 **Usage: today · all chats**") || !reflect.DeepEqual(r.Buttons, wantUsageButtons(0)) {
		t.Fatalf("%q %+v", r.Text, r.Buttons)
	}
}

func TestHelpMember(t *testing.T) {
	c, sent := interactiveCtx(t)
	c.Owner = false
	run(t, c, "/help")
	want := "📖 **Commands**\n\n" +
		"**Sessions**\n/new · start a new session\n/sessions · see the sessions\n\n" +
		"**This session**\n/usage · see tokens and cost\n\n" +
		"**The current task**\n/stop · stop it\n/steer · send it a note\n/now · run your waiting message now\n/todo · see the task list\n\n" +
		"Only the owner can use the other commands."
	if r := lastSent(t, sent); r.Text != want || r.Buttons != nil {
		t.Fatalf("got:\n%s", r.Text)
	}
}

func TestHelpMemberShared(t *testing.T) {
	c, sent := interactiveCtx(t)
	c.Owner = false
	c.Shared = true
	run(t, c, "/help")
	want := helpMember + "\nIn a shared session, only the owner can use /new, /stop, and /now."
	if r := lastSent(t, sent); r.Text != want {
		t.Fatalf("got:\n%s", r.Text)
	}
}

func TestMemberNewSkipsTheReview(t *testing.T) {
	c, _ := cmdCtx(t, "telegram:group:-100:7")
	run(t, c, "/new")
	var got context.Context
	c.Deps.BeforeNew = func(ctx context.Context, _ *sessions.Session) { got = ctx }
	for _, tc := range []struct{ owner, shared, skip bool }{
		{false, false, true},
		{true, false, false},
		{false, true, false},
		{true, true, false},
	} {
		got = nil
		c.Owner, c.Shared = tc.owner, tc.shared
		run(t, c, "/new")
		if got == nil || agent.NoReview(got) != tc.skip {
			t.Fatalf("%+v: the hook must run, and only a member session skips the review", tc)
		}
	}
}

// helpDashboardWant is the exact /help text of the dashboard.
const helpDashboardWant = "📖 **Commands**\n\n**Sessions**\n/new · start a new session\n/sessions · see and resume sessions\n" +
	"/rename · change the title\n/fork · copy this session\n/archive · hide this session\n/unarchive · show a hidden session again\n/delete · delete a session\n\n" +
	"**This session**\n/model · change the model\n/effort · change the reasoning effort\n/prompt · change the prompt\n/compact · make the context shorter\n" +
	"/usage · see tokens and cost\n/trace · see the time and cost of a turn\n\n**The current task**\n/stop · stop it\n/steer · send it a note\n/now · run your waiting message now\n" +
	"/wait · see or stop the wait for a limit\n" +
	"/goal · keep working toward a goal\n/todo · see the task list\n" +
	"/approve · /deny · answer an approval\n\n**Memory and skills**\n/memory · see and change the memory\n/skills · see stale and archived skills\n\n**Setup**\n/jobs · see and control the cron jobs\n/brief · see what needs you\n" +
	"/approvals · see and remove the Always answers\n/approvals log [all] · see the approval decisions\n" +
	"/mode · set the approval mode of the dashboard\n/secrets · see and save the bound secrets\n" +
	"/reload-mcp · reload the MCP servers\n/restart · restart the gateway"

func TestHelpDashboard(t *testing.T) {
	c, sent := interactiveCtx(t)
	c.Key, c.Source = "dashboard:owner", "dashboard"
	run(t, c, "/help")
	r := lastSent(t, sent)
	if r.Text != helpDashboardWant || r.Buttons != nil {
		t.Fatalf("got:\n%s", r.Text)
	}
	for _, no := range []string{"/sethome", "/reload_mcp", "/exit"} {
		if strings.Contains(r.Text, no) {
			t.Errorf("the dashboard help must not show %s", no)
		}
	}
}

// runCommand copies Inbound.Source into the command context, so /help of a dashboard
// message gets the dashboard text.
func TestRunCommandFillsSource(t *testing.T) {
	ctx := context.Background()
	g, _ := gatewayWithSlowProvider(t, 0)
	r := &recRenderer{}
	in := Inbound{Key: "dashboard:owner", Source: "dashboard", ChatID: "owner", SenderID: "owner",
		Text: "/help", IsText: true, Owner: true}
	if err := g.Handle(ctx, in, func() Renderer { return r }); err != nil {
		t.Fatal(err)
	}
	if len(r.acks) != 1 || r.acks[0] != helpDashboardWant {
		t.Fatalf("%q", r.acks)
	}
	sess, err := g.Deps.Store.Active(ctx, "dashboard:owner")
	if err != nil || sess == nil || sess.Source != "dashboard" || sess.ChatID != "owner" {
		t.Fatalf("%+v %v", sess, err)
	}
}

// dashCtx returns a command context of the dashboard key, with buttons and a database.
func dashCtx(t *testing.T) (*CommandCtx, *[]Reply) {
	t.Helper()
	c, _ := cmdCtxDB(t, "dashboard:owner")
	c.Source = "dashboard"
	var sent []Reply
	c.Send = func(r Reply) { sent = append(sent, r) }
	return c, &sent
}

func TestForkFromOtherKey(t *testing.T) {
	ctx := context.Background()
	c, sent := dashCtx(t)
	old := titled(t, c, "Dashboard chat", 0)
	if err := c.Deps.Store.SetActive(ctx, c.Key, old.ID); err != nil {
		t.Fatal(err)
	}
	c.Session = old
	tg, _ := c.Deps.Store.Create(ctx, sessions.Session{Key: "telegram:dm:1", Source: "telegram", ChatID: "1",
		UserID: "1", Title: "Plan the Bali trip"})
	for range 2 {
		if _, err := c.Deps.Store.Append(ctx, tg.ID, provider.Message{Role: provider.RoleUser, Content: "x"}, sessions.MessageMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	run(t, c, "/fork from "+tg.ID+" Bali on the web")
	r := lastSent(t, sent)
	if r.Text != "🍴 **Copied to \"Bali on the web\"**\nYou are in the copy now. \"Plan the Bali trip\" did not change." || r.Buttons != nil {
		t.Fatalf("got:\n%s\n%+v", r.Text, r.Buttons)
	}
	id := active(t, c)
	f, _ := c.Deps.Store.Get(ctx, id)
	if id == old.ID || c.Session.ID != id || f.Key != "dashboard:owner" || f.Source != "dashboard" || f.ChatID != "owner" ||
		f.UserID != "" || f.ParentID != tg.ID {
		t.Fatalf("%+v", f)
	}
	if msgs, _ := c.Deps.Store.Messages(ctx, id); len(msgs) != 2 {
		t.Fatal(len(msgs))
	}
	run(t, c, "/fork from "+tg.ID)
	if r := lastSent(t, sent); !strings.HasPrefix(r.Text, "🍴 **Copied to \"Plan the Bali trip (fork)\"**\n") {
		t.Fatalf("got:\n%s", r.Text)
	}
	for _, bad := range []string{"/fork from", "/fork from x"} {
		run(t, c, bad)
		if r := lastSent(t, sent); r.Text != "🍴 **Fork from which session?**\nSend `/fork from <id> [title]`." {
			t.Fatalf("%s: got:\n%s", bad, r.Text)
		}
	}
	run(t, c, "/fork from 0000000000000abcdef")
	if r := lastSent(t, sent); r.Text != notFoundText("0000000000000abcdef") {
		t.Fatalf("got:\n%s", r.Text)
	}
}

// Outside the dashboard, "from <id>" is the title of a normal fork.
func TestForkFromOnlyOnDashboard(t *testing.T) {
	ctx := context.Background()
	c, sent := interactiveCtx(t)
	c.Source = "telegram"
	mine := titled(t, c, "Mine", 1)
	c.Session = mine
	other, _ := c.Deps.Store.Create(ctx, sessions.Session{Key: "cli:t", Source: "cli", Title: "CLI chat"})
	run(t, c, "/fork from "+other.ID)
	if r := lastSent(t, sent); r.Text != "🍴 **Copied to \"from "+other.ID+"\"**\nYou are in the copy now. \"Mine\" did not change." {
		t.Fatalf("got:\n%s", r.Text)
	}
	f, _ := c.Deps.Store.Get(ctx, active(t, c))
	if f.ParentID != mine.ID || f.Key != "telegram:dm:1" {
		t.Fatalf("%+v", f)
	}
}

func TestRenameArchiveDeleteByIDOnDashboard(t *testing.T) {
	ctx := context.Background()
	c, sent := dashCtx(t)
	cur := titled(t, c, "Current", 0)
	if err := c.Deps.Store.SetActive(ctx, c.Key, cur.ID); err != nil {
		t.Fatal(err)
	}
	c.Session = cur
	other := titled(t, c, "Old notes", 2)
	run(t, c, "/rename "+other.ID+" Trip   budget")
	if r := lastSent(t, sent); r.Text != "✏️ **Renamed to \"Trip budget\"**" {
		t.Fatalf("got:\n%s", r.Text)
	}
	if o, _ := c.Deps.Store.Get(ctx, other.ID); o.Title != "Trip budget" {
		t.Fatalf("%+v", o)
	}
	if s, _ := c.Deps.Store.Get(ctx, cur.ID); s.Title != "Current" || c.Session.ID != cur.ID {
		t.Fatalf("the active session must not change: %+v", s)
	}
	run(t, c, "/rename "+other.ID)
	if r := lastSent(t, sent); r.Text != "✏️ **Title: Trip budget**\nTo change it, send `/rename <id> <new title>`." {
		t.Fatalf("got:\n%s", r.Text)
	}
	run(t, c, "/archive "+other.ID)
	if r := lastSent(t, sent); r.Text != "🗄 **Archived \"Trip budget\"**\nThe session list does not show it now." {
		t.Fatalf("got:\n%s", r.Text)
	}
	if o, _ := c.Deps.Store.Get(ctx, other.ID); !o.Archived {
		t.Fatal("the session of the id must be archived")
	}
	if s, _ := c.Deps.Store.Get(ctx, cur.ID); s.Archived || active(t, c) != cur.ID {
		t.Fatalf("the active session must stay: %+v", s)
	}
	run(t, c, "/delete "+other.ID+" confirm")
	if _, err := c.Deps.Store.Get(ctx, other.ID); !errors.Is(err, sessions.ErrNotFound) {
		t.Fatal(err)
	}
	// A session of another key is refused.
	tg, _ := c.Deps.Store.Create(ctx, sessions.Session{Key: "telegram:dm:1", Source: "telegram", Title: "Telegram chat"})
	for _, cmd := range []string{"/rename " + tg.ID + " x", "/archive " + tg.ID, "/delete " + tg.ID + " confirm"} {
		run(t, c, cmd)
		if r := lastSent(t, sent); r.Text != notFoundText(tg.ID) {
			t.Fatalf("%s: got:\n%s", cmd, r.Text)
		}
	}
	if s, err := c.Deps.Store.Get(ctx, tg.ID); err != nil || s.Title != "Telegram chat" || s.Archived {
		t.Fatalf("%+v %v", s, err)
	}
}

// Outside the dashboard, the id is part of the title, and /archive ignores it.
func TestRenameArchiveIDOnlyOnDashboard(t *testing.T) {
	ctx := context.Background()
	c, _ := interactiveCtx(t)
	c.Source = "telegram"
	cur := titled(t, c, "Current", 0)
	c.Session = cur
	other := titled(t, c, "Old notes", 0)
	run(t, c, "/rename "+other.ID+" x")
	if s, _ := c.Deps.Store.Get(ctx, cur.ID); s.Title != other.ID+" x" {
		t.Fatalf("%+v", s)
	}
	run(t, c, "/archive "+other.ID)
	if s, _ := c.Deps.Store.Get(ctx, cur.ID); !s.Archived {
		t.Fatal("/archive acts on the active session")
	}
	if o, _ := c.Deps.Store.Get(ctx, other.ID); o.Archived || o.Title != "Old notes" {
		t.Fatalf("%+v", o)
	}
}

// /unarchive <id> clears the archive flag and does not change the active session.
func TestUnarchiveByID(t *testing.T) {
	ctx := context.Background()
	c, sent := dashCtx(t)
	cur := titled(t, c, "Current", 0)
	if err := c.Deps.Store.SetActive(ctx, c.Key, cur.ID); err != nil {
		t.Fatal(err)
	}
	c.Session = cur
	old := titled(t, c, "Old *notes*", 0)
	if err := c.Deps.Store.Archive(ctx, old.ID); err != nil {
		t.Fatal(err)
	}
	run(t, c, "/unarchive "+old.ID)
	if r := lastSent(t, sent); r.Text != `🗄 **Unarchived "Old \*notes\*"**` || r.Buttons != nil {
		t.Fatalf("got:\n%s", r.Text)
	}
	if got, _ := c.Deps.Store.Get(ctx, old.ID); got.Archived {
		t.Fatal("/unarchive must clear the archive flag")
	}
	if active(t, c) != cur.ID || c.Session.ID != cur.ID {
		t.Fatal("/unarchive must not switch the session")
	}
	other, _ := c.Deps.Store.Create(ctx, sessions.Session{Key: "telegram:dm:1", Source: "telegram", Title: "Theirs"})
	run(t, c, "/unarchive "+other.ID)
	if r := lastSent(t, sent); r.Text != notFoundText(other.ID) {
		t.Fatalf("got:\n%s", r.Text)
	}
}

// /unarchive with no id shows the same list as /sessions archived.
func TestUnarchiveNoIDListsArchived(t *testing.T) {
	ctx := context.Background()
	c, sent := interactiveCtx(t)
	setNow(t, time.Now())
	s := titled(t, c, "Plan the Bali trip", 0)
	if err := c.Deps.Store.Archive(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	run(t, c, "/sessions archived")
	want := lastSent(t, sent)
	run(t, c, "/unarchive")
	if got := lastSent(t, sent); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

func TestUnarchiveCommandFlags(t *testing.T) {
	cmd, ok := Commands()["unarchive"]
	if !ok || !cmd.WhileBusy || cmd.MemberOK || cmd.MemberOwnSession {
		t.Fatalf("%+v", cmd)
	}
	if n := len("/unarchive " + "0123456789abcdef012"); n > ActionMaxBytes {
		t.Fatal("the Undo action is too long:", n)
	}
}

// The Undo of an archive by id runs /unarchive, so the chat does not switch.
func TestArchiveByIDUndoUnarchives(t *testing.T) {
	ctx := context.Background()
	c, sent := dashCtx(t)
	cur := titled(t, c, "Current", 0)
	if err := c.Deps.Store.SetActive(ctx, c.Key, cur.ID); err != nil {
		t.Fatal(err)
	}
	c.Session = cur
	old := titled(t, c, "Old notes", 0)
	run(t, c, "/archive "+old.ID)
	r := lastSent(t, sent)
	want := [][]Button{{{Text: "↩️ Undo", Data: "/unarchive " + old.ID}, {Text: "🆕 New session", Data: "/new"}}}
	if !reflect.DeepEqual(r.Buttons, want) {
		t.Fatalf("%+v", r.Buttons)
	}
	run(t, c, r.Buttons[0][0].Data)
	if got, _ := c.Deps.Store.Get(ctx, old.ID); got.Archived || active(t, c) != cur.ID {
		t.Fatalf("%+v", got)
	}
}

func TestStopsKeyCommands(t *testing.T) {
	for name, cmd := range Commands() {
		want := name == "new" || name == "reset"
		if cmd.StopsKey != want {
			t.Errorf("/%s: StopsKey %v, want %v", name, cmd.StopsKey, want)
		}
	}
}
