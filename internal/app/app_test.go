package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/agent"
	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/cron"
	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/dbtest"
	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/gatewaylock"
	"github.com/dnwandana/tether-agent/internal/memory"
	"github.com/dnwandana/tether-agent/internal/obs"
	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/skills"
	"github.com/dnwandana/tether-agent/internal/telegram"
	"github.com/dnwandana/tether-agent/internal/tools"
)

var ctx = context.Background()

// fakeProviderURL starts a fake OpenAI provider that answers each request with the text
// fixture of the provider package.
func fakeProviderURL(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../provider/testdata/openai_text_stream.sse")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// writeConfig writes a config.yaml with one provider at url and no price sources.
func writeConfig(t *testing.T, dir, url string, extra ...string) {
	t.Helper()
	cfg := "providers:\n  primary:\n    format: openai\n    base_url: " + url + "\n    api_key: k\n    model: m\n" +
		"pricing:\n  sources: []\n" + strings.Join(extra, "")
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
}

// newApp returns an App over a new data dir. The test closes it at the end.
func newApp(t *testing.T) *App {
	t.Helper()
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t))
	a, err := New(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	return a
}

// cardPathConfig pins the old defaults, so a test of the approval card path asks the owner and
// makes no judge call.
const cardPathConfig = "approvals:\n  mode: manual\n  chat_mode: guarded\n"

// newCardApp returns an App like newApp, with the card path config.
func newCardApp(t *testing.T) *App {
	t.Helper()
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t), cardPathConfig)
	a, err := New(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	return a
}

func TestNewRegistersCoreToolsAndDirs(t *testing.T) {
	dir := t.TempDir()
	// The default config has no image backend, so the test sets one.
	writeConfig(t, dir, fakeProviderURL(t), "media:\n  image:\n    backend: command\n    command: imagegen {prompt} {out}\n")
	a, err := New(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	for _, n := range []string{
		"terminal", "read_file", "write_file", "patch", "web_fetch", "web_search",
		"memory", "clarify", "session_search", "todo_list", "skill_view", "skills_list", "skill_manage", "cronjob",
		"browser_navigate", "browser_click", "browser_fill", "browser_read", "browser_take_screenshot",
		"browser_run_js", "browser_cookies", "text_to_speech", "transcribe_audio", "generate_image",
	} {
		if _, ok := a.Registry.Get(n); !ok {
			t.Fatal(n)
		}
	}
	for _, d := range []string{"cache/spill", "cache/media", "cache/screenshots", "logs", "memory", "skills", "scripts", "exports"} {
		fi, err := os.Stat(filepath.Join(a.DataDir, d))
		if err != nil || !fi.IsDir() {
			t.Fatal(d)
		}
		if fi.Mode().Perm() != 0o700 {
			t.Fatalf("%s: mode %v", d, fi.Mode().Perm())
		}
	}
	// The bootstrap skills are copied.
	if _, err := os.Stat(filepath.Join(a.DataDir, "skills", "tether-self", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	ag := a.Agent
	if ag == nil || ag.Prices == nil || ag.Redactor == nil || ag.DB == nil || ag.Tools != a.Registry ||
		ag.Memory != a.Memory || ag.Skills != a.Skills || ag.Prompts == nil || ag.Compactor == nil || ag.WorkDir == "" {
		t.Fatalf("%+v", ag)
	}
	if a.Browser == nil || a.Media == nil || a.Browser.ChromePath != "" {
		t.Fatal("New must not look for Chrome")
	}
	if a.Prov == nil || a.Providers["primary"] == nil || a.Memory == nil || a.Cron == nil {
		t.Fatal("parts missing")
	}
}

func TestNewMissingProvider(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("log:\n  level: info\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(ctx, Options{DataDir: dir}); err == nil || !strings.Contains(err.Error(), "providers.primary") {
		t.Fatal(err)
	}
}

func TestNewEnvStateIsPerSession(t *testing.T) {
	a := newApp(t)
	s1 := &sessions.Session{ID: "s1", Key: "cli:t", Kind: "chat"}
	s2 := &sessions.Session{ID: "s2", Key: "cli:t", Kind: "chat"}
	e1 := a.NewEnv(s1, "cli")
	if e := a.NewEnv(s1, "cli"); e.Session != e1.Session {
		t.Fatal("the session state must stay the same across turns")
	}
	if e := a.NewEnv(s2, "cli"); e.Session == e1.Session {
		t.Fatal("the session state is per session")
	}
	if e1.DataDir != a.DataDir || e1.SessionID != "s1" || e1.SessionKey != "cli:t" || e1.Channel != "cli" || e1.WorkDir == "" {
		t.Fatalf("%+v", e1)
	}
}

func TestWriteFileRefusesProtectedPath(t *testing.T) {
	a := newApp(t)
	env := a.NewEnv(&sessions.Session{ID: "s1"}, "cli")
	visible := map[string]bool{"write_file": true}
	res := a.Registry.Dispatch(ctx, "write_file", []byte(`{"path":"`+filepath.Join(a.DataDir, "config.yaml")+`","content":"x"}`), env, visible)
	if !res.IsError {
		t.Fatal(res.Text)
	}
}

func TestSessionPromptHasMemoryToolNotesAndOverride(t *testing.T) {
	a := newApp(t)
	if _, err := a.Memory.Apply(memory.Op{Action: "add", Target: "memory", Content: "VPS = hetzner"}); err != nil {
		t.Fatal(err)
	}
	p, _ := a.Agent.Prompts.Get(ctx, &sessions.Session{ID: "s"}, agent.PromptKey{SessionID: "s"}, "cli")
	first, _, _ := strings.Cut(strings.TrimSpace(agent.BasePrompt()), "\n")
	for _, want := range []string{"## TOOL NOTES", "Channel: cli", "hetzner", "tether-self"} {
		if !strings.Contains(p, want) {
			t.Fatalf("no %q in:\n%s", want, p)
		}
	}
	if !strings.HasPrefix(p, first) {
		t.Fatal(p)
	}
	s := &sessions.Session{ID: "s2", PromptOverride: "Answer in Indonesian."}
	p, _ = a.Agent.Prompts.Get(ctx, s, agent.PromptKey{SessionID: "s2", PromptOverride: s.PromptOverride}, "cli")
	if !strings.HasPrefix(p, "Answer in Indonesian.") {
		t.Fatal(p)
	}
}

func TestCLIToolsetsComeFromConfig(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t), "toolsets:\n  cli: [file]\n")
	a, err := New(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	names, _ := a.Registry.Visible(a.Deps().Toolsets("cli"), nil)
	if !names["read_file"] || names["terminal"] {
		t.Fatal(names)
	}
	if _, ok := a.Registry.Get("terminal"); !ok {
		t.Fatal("the registry keeps all tools")
	}
}

// newErr writes the config extra and returns the error of New.
func newErr(t *testing.T, extra string) error {
	t.Helper()
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t), extra)
	a, err := New(ctx, Options{DataDir: dir})
	if err == nil {
		a.Close()
	}
	return err
}

const ghServer = "mcp:\n  servers:\n    gh:\n      command: [gh-mcp]\n"

func TestNewRefusesUnknownMemberToolset(t *testing.T) {
	err := newErr(t, "toolsets:\n  member: [web, nope]\n")
	if err == nil || err.Error() != `config: toolsets.member: unknown toolset "nope"` {
		t.Fatal(err)
	}
}

func TestNewRefusesUnknownMCPServerToolset(t *testing.T) {
	err := newErr(t, ghServer+"toolsets:\n  member: [mcp_other]\n")
	if err == nil || err.Error() != `config: toolsets.member: unknown toolset "mcp_other"` {
		t.Fatal(err)
	}
}

func TestNewRefusesUnknownChannelToolset(t *testing.T) {
	err := newErr(t, "toolsets:\n  telegram: [all, nope]\n")
	if err == nil || err.Error() != `config: toolsets.telegram: unknown toolset "nope"` {
		t.Fatal(err)
	}
}

func TestNewAcceptsMemberToolsets(t *testing.T) {
	for _, extra := range []string{
		"toolsets:\n  member: []\n",
		"toolsets:\n  member: [all]\n",
		ghServer + "toolsets:\n  member: [mcp]\n",
		ghServer + "toolsets:\n  member: [mcp_gh]\n",
	} {
		if err := newErr(t, extra); err != nil {
			t.Fatalf("%q: %v", extra, err)
		}
	}
}

func TestHousekeepingRemovesOldSpill(t *testing.T) {
	a := newApp(t)
	spill := filepath.Join(a.DataDir, "cache", "spill")
	old, fresh := filepath.Join(spill, "old.txt"), filepath.Join(spill, "fresh.txt")
	for _, p := range []string{old, fresh} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	hctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.Housekeeping(hctx)
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("the old spill file must be removed at startup")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("the new spill file must stay")
	}
}

// agedFile writes a small file at path with a modification time of age before now.
func agedFile(t *testing.T, path string, age time.Duration) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-age)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

func TestCleanMediaRemovesOldFiles(t *testing.T) {
	a := newApp(t)
	media := filepath.Join(a.DataDir, "cache", "media")
	shots := filepath.Join(a.DataDir, "cache", "screenshots")
	old := []string{filepath.Join(media, "1-AgAD.jpg"), filepath.Join(media, ".dl-123"), filepath.Join(shots, "a.png")}
	fresh := []string{filepath.Join(media, "2-AgAE.jpg"), filepath.Join(shots, "b.png")}
	for _, p := range old {
		agedFile(t, p, 8*24*time.Hour)
	}
	for _, p := range fresh {
		agedFile(t, p, 6*24*time.Hour)
	}
	a.cleanMedia()
	for _, p := range old {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatal("an old file must be removed:", p)
		}
	}
	for _, p := range fresh {
		if _, err := os.Stat(p); err != nil {
			t.Fatal("a new file must stay:", p)
		}
	}
}

func TestCleanMediaZeroKeepsAll(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t), "media:\n  cache_retention_days: 0\n")
	a, err := New(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	p := filepath.Join(dir, "cache", "media", "1-AgAD.jpg")
	agedFile(t, p, 400*24*time.Hour)
	a.cleanMedia()
	if _, err := os.Stat(p); err != nil {
		t.Fatal("cache_retention_days 0 must keep all files:", err)
	}
}

func TestCleanMediaDoesNotFollowLinks(t *testing.T) {
	a := newApp(t)
	media := filepath.Join(a.DataDir, "cache", "media")
	if err := os.MkdirAll(media, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "keep.jpg")
	agedFile(t, target, 30*24*time.Hour)
	link := filepath.Join(media, "link.jpg")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(media, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	inner := filepath.Join(sub, "old.jpg")
	agedFile(t, inner, 30*24*time.Hour)
	a.cleanMedia()
	if _, err := os.Stat(target); err != nil {
		t.Fatal("the target of a link must stay:", err)
	}
	if _, err := os.Lstat(link); err != nil {
		t.Fatal("the link itself is not a regular file, so it stays:", err)
	}
	if _, err := os.Stat(inner); err != nil {
		t.Fatal("cleanMedia must not go into a folder:", err)
	}
}

func TestHousekeepingCleansMedia(t *testing.T) {
	a := newApp(t)
	p := filepath.Join(a.DataDir, "cache", "media", "1-AgAD.jpg")
	agedFile(t, p, 8*24*time.Hour)
	hctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.Housekeeping(hctx)
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("Housekeeping must clean the media cache at start")
	}
}

func TestChatDoesNotTakeLock(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t))
	release, err := gatewaylock.Acquire(filepath.Join(dir, "gateway.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	a, err := New(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal("chat must start next to a running gateway:", err)
	}
	defer a.Close()
	if g := a.Gateway(); g == nil || g.Deps == nil || g.Deps.Agent != a.Agent || g != a.Gateway() {
		t.Fatal("Gateway")
	}
}

func TestNewBuildsApprovalGate(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t), "approvals:\n  mode: smart\n  chat_mode: guarded\n  timeout_s: 42\n  cron_mode: approve\n")
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("SUDO_PASSWORD=pw\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := New(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	g := a.Gate
	if g == nil || g.Mode != "smart" || g.ChatMode != "guarded" || g.CronMode != "approve" || g.Timeout != 42*time.Second || g.DB != a.DB ||
		!g.SudoPasswordSet || g.Judge == nil || g.Log == nil || g.ScriptsDir != filepath.Join(dir, "scripts") {
		t.Fatalf("%+v", g)
	}
	if a.CLIAsk == nil || a.Deps().CLIAsk != a.CLIAsk {
		t.Fatal("the CLI prompt is not wired")
	}
}

// The hook of the gate reads a.Telegram at call time. With no channel, it gives false.
func TestOwnerPrivateChatHook(t *testing.T) {
	a := newApp(t)
	if a.Gate.OwnerPrivateChat == nil {
		t.Fatal("the app must set Gate.OwnerPrivateChat")
	}
	if a.Telegram != nil {
		t.Fatal("the chat role has no Telegram channel")
	}
	if a.Gate.OwnerPrivateChat(ctx, 123) {
		t.Fatal("a nil a.Telegram must give false")
	}
	if a.Gate.SingleOwner(ctx, "telegram:123:0") {
		t.Fatal("a private chat scope with no owner check is not single-owner")
	}
	if !a.Gate.SingleOwner(ctx, "cli") {
		t.Fatal("cli is single-owner")
	}
}

func TestNewBuildsModelCache(t *testing.T) {
	a := newApp(t)
	if a.Models == nil || a.Deps().Models != a.Models {
		t.Fatal("the model cache is not wired")
	}
}

func TestNewEnvSetsGateAndAsk(t *testing.T) {
	a := newApp(t)
	cli := a.NewEnv(&sessions.Session{ID: "s1", Key: "cli:t", Kind: "chat"}, "cli")
	ga, ok := cli.Gate.(tools.GateApprover)
	if !ok || ga.Gate != a.Gate || ga.Prompter != security.Prompter(a.CLIAsk) || cli.Ask != tools.Asker(a.CLIAsk) {
		t.Fatalf("%+v", cli)
	}
	// Other channels get the gate with no CLI prompt: a dangerous command is blocked
	// until the channel has its own prompt.
	tg := a.NewEnv(&sessions.Session{ID: "s2", Key: "telegram:dm:1", Kind: "chat"}, "telegram")
	ga, ok = tg.Gate.(tools.GateApprover)
	if !ok || ga.Gate != a.Gate || ga.Prompter != nil || tg.Ask != nil {
		t.Fatalf("%+v", tg)
	}
	// With no dashboard channel, a dashboard turn gets the gate with no prompt.
	dash := a.NewEnv(&sessions.Session{ID: "s3", Key: "dashboard:owner", Source: "dashboard", ChatID: "owner", Kind: "chat"}, "dashboard")
	ga, ok = dash.Gate.(tools.GateApprover)
	if !ok || ga.Gate != a.Gate || ga.Prompter != nil || dash.Ask != nil || dash.Progress != nil {
		t.Fatalf("%+v", dash)
	}
	if none := a.NewEnv(nil, "cli"); none.Gate == nil {
		t.Fatal("an env with no session must have the gate too")
	}
}

func TestRunCommandNeedsApprovalInChat(t *testing.T) {
	a := newCardApp(t)
	env := a.NewEnv(&sessions.Session{ID: "s1", Key: "telegram:dm:1", Kind: "chat"}, "telegram")
	visible := map[string]bool{"terminal": true}
	res := a.Registry.Dispatch(ctx, "terminal", []byte(`{"command":"rm -rf /tmp/tether-app-none"}`), env, visible)
	if !res.IsError || !strings.Contains(res.Text, "BLOCKED") {
		t.Fatal(res)
	}
	res = a.Registry.Dispatch(ctx, "terminal", []byte(`{"command":"echo safe"}`), env, visible)
	if res.IsError || !strings.Contains(res.Text, "safe") {
		t.Fatal(res)
	}
}

func TestClarifyTimeoutFromConfig(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t), "approvals:\n  timeout_s: 33\n")
	a, err := New(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	tool, ok := a.Registry.Get("clarify")
	if !ok || tool.(tools.ClarifyTool).Timeout != 33*time.Second {
		t.Fatal(tool)
	}
}

func TestNewWiresMCPAndReviewsWithoutNetwork(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		http.Error(w, "no", http.StatusTeapot)
	}))
	defer srv.Close()
	dir := t.TempDir()
	writeConfig(t, dir, srv.URL)
	a, err := New(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if a.MCP == nil || len(a.MCP.Servers) != 0 || a.MCP.CacheDir != filepath.Join(dir, "cache", "mcp-tools") {
		t.Fatalf("%+v", a.MCP)
	}
	if st := a.MCP.Stats(); st.Servers != 0 || st.Tools != 0 {
		t.Fatalf("%+v", st)
	}
	if a.Agent.MCPGen == nil || a.Agent.MCPGen() != a.MCP.Generation() {
		t.Fatal("Agent.MCPGen is not wired")
	}
	if a.Agent.Compactor.OnCompact == nil || a.Deps().BeforeNew == nil {
		t.Fatal("the review hooks are not wired")
	}
	if _, ok := gateway.Commands()["reload-mcp"]; !ok {
		t.Fatal("/reload-mcp is not registered")
	}
	for _, tool := range a.Registry.All() {
		if strings.HasPrefix(tool.Name(), "mcp_") {
			t.Fatal("no MCP server is configured, but a tool is registered:", tool.Name())
		}
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if a.MCP != nil || a.mcpStop != nil {
		t.Fatal("Close must stop MCP")
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("New made %d network calls", n)
	}
}

// fakeBotAPI starts a fake Bot API. getMe returns the bot "tether_bot", and every other
// method succeeds. calls receives the method names.
func fakeBotAPI(t *testing.T, getMeOK bool) (string, *[]string, *sync.Mutex) {
	t.Helper()
	var (
		mu    sync.Mutex
		calls []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		mu.Lock()
		calls = append(calls, method)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case method == "getMe" && !getMeOK:
			_, _ = w.Write([]byte(`{"ok":false,"error_code":401,"description":"Unauthorized"}`))
		case method == "getMe":
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":99,"is_bot":true,"username":"tether_bot"}}`))
		case method == "sendMessage":
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":7,"chat":{"id":5}}}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &calls, &mu
}

// keepCommandTable restores the global command table at the end of t. The gateway role
// registers /restart in it.
func keepCommandTable(t *testing.T) {
	t.Helper()
	saved := gateway.Commands()
	t.Cleanup(func() {
		for name := range gateway.Commands() {
			if _, ok := saved[name]; !ok {
				gateway.Unregister(name)
			}
		}
		for _, c := range saved {
			gateway.Register(c)
		}
	})
}

// Only the gateway role gets the scheduler, /restart, and Gate.InGateway. Both roles get
// /jobs, and only the gateway role gives /jobs the Run now of the scheduler.
func TestGatewayPartsByRole(t *testing.T) {
	keepCommandTable(t)
	for _, role := range []Role{RoleChat, RoleGateway} {
		for name := range gateway.Commands() {
			gateway.Unregister(name)
		}
		dir := t.TempDir()
		writeConfig(t, dir, fakeProviderURL(t))
		a, err := New(ctx, Options{DataDir: dir, Role: role})
		if err != nil {
			t.Fatal(err)
		}
		gw := role == RoleGateway
		if (a.Sched != nil) != gw || a.Gate.InGateway != gw || a.role != role {
			t.Fatalf("role %v: sched %v, InGateway %v, role %v", role, a.Sched != nil, a.Gate.InGateway, a.role)
		}
		cmds := gateway.Commands()
		if _, ok := cmds["restart"]; ok != gw {
			t.Fatalf("role %v: /restart registered %v", role, ok)
		}
		if _, ok := cmds["jobs"]; !ok {
			t.Fatal("/jobs is registered in each role")
		}
		a.Close()
	}
}

// gatewayApp returns an App of the gateway role with the Telegram config in extra.
func gatewayApp(t *testing.T, botURL string, extra string) *App {
	t.Helper()
	keepCommandTable(t)
	t.Setenv("TELEGRAM_BOT_TOKEN", "")
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t), extra)
	a, err := New(ctx, Options{DataDir: dir, Role: RoleGateway, TelegramBaseURL: botURL})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	return a
}

func TestGatewayOptionBuildsScheduler(t *testing.T) {
	if a := newApp(t); a.Sched != nil {
		t.Fatal("the chat role must not build the scheduler")
	} else if ct, _ := a.Registry.Get("cronjob"); ct.(tools.CronJobTool).RunNow != nil {
		t.Fatal("the chat role has no RunNow")
	} else if m := ct.(tools.CronJobTool).MissedRuns; m != "skip" {
		t.Fatalf("the cronjob tool must get cron.missed_runs: %q", m)
	}
	a := gatewayApp(t, "", "")
	if a.Sched == nil || a.Sched.Runner == nil || a.Sched.Runner.Turn == nil || a.Sched.Deliver == nil || a.Sched.Store != a.Cron {
		t.Fatalf("%+v", a.Sched)
	}
	ct, ok := a.Registry.Get("cronjob")
	if !ok || ct.(tools.CronJobTool).RunNow == nil {
		t.Fatal("the gateway role must give RunNow to the cronjob tool")
	}
}

// App.Deps gives the doctor hook only in the gateway role. The chat role gets a nil hook, so
// /doctor replies at once. The gateway hook gives the result of a.Doctor.
func TestDepsCopiesDoctor(t *testing.T) {
	if d := newApp(t).Deps(); d.Doctor != nil {
		t.Fatal("the chat role must give a nil doctor hook")
	}
	a := gatewayApp(t, "", "")
	want := []gateway.DoctorCheck{{Status: "ok", Name: "config", Detail: "loads"}}
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	a.Doctor = func(context.Context) ([]gateway.DoctorCheck, time.Time, bool) { return want, at, true }
	d := a.Deps()
	if d.Doctor == nil {
		t.Fatal("the gateway role must give the doctor hook")
	}
	lines, gotAt, cached := d.Doctor(ctx)
	if !reflect.DeepEqual(lines, want) || !gotAt.Equal(at) || !cached {
		t.Fatal(lines, gotAt, cached)
	}
}

func TestCronTurnRunsWithCronKind(t *testing.T) {
	a := gatewayApp(t, "", cardPathConfig)
	sess, err := a.Store.Create(ctx, sessions.Session{Source: "cron", Kind: "cron", Key: "cron:j1"})
	if err != nil {
		t.Fatal(err)
	}
	env := a.NewEnv(sess, "cron")
	if env.Kind != "cron" || env.Ask != nil || env.Gate.(tools.GateApprover).Prompter != nil {
		t.Fatalf("%+v", env)
	}
	out, err := a.cronTurn(ctx, cron.CronTurn{Session: sess, Text: "report"})
	if err != nil || out.Final != "Hello, world." {
		t.Fatal(out, err)
	}
	a.statesMu.Lock()
	_, kept := a.states[sess.ID]
	a.statesMu.Unlock()
	if kept {
		t.Fatal("the per-session state of a cron run must be freed")
	}
	// A "This session" answer of the run must not stay in the gate.
	req := security.ApprovalRequest{SessionID: sess.ID, Kind: "chat", Command: "rm -rf /tmp/tether-app-none"}
	if err := a.Gate.Check(ctx, req, sessionApprover{}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.cronTurn(ctx, cron.CronTurn{Session: sess, Text: "report"}); err != nil {
		t.Fatal(err)
	}
	if err := a.Gate.Check(ctx, req, nil); err == nil {
		t.Fatal("a cron run must reset the session answers of the gate")
	}
}

func TestAddTelegramNeedsToken(t *testing.T) {
	a := gatewayApp(t, "", "telegram:\n  enabled: true\n")
	if _, err := a.AddTelegram(ctx); err == nil || !strings.Contains(err.Error(), "bot token") {
		t.Fatal(err)
	}
	url, _, _ := fakeBotAPI(t, false)
	b := gatewayApp(t, url, "telegram:\n  enabled: true\n  bot_token: T\n")
	if _, err := b.AddTelegram(ctx); err == nil || !strings.Contains(err.Error(), "getMe") {
		t.Fatal(err)
	}
	if len(b.Gateway().Channels) != 0 {
		t.Fatal("a failed check must not add the channel")
	}
}

// flakyBotAPI starts a fake Bot API. The first fails getMe calls get fail. The next getMe
// calls get the bot "tether_bot". Each other method succeeds. getMes counts the getMe calls.
func flakyBotAPI(t *testing.T, fails int32, fail func(w http.ResponseWriter)) (url string, getMes *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		if method == "getMe" {
			if n.Add(1) <= fails {
				fail(w)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":99,"is_bot":true,"username":"tether_bot"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &n
}

// fail502 is a JSON error answer of a proxy in front of the Bot API.
func fail502(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadGateway)
	_, _ = w.Write([]byte(`{"ok":false,"error_code":502,"description":"Bad Gateway"}`))
}

// fail503HTML is a 5xx answer that is not JSON.
func fail503HTML(w http.ResponseWriter) {
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte("<html>down</html>"))
}

// failDrop closes the connection with no answer, as a network fault does.
func failDrop(w http.ResponseWriter) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err == nil {
		conn.Close()
	}
}

// recordWaits makes a wait for the getMe retry return at once, and records each wait.
func recordWaits(a *App) *[]time.Duration {
	var waits []time.Duration
	a.getMeWait = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	}
	return &waits
}

// A network fault or a 5xx answer at start makes the gateway try getMe again. The start
// then works, with one warning and one line when getMe works.
func TestAddTelegramRetriesGetMe(t *testing.T) {
	for _, c := range []struct {
		name string
		fail func(http.ResponseWriter)
	}{
		{"502 JSON", fail502},
		{"503 not JSON", fail503HTML},
		{"connection drop", failDrop},
	} {
		t.Run(c.name, func(t *testing.T) {
			url, getMes := flakyBotAPI(t, 3, c.fail)
			a := gatewayApp(t, url, "telegram:\n  enabled: true\n  bot_token: T\n")
			var logs bytes.Buffer
			a.Log = slog.New(slog.NewTextHandler(&logs, nil))
			waits := recordWaits(a)
			ch, err := a.AddTelegram(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if ch.Bot.Username != "tether_bot" || getMes.Load() != 4 {
				t.Fatal(ch.Bot.Username, getMes.Load())
			}
			if !slices.Equal(*waits, []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}) {
				t.Fatal(*waits)
			}
			if n := strings.Count(logs.String(), "getMe failed"); n != 1 {
				t.Fatalf("want one warning, got %d:\n%s", n, logs.String())
			}
			if n := strings.Count(logs.String(), "getMe works again"); n != 1 {
				t.Fatalf("want one line when getMe works, got %d:\n%s", n, logs.String())
			}
		})
	}
}

// A 401 or a 404 answer is a bad token. The start stops at once, with no wait.
func TestAddTelegramBadTokenNoRetry(t *testing.T) {
	for _, code := range []int{401, 404} {
		fail := func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_, _ = fmt.Fprintf(w, `{"ok":false,"error_code":%d,"description":"Unauthorized"}`, code)
		}
		url, getMes := flakyBotAPI(t, 100, fail)
		a := gatewayApp(t, url, "telegram:\n  enabled: true\n  bot_token: T\n")
		waits := recordWaits(a)
		if _, err := a.AddTelegram(ctx); err == nil || !strings.Contains(err.Error(), "getMe") {
			t.Fatalf("%d: %v", code, err)
		}
		if len(*waits) != 0 || getMes.Load() != 1 {
			t.Fatalf("%d: a bad token must not get a retry: waits %v, calls %d", code, *waits, getMes.Load())
		}
		if len(a.Gateway().Channels) != 0 {
			t.Fatal("a failed check must not add the channel")
		}
	}
}

// The end of the context during the back-off stops the retry.
func TestAddTelegramRetryStopsWithContext(t *testing.T) {
	url, getMes := flakyBotAPI(t, 100, fail502)
	a := gatewayApp(t, url, "telegram:\n  enabled: true\n  bot_token: T\n")
	n := 0
	a.getMeWait = func(context.Context, time.Duration) error {
		n++
		if n == 2 {
			return context.Canceled
		}
		return nil
	}
	_, err := a.AddTelegram(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if getMes.Load() != 2 {
		t.Fatal(getMes.Load())
	}
}

func TestAddTelegramWiresChannelCronAndPrompts(t *testing.T) {
	url, calls, mu := fakeBotAPI(t, true)
	a := gatewayApp(t, url, "telegram:\n  enabled: true\n  bot_token: T\n  cron_thread: \"9\"\n")
	ch, err := a.AddTelegram(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ch.Bot.Username != "tether_bot" || a.Gateway().Channels["telegram"] != gateway.Channel(ch) || a.Telegram != ch {
		t.Fatalf("%+v", ch)
	}
	if ch.Inbox == nil || ch.Out == nil || ch.UI == nil || ch.Pair == nil {
		t.Fatalf("%+v", ch)
	}
	// The cron deliverer sends through the channel and finds the home channel.
	if err := a.Sched.Deliver.Send(ctx, cron.Target{Source: "telegram", ChatID: "5"}, "done", nil, false); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	sent := strings.Join(*calls, " ")
	mu.Unlock()
	if !strings.Contains(sent, "sendMessage") {
		t.Fatal(sent)
	}
	if _, ok := a.Sched.Deliver.Home(ctx, true); ok {
		t.Fatal("no home is set yet")
	}
	if err := telegram.SetHome(ctx, a.DB, "-100", "17585"); err != nil {
		t.Fatal(err)
	}
	if to, ok := a.Sched.Deliver.Home(ctx, true); !ok || to.ChatID != "-100" || to.ThreadID != "9" {
		t.Fatalf("%+v", to)
	}
	// A Telegram session asks in its own chat with buttons.
	env := a.NewEnv(&sessions.Session{ID: "s1", Key: "telegram:dm:5", Source: "telegram", ChatID: "5", Kind: "chat"}, "telegram")
	ui, ok := env.Ask.(*telegram.ChatUI)
	if !ok || ui.ChatID != 5 || env.Gate.(tools.GateApprover).Prompter != security.Prompter(ui) {
		t.Fatalf("%+v", env)
	}
	// A forum topic shares one session. The prompt UI gets the user of the turn, not the user
	// who created the session.
	topicSess := &sessions.Session{ID: "s2", Key: "telegram:group:-100:17585", Source: "telegram", ChatID: "-100",
		ThreadID: "17585", UserID: "7", Kind: "chat"}
	if ui, ok := a.NewTurnEnv(topicSess, "telegram", "8").Ask.(*telegram.ChatUI); !ok || ui.UserID != "8" || ui.ThreadID != "17585" {
		t.Fatalf("%+v", ui)
	}
	if ui, ok := a.NewEnv(topicSess, "telegram").Ask.(*telegram.ChatUI); !ok || ui.UserID != "" {
		t.Fatalf("%+v", ui)
	}
	if a.Deps().NewTurnEnv == nil {
		t.Fatal("Deps has no NewTurnEnv")
	}
	if info := a.Agent.ChatInfo(&sessions.Session{Source: "telegram", Key: "telegram:group:-1", ChatID: "-1"}); !strings.Contains(info, "@tether_bot") {
		t.Fatal(info)
	}
}

func TestAddTelegramWiresStickerInbox(t *testing.T) {
	url, _, _ := fakeBotAPI(t, true)
	a := gatewayApp(t, url, "telegram:\n  enabled: true\n  bot_token: T\n")
	ch, err := a.AddTelegram(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ch.Inbox.Stickers.(*telegram.KVStickers); !ok || ch.Inbox.Describe != nil {
		t.Fatalf("stickers %T, describe set %v", ch.Inbox.Stickers, ch.Inbox.Describe != nil)
	}
	v := gatewayApp(t, url, "telegram:\n  enabled: true\n  bot_token: T\nagent:\n  vision_provider: primary\n")
	vch, err := v.AddTelegram(ctx)
	if err != nil || vch.Inbox.Describe == nil {
		t.Fatalf("a vision provider must set Describe: %v", err)
	}
}

// clearMediaEnv hides the TETHER_MEDIA_* variables of the test process. An empty value is not set.
func clearMediaEnv(t *testing.T) {
	t.Helper()
	for _, v := range []string{"TETHER_MEDIA_DELIVERY_STRICT", "TETHER_MEDIA_ALLOW_DIRS",
		"TETHER_MEDIA_TRUST_RECENT_FILES", "TETHER_MEDIA_TRUST_RECENT_SECONDS"} {
		t.Setenv(v, "")
	}
}

func TestAddTelegramUsesConfigLimits(t *testing.T) {
	clearMediaEnv(t)
	url, _, _ := fakeBotAPI(t, true)
	a := gatewayApp(t, url, "telegram:\n  enabled: true\n  bot_token: T\n"+
		"  api_timeout_s: 70\n  upload_timeout_s: 400\n  rich_media_timeout_s: 90\n"+
		"  inline_text_max_bytes: 4096\n  sticker_describe_timeout_s: 12\n"+
		"  voice_convert_timeout_s: 45\n  pairing_code_ttl_s: 600\n"+
		"agent:\n  tool_preview_chars: 64\n"+
		"gateway:\n  media_delivery_strict: true\n  media_trust_recent_s: 120\n")
	ch, err := a.AddTelegram(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ch.C.CallTimeout != 70*time.Second || ch.C.UploadTimeout != 400*time.Second {
		t.Fatalf("client call %v, upload %v", ch.C.CallTimeout, ch.C.UploadTimeout)
	}
	if ch.Pair.CodeTTL != 10*time.Minute {
		t.Fatalf("pairing code TTL %v", ch.Pair.CodeTTL)
	}
	in := ch.Inbox
	if in.RichMediaLimit != 90*time.Second || in.InlineTextMaxBytes != 4096 || in.DescribeTimeout != 12*time.Second {
		t.Fatalf("inbox rich %v, inline %d, describe %v", in.RichMediaLimit, in.InlineTextMaxBytes, in.DescribeTimeout)
	}
	if ch.ToolPreviewChars != 64 {
		t.Fatalf("tool preview chars %d", ch.ToolPreviewChars)
	}
	if ch.Out.ConvertVoice == nil {
		t.Fatal("the sender has no voice converter")
	}
	if !ch.Media.Strict || ch.Media.TrustRecent != 2*time.Minute {
		t.Fatalf("media strict %v, trust recent %v", ch.Media.Strict, ch.Media.TrustRecent)
	}
}

func TestAddTelegramKeepsDefaultLimits(t *testing.T) {
	clearMediaEnv(t)
	url, _, _ := fakeBotAPI(t, true)
	a := gatewayApp(t, url, "telegram:\n  enabled: true\n  bot_token: T\n")
	ch, err := a.AddTelegram(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ch.C.CallTimeout != time.Minute || ch.C.UploadTimeout != 5*time.Minute || ch.Pair.CodeTTL != time.Hour {
		t.Fatalf("client call %v, upload %v, TTL %v", ch.C.CallTimeout, ch.C.UploadTimeout, ch.Pair.CodeTTL)
	}
	if ch.Inbox.RichMediaLimit != 2*time.Minute || ch.Inbox.InlineTextMaxBytes != 102400 ||
		ch.Inbox.DescribeTimeout != 30*time.Second || ch.ToolPreviewChars != 40 {
		t.Fatalf("inbox %+v, preview %d", ch.Inbox, ch.ToolPreviewChars)
	}
	if ch.Media.Strict || ch.Media.TrustRecent != 10*time.Minute {
		t.Fatalf("media strict %v, trust recent %v", ch.Media.Strict, ch.Media.TrustRecent)
	}
}

func TestAddTelegramPacesOneSharedClient(t *testing.T) {
	url, _, _ := fakeBotAPI(t, true)
	a := gatewayApp(t, url, "telegram:\n  enabled: true\n  bot_token: T\n")
	ch, err := a.AddTelegram(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ch.C.Pace == nil {
		t.Fatal("the gateway client must pace the calls of each chat")
	}
	if ch.Inbox.C != ch.C || ch.Out.C != ch.C || ch.UI.C != ch.C {
		t.Fatal("all consumers of the channel must share one client, so they share one pace")
	}
}

func TestDelegationAndOptionalTools(t *testing.T) {
	a := newApp(t)
	if _, ok := a.Registry.Get("delegate_task"); !ok || a.Delegator == nil {
		t.Fatal("delegate_task must be registered")
	}
	if a.Batches != nil {
		t.Fatal("the chat role has no background batches")
	}
	if _, ok := a.Registry.Get("view_image"); ok {
		t.Fatal("view_image needs a vision provider")
	}
	_, hasRun := a.Registry.Get("execute_code")
	if _, err := exec.LookPath("python3"); (err == nil) != hasRun {
		t.Fatalf("execute_code must exist exactly when python3 exists: %v", hasRun)
	}
	if a.Deps().CancelKey == nil {
		t.Fatal("Deps.CancelKey must be set")
	}
	a.Deps().CancelKey("cli:t") // no batches: does nothing

	g := gatewayApp(t, "", "")
	if g.Batches == nil || g.Delegator.Batches != g.Batches {
		t.Fatal("the gateway role runs background batches")
	}
	hctx, stop := context.WithCancel(ctx)
	g.Housekeeping(hctx)
	stop()

	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t))
	b, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	vcfg := strings.Replace(string(b), "    model: m\n", "    model: m\n    vision: true\n", 1)
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(vcfg), 0o600); err != nil {
		t.Fatal(err)
	}
	v, err := New(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	if _, ok := v.Registry.Get("view_image"); !ok {
		t.Fatal("view_image must exist with a vision provider")
	}
}

func TestNewEnvProgress(t *testing.T) {
	a := newApp(t)
	// The CLI env has no progress function: gateway.Deps.Turn sends the child lines
	// through the CLI sink, under the lock of the sink.
	if a.NewEnv(&sessions.Session{ID: "s1", Key: "cli:t"}, "cli").Progress != nil {
		t.Fatal("the CLI env must not write the progress lines past the sink")
	}
	url, _, _ := fakeBotAPI(t, true)
	g := gatewayApp(t, url, "telegram:\n  enabled: true\n  bot_token: T\n")
	if _, err := g.AddTelegram(ctx); err != nil {
		t.Fatal(err)
	}
	tg := g.NewEnv(&sessions.Session{ID: "s2", Key: "telegram:dm:5", Source: "telegram", ChatID: "5"}, "telegram")
	if tg.Progress == nil {
		t.Fatal("a Telegram env must route the child lines to the status message")
	}
	// No turn runs, so nothing happens.
	tg.Progress(1, "1/2", "read_file", "x")
}

func TestCloseWaitsForTheMCPReaper(t *testing.T) {
	old := mcpReapEvery
	mcpReapEvery = time.Millisecond
	defer func() { mcpReapEvery = old }()
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t))
	a, err := New(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	// Let the reaper run some times, so that the race detector sees its reads of the manager.
	time.Sleep(30 * time.Millisecond)
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if a.MCP != nil || a.mcpStop != nil {
		t.Fatal("Close must stop MCP")
	}
}

// sessionApprover answers each approval question with "This session".
type sessionApprover struct{}

func (sessionApprover) PromptApproval(context.Context, security.ApprovalRequest) (security.Scope, error) {
	return security.ScopeSession, nil
}

func TestNewAndDeleteFreeSessionState(t *testing.T) {
	a := newCardApp(t)
	old, err := a.Store.Create(ctx, sessions.Session{Key: "cli:t", Source: "cli", Kind: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	const cmd = "rm -rf /tmp/tether-app-none"
	req := security.ApprovalRequest{SessionID: old.ID, SessionKey: old.Key, Kind: "chat", Command: cmd}
	prime := func() {
		_ = a.NewEnv(old, "cli")
		if err := a.Gate.Check(ctx, req, sessionApprover{}); err != nil {
			t.Fatal(err)
		}
		a.Agent.Prompts.Get(ctx, old, agent.PromptKey{SessionID: old.ID}, "cli")
		if a.Agent.Prompts.Len() != 1 {
			t.Fatal("the prompt is not cached")
		}
		// A turn keeps the review data of the session.
		if _, err := a.Agent.RunTurn(ctx, agent.Turn{Session: old, UserText: "hi", Env: a.NewEnv(old, "cli")}); err != nil {
			t.Fatal(err)
		}
		if a.Agent.Reviews.Len() != 1 {
			t.Fatal("the turn kept no review data")
		}
	}
	freed := func(how string) {
		t.Helper()
		a.statesMu.Lock()
		_, kept := a.states[old.ID]
		a.statesMu.Unlock()
		if kept {
			t.Fatal(how, "must free the state of the session")
		}
		if err := a.Gate.Check(ctx, req, nil); err == nil {
			t.Fatal(how, "must reset the session answers of the approval gate")
		}
		if a.Agent.Prompts.Len() != 0 {
			t.Fatal(how, "must forget the frozen prompt")
		}
		if a.Agent.Reviews.Len() != 0 {
			t.Fatal(how, "must forget the review data")
		}
	}

	prime()
	a.Deps().BeforeNew(ctx, old)
	freed("/new")

	prime()
	a.ForgetSession(old.ID)
	freed("/delete")
}

func TestHousekeepingPrunesOldAutomaticSessions(t *testing.T) {
	a := newApp(t)
	now := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	a.clock = func() time.Time { return now }
	day := 24 * time.Hour
	mk := func(kind, source string, age time.Duration) *sessions.Session {
		t.Helper()
		s, err := a.Store.Create(ctx, sessions.Session{Source: source, Kind: kind})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.DB.ExecContext(ctx, `UPDATE sessions SET last_active = ? WHERE id = ?`, now.Add(-age).UnixMilli(), s.ID); err != nil {
			t.Fatal(err)
		}
		return s
	}
	oldCron := mk("cron", "cron", 91*day)
	oldSub := mk(agent.KindSubagent, "telegram", 200*day)
	oldReview := mk(agent.KindReview, "cli", 91*day)
	newCron := mk("cron", "cron", 89*day)
	oldChat := mk("chat", "telegram", 500*day)
	_ = a.NewEnv(oldCron, "cron")

	hctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.Housekeeping(hctx)

	for _, s := range []*sessions.Session{oldCron, oldSub, oldReview} {
		if _, err := a.Store.Get(ctx, s.ID); err == nil {
			t.Fatalf("the old %s session must be deleted", s.Kind)
		}
	}
	for _, s := range []*sessions.Session{newCron, oldChat} {
		if _, err := a.Store.Get(ctx, s.ID); err != nil {
			t.Fatalf("the %s session must stay: %v", s.Kind, err)
		}
	}
	a.statesMu.Lock()
	_, kept := a.states[oldCron.ID]
	a.statesMu.Unlock()
	if kept {
		t.Fatal("the prune must free the state of a deleted session")
	}
}

func TestHousekeepingRetentionZeroKeepsAll(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t), "sessions:\n  retention_days: 0\n")
	a, err := New(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	s, err := a.Store.Create(ctx, sessions.Session{Source: "cron", Kind: "cron"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.DB.ExecContext(ctx, `UPDATE sessions SET last_active = 0 WHERE id = ?`, s.ID); err != nil {
		t.Fatal(err)
	}
	hctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.Housekeeping(hctx)
	if _, err := a.Store.Get(ctx, s.ID); err != nil {
		t.Fatalf("retention_days 0 must keep all sessions: %v", err)
	}
}

func TestCronChatIDs(t *testing.T) {
	jobs := []cron.Job{
		{Deliver: "telegram:-100:9"},
		{Deliver: "telegram:-200"},
		{Deliver: "", Origin: cron.Origin{Source: "telegram", ChatID: "-300"}},
		{Deliver: "origin", Origin: cron.Origin{Source: "telegram", ChatID: "-400"}},
		{Deliver: "origin", Origin: cron.Origin{Source: "cli"}},
		{Deliver: "local", Origin: cron.Origin{Source: "telegram", ChatID: "-500"}},
		{Deliver: "telegram:"},
	}
	if got := cronChatIDs(jobs); !slices.Equal(got, []string{"-100", "-200", "-300", "-400"}) {
		t.Fatal(got)
	}
}

func TestGateInGatewayOnlyForGatewayRole(t *testing.T) {
	keepCommandTable(t)
	for _, role := range []Role{RoleGateway, RoleChat} {
		dir := t.TempDir()
		writeConfig(t, dir, fakeProviderURL(t))
		a, err := New(ctx, Options{DataDir: dir, Role: role})
		if err != nil {
			t.Fatal(err)
		}
		if a.Gate.InGateway != (role == RoleGateway) {
			t.Fatalf("gateway role %v: Gate.InGateway %v", role, a.Gate.InGateway)
		}
		a.Close()
	}
}

func TestGatewayToolsGetInGateway(t *testing.T) {
	keepCommandTable(t)
	for _, role := range []Role{RoleGateway, RoleChat} {
		dir := t.TempDir()
		writeConfig(t, dir, fakeProviderURL(t))
		a, err := New(ctx, Options{DataDir: dir, Role: role})
		if err != nil {
			t.Fatal(err)
		}
		term, ok := a.Registry.Get("terminal")
		if !ok || term.(*tools.TerminalTool).InGateway != (role == RoleGateway) {
			t.Fatalf("terminal, gateway role %v", role)
		}
		if code, ok := a.Registry.Get("execute_code"); ok && code.(tools.ExecuteCodeTool).InGateway != (role == RoleGateway) {
			t.Fatalf("execute_code, gateway role %v", role)
		}
		a.Close()
	}
}

// Only the gateway role builds the background batches, and delegate_task gets them.
func TestBatchesOnlyInGatewayRole(t *testing.T) {
	keepCommandTable(t)
	for _, role := range []Role{RoleChat, RoleGateway} {
		dir := t.TempDir()
		writeConfig(t, dir, fakeProviderURL(t))
		a, err := New(ctx, Options{DataDir: dir, Role: role})
		if err != nil {
			t.Fatal(err)
		}
		if (a.Batches != nil) != (role == RoleGateway) || (a.Delegator.Batches != nil) != (role == RoleGateway) {
			t.Fatalf("role %v: batches %v", role, a.Batches != nil)
		}
		a.Close()
	}
}

// fakeChannel is a "telegram" channel that drops each message.
type fakeChannel struct{}

func (fakeChannel) Name() string                                                 { return "telegram" }
func (fakeChannel) Run(context.Context, *gateway.Gateway) error                  { return nil }
func (fakeChannel) Send(context.Context, gateway.Target, gateway.Outbound) error { return nil }

// userTexts returns the user texts of a session in order.
func userTexts(t *testing.T, a *App, sessionID string) []string {
	t.Helper()
	msgs, err := a.Store.Messages(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range msgs {
		if m.Msg.Role == "user" {
			out = append(out, m.Msg.Content)
		}
	}
	return out
}

// resumeApp returns a gateway-role App with a fake channel, an active session on key, and
// a fresh marker of the key with one queued text.
func resumeApp(t *testing.T, key string) (*App, *sessions.Session) {
	t.Helper()
	a := gatewayApp(t, "", "")
	a.Gateway().Channels["telegram"] = fakeChannel{}
	sess, err := a.Store.ActiveOrCreate(ctx, key, sessions.Session{Source: "telegram", ChatID: "5", Kind: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Store.UpsertMarker(ctx, key, sess.ID, []sessions.QueuedText{{Text: "queued one"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	return a, sess
}

func TestHousekeepingResumesBeforeLostBatches(t *testing.T) {
	const key = "telegram:dm:5"
	a, sess := resumeApp(t, key)
	if _, err := a.DB.ExecContext(ctx, `INSERT INTO delegation_batches (id, parent_session_key, parent_session_id, background, status, tasks, created_at)
		VALUES ('bg_1', ?, ?, 1, 'running', '[]', 1)`, key, sess.ID); err != nil {
		t.Fatal(err)
	}
	hctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.Housekeeping(hctx)
	want := []string{agent.ResumeNote, "queued one", agent.FormatBatchLost("bg_1")}
	end := time.Now().Add(5 * time.Second)
	for len(userTexts(t, a, sess.ID)) < len(want) && time.Now().Before(end) {
		time.Sleep(10 * time.Millisecond)
	}
	if !a.Gateway().Wait(5 * time.Second) {
		t.Fatal("wait")
	}
	if got := userTexts(t, a, sess.ID); !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
}

func TestHousekeepingReadsAliveAtBeforeTheHeartbeat(t *testing.T) {
	const key = "telegram:dm:5"
	a, sess := resumeApp(t, key)
	// The last gateway was alive 2 h ago. The marker time is new, but the cut decides.
	if err := a.DB.KVSet(ctx, "gateway.alive_at", strconv.FormatInt(time.Now().Add(-2*time.Hour).UnixMilli(), 10)); err != nil {
		t.Fatal(err)
	}
	hctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.Housekeeping(hctx)
	if !a.Gateway().Wait(5 * time.Second) {
		t.Fatal("wait")
	}
	if got := userTexts(t, a, sess.ID); len(got) != 0 {
		t.Fatalf("an old cut must not resume: %q", got)
	}
	if ms, err := a.Store.Markers(ctx); err != nil || len(ms) != 0 {
		t.Fatal(ms, err)
	}
}

// The heartbeat functions need only the database.
func TestAliveAtFunctions(t *testing.T) {
	d := dbtest.Open(t)
	if _, ok := AliveAt(ctx, d); ok {
		t.Fatal("no gateway wrote a heartbeat")
	}
	before := time.Now().Truncate(time.Millisecond)
	if err := WriteAliveAt(ctx, d); err != nil {
		t.Fatal(err)
	}
	at, ok := AliveAt(ctx, d)
	if !ok || at.Before(before) {
		t.Fatal(at, ok)
	}
	if err := d.KVSet(ctx, "gateway.alive_at", "not a number"); err != nil {
		t.Fatal(err)
	}
	if _, ok := AliveAt(ctx, d); ok {
		t.Fatal("a value that is not a number gives false")
	}
}

func TestHeartbeatWritesAliveAt(t *testing.T) {
	old := heartbeatEvery
	heartbeatEvery = 20 * time.Millisecond
	t.Cleanup(func() { heartbeatEvery = old })
	a := newApp(t)
	if _, ok := AliveAt(ctx, a.DB); ok {
		t.Fatal("AliveAt must be false before any write")
	}
	if err := a.DB.KVSet(ctx, "gateway.alive_at", "x"); err != nil {
		t.Fatal(err)
	}
	if at, ok := AliveAt(ctx, a.DB); ok || !at.IsZero() {
		t.Fatal("an unparsable value must give false:", at)
	}
	start := time.Now().Add(-time.Millisecond)
	hctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.Housekeeping(hctx)
	first, ok := AliveAt(ctx, a.DB)
	if !ok || first.Before(start) {
		t.Fatal("Housekeeping must write alive_at:", first, ok)
	}
	end := time.Now().Add(5 * time.Second)
	for {
		if at, _ := AliveAt(ctx, a.DB); at.After(first) {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the heartbeat did not write alive_at again")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// ackRenderer keeps the command replies of a turn.
type ackRenderer struct {
	gateway.NopRenderer
	mu   sync.Mutex
	acks []string
}

func (*ackRenderer) Delta(string)             {}
func (*ackRenderer) ToolStart(string, string) {}
func (*ackRenderer) ToolEnd(string, bool)     {}
func (*ackRenderer) Boundary()                {}
func (*ackRenderer) Notice(string)            {}
func (*ackRenderer) Done(string, error)       {}
func (r *ackRenderer) AckReplyHandle(rep gateway.Reply) gateway.AckHandle {
	r.Ack(rep.Text)
	return nil
}
func (r *ackRenderer) Ack(text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.acks = append(r.acks, text)
}

// handleCommand runs text on key through the gateway of a and returns the replies.
func handleCommand(t *testing.T, a *App, key, text string) []string {
	t.Helper()
	r := &ackRenderer{}
	in := gateway.Inbound{Key: key, Source: "telegram", ChatID: "42", ThreadID: "7", Text: text, IsText: true, Owner: true}
	if err := a.Gateway().Handle(ctx, in, func() gateway.Renderer { return r }); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.acks)
}

func TestRestartRequestWritesTargetAndSignals(t *testing.T) {
	a := gatewayApp(t, "", "")
	a.Gateway().Channels["telegram"] = fakeChannel{}
	const key = "telegram:group:42:7"
	if _, err := a.Store.ActiveOrCreate(ctx, key, sessions.Session{Source: "telegram", ChatID: "42", ThreadID: "7", Kind: "chat"}); err != nil {
		t.Fatal(err)
	}
	start := time.Now().Add(-time.Millisecond)
	if got := handleCommand(t, a, key, "/restart"); !slices.Equal(got, []string{"♻ **Restarting**\nThe gateway restarts now."}) {
		t.Fatalf("%q", got)
	}
	v, ok, err := a.DB.KVGet(ctx, RestartNotifyKey)
	if err != nil || !ok {
		t.Fatal("no restart notify:", ok, err)
	}
	var got struct {
		Source   string `json:"source"`
		ChatID   string `json:"chat_id"`
		ThreadID string `json:"thread_id"`
		At       *int64 `json:"at"`
	}
	if err := json.Unmarshal([]byte(v), &got); err != nil {
		t.Fatal(err, v)
	}
	if got.Source != "telegram" || got.ChatID != "42" || got.ThreadID != "7" || got.At == nil {
		t.Fatal(v)
	}
	if at := time.UnixMilli(*got.At); at.Before(start) || at.After(time.Now()) {
		t.Fatal("at is not now:", v)
	}
	select {
	case req := <-a.Restarts():
		if req != (StopRequest{Reason: "restart", Key: key}) {
			t.Fatalf("%+v", req)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no stop request")
	}
	if a.MarkStopping() {
		t.Fatal("the restart must mark the stop")
	}
	if got := handleCommand(t, a, key, "/restart"); !slices.Equal(got, []string{"⏳ **Restart in progress**\nThe gateway already stops. Wait for it."}) {
		t.Fatalf("%q", got)
	}
	select {
	case req := <-a.Restarts():
		t.Fatalf("a second restart must send nothing: %+v", req)
	default:
	}
}

func TestMarkStoppingFirstCallerOnly(t *testing.T) {
	a := newApp(t)
	if !a.MarkStopping() || a.MarkStopping() {
		t.Fatal("only the first call must return true")
	}
}

func TestNoRestartCommandInChatRole(t *testing.T) {
	// The command table is global. A gateway-role test can leave /restart in it, so a
	// marker command must stay the same.
	prev, had := gateway.Commands()["restart"]
	if had {
		gateway.Register(gateway.Command{Name: "restart", Help: "marker", Run: func(context.Context, *gateway.CommandCtx, string) error { return nil }})
		t.Cleanup(func() { gateway.Register(prev) })
	}
	newApp(t)
	cmd, ok := gateway.Commands()["restart"]
	if had && cmd.Help != "marker" || !had && ok {
		t.Fatalf("the chat role must not register /restart: %+v", cmd)
	}
}

// TestGatewayAppRestoresTheCommandTable checks that a gateway-role test leaves no
// /restart in the global command table.
func TestGatewayAppRestoresTheCommandTable(t *testing.T) {
	_, had := gateway.Commands()["restart"]
	t.Run("gateway role", func(t *testing.T) {
		gatewayApp(t, "", "")
		if _, ok := gateway.Commands()["restart"]; !ok {
			t.Fatal("the gateway role must register /restart")
		}
	})
	if _, ok := gateway.Commands()["restart"]; ok != had {
		t.Fatalf("/restart in the table: %v, before the test: %v", ok, had)
	}
}

// Deps.Skills reads the skill folders on each call. app.New does not call it, so a skill
// that is new after New is visible.
func TestDepsSkillsReadsTheCatalog(t *testing.T) {
	a := newApp(t)
	d := a.Deps()
	if d.Skills == nil {
		t.Fatal("Deps.Skills is not set")
	}
	sd := filepath.Join(a.Skills.Dir, "test-skill-cmd")
	if err := os.MkdirAll(sd, 0o755); err != nil {
		t.Fatal(err)
	}
	md := "---\nname: test-skill-cmd\ndescription: A test skill.\n---\nDo the test.\n"
	if err := os.WriteFile(filepath.Join(sd, "SKILL.md"), []byte(md), 0o644); err != nil {
		t.Fatal(err)
	}
	list, _, err := d.Skills()
	if err != nil || !slices.ContainsFunc(list, func(s skills.Skill) bool { return s.Name == "test-skill-cmd" }) {
		t.Fatal(list, err)
	}
}

// acpBlock turns on ACP with one claude-code agent. The command does not exist: New
// must start no adapter process, so New must not fail.
const acpBlock = "acp:\n  enabled: true\n  workdir_allowlist: [/srv/projects]\n" +
	"  agents:\n    claude-code:\n      command: [/nonexistent/claude-agent-acp]\n"

// acpApp returns an App of the chat role with acpBlock.
func acpApp(t *testing.T, url string) *App {
	t.Helper()
	dir := t.TempDir()
	writeConfig(t, dir, url, acpBlock)
	a, err := New(ctx, Options{DataDir: dir, Version: "1.2.3"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	return a
}

func TestACPDisabledRegistersNoTool(t *testing.T) {
	a := newApp(t)
	if a.ACP != nil {
		t.Fatal("acp.enabled is false by default, so no manager")
	}
	if _, ok := a.Registry.Get("acp_delegate"); ok {
		t.Fatal("acp_delegate must not be registered")
	}
}

// acp.enabled: true with no enabled agent: the tool is not registered and the app starts.
func TestACPEnabledWithoutAgentStarts(t *testing.T) {
	for _, extra := range []string{
		"acp:\n  enabled: true\n  workdir_allowlist: [/srv/projects]\n",
		"acp:\n  enabled: true\n  agents:\n    claude-code:\n      enabled: false\n",
	} {
		dir := t.TempDir()
		writeConfig(t, dir, fakeProviderURL(t), extra)
		a, err := New(ctx, Options{DataDir: dir})
		if err != nil {
			t.Fatal(extra, err)
		}
		if a.ACP != nil {
			t.Fatal(extra, "no enabled agent, so no manager")
		}
		if _, ok := a.Registry.Get("acp_delegate"); ok {
			t.Fatal(extra, "acp_delegate must not be registered")
		}
		if err := a.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestACPEnabledRegistersTool(t *testing.T) {
	a := acpApp(t, fakeProviderURL(t))
	if a.ACP == nil {
		t.Fatal("acp.enabled with an enabled agent must build the manager")
	}
	tl, ok := a.Registry.Get("acp_delegate")
	if !ok {
		t.Fatal("acp_delegate is not registered")
	}
	if tl.Toolset() != "delegation" || tl.ParallelSafe() {
		t.Fatalf("toolset %q, parallel-safe %v", tl.Toolset(), tl.ParallelSafe())
	}
}

// beforeNew (/new, /reset) and the AfterDelete func (/delete) close the ACP sessions.
// ForgetSession also runs after each cron run and for pruned ids, so it must not close them.
func TestACPClosedOnNewAndDeleteOnly(t *testing.T) {
	a := acpApp(t, fakeProviderURL(t))
	if a.closeACP == nil {
		t.Fatal("New must set closeACP to the Close of the manager")
	}
	var closed []string
	a.closeACP = func(id string) { closed = append(closed, id) }
	a.beforeNew(ctx, &sessions.Session{ID: "old", Kind: "chat"})
	a.Deps().AfterDelete("gone")
	a.ForgetSession("cron-run")
	if !slices.Equal(closed, []string{"old", "gone"}) {
		t.Fatal(closed)
	}
}

func TestACPCloseIsNilSafe(t *testing.T) {
	a := newApp(t)
	a.beforeNew(ctx, &sessions.Session{ID: "old", Kind: "chat"})
	a.Deps().AfterDelete("gone")
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
}

// A cron run must not see acp_delegate. A chat turn with the same app sees it.
func TestCronTurnHidesACPDelegate(t *testing.T) {
	sse, err := os.ReadFile("../provider/testdata/openai_text_stream.sse")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(sse)
	}))
	t.Cleanup(srv.Close)
	keepCommandTable(t)
	dir := t.TempDir()
	writeConfig(t, dir, srv.URL, acpBlock)
	a, err := New(ctx, Options{DataDir: dir, Role: RoleGateway})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	last := func() string {
		mu.Lock()
		defer mu.Unlock()
		return bodies[len(bodies)-1]
	}
	// The delegate_task text names acp_delegate, so look for the tool name field.
	const toolName = `"name":"acp_delegate"`

	chat, err := a.Store.Create(ctx, sessions.Session{Source: "cli", Kind: "chat", Key: "cli:t"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Agent.RunTurn(ctx, agent.Turn{Session: chat, UserText: "hi",
		Toolsets: tools.Resolve(a.Cfg.Toolsets["cli"], nil, nil), Env: a.NewEnv(chat, "cli")}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(last(), toolName) {
		t.Fatal("a chat turn must see acp_delegate")
	}

	job, err := a.Store.Create(ctx, sessions.Session{Source: "cron", Kind: "cron", Key: "cron:j1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.cronTurn(ctx, cron.CronTurn{Session: job, Text: "report"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(last(), toolName) {
		t.Fatal("a cron run must not see acp_delegate")
	}
}

func TestRestartStateCodingTasks(t *testing.T) {
	// No manager: no coding task.
	a := gatewayApp(t, "", "")
	st, _ := a.requestRestart(ctx, "telegram:1", gateway.Target{})
	if st.CodingTasks != nil {
		t.Fatal(st.CodingTasks)
	}
	// A manager with no running Prompt: no coding task.
	b := gatewayApp(t, "", acpBlock)
	if b.ACP == nil {
		t.Fatal("acpBlock must build the manager")
	}
	st, _ = b.requestRestart(ctx, "telegram:1", gateway.Target{})
	if len(st.CodingTasks) != 0 {
		t.Fatal(st.CodingTasks)
	}
}

func TestAppWiresSkillEnvStatus(t *testing.T) {
	a := newApp(t)
	tool, ok := a.Registry.Get("skill_view")
	if !ok || tool.(tools.SkillViewTool).EnvStatus == nil {
		t.Fatal("skill_view has no EnvStatus")
	}
	d := a.Deps()
	if d.EnvStatus == nil {
		t.Fatal("Deps has no EnvStatus")
	}
	if got := d.EnvStatus([]string{"TETHER_TEST_MISSING"}); !slices.Equal(got, []string{"not set"}) {
		t.Fatalf("got %q", got)
	}
}

func TestNewSetsProtectedPathsOnMediaTools(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t), "agent:\n  vision_provider: primary\n")
	a, err := New(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	want := filepath.Join(dir, ".env")
	if !slices.Contains(a.Media.Protected, want) {
		t.Fatal("transcribe_audio must get the protected paths:", a.Media.Protected)
	}
	vt, ok := a.Registry.Get("view_image")
	if !ok {
		t.Fatal("view_image must exist with a vision provider")
	}
	if !slices.Contains(vt.(tools.VisionTool).Protected, want) {
		t.Fatal("view_image must get the protected paths")
	}
}

func TestNewTightensDataDirModes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix modes")
	}
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t))
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "state.db")
	// An empty file is a valid empty SQLite database.
	if err := os.WriteFile(dbPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dbPath, 0o644); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	a, err := New(ctx, Options{DataDir: dir, LogStderr: true, LogWriter: &logs})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("data folder mode: %v %v", fi.Mode().Perm(), err)
	}
	if fi, err := os.Stat(dbPath); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("state.db mode: %v %v", fi.Mode().Perm(), err)
	}
	if fi, err := os.Stat(dbPath + "-wal"); err == nil && fi.Mode().Perm()&0o077 != 0 {
		t.Fatalf("state.db-wal mode: %v", fi.Mode().Perm())
	}
	out := logs.String()
	for _, want := range []string{"data folder: mode changed to 0700", `"old_mode":"0755"`, "database file: mode changed to 0600", `"old_mode":"0644"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("no %q in the log:\n%s", want, out)
		}
	}
}

func TestNewKeepsPrivateDataDirQuiet(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix modes")
	}
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t))
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	a, err := New(ctx, Options{DataDir: dir, LogStderr: true, LogWriter: &logs})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if strings.Contains(logs.String(), "mode changed") {
		t.Fatalf("a private data folder must log no mode change:\n%s", logs.String())
	}
}

func TestNewTightensNewDatabaseFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix modes")
	}
	oldMask := syscall.Umask(0o022)
	defer syscall.Umask(oldMask)
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t))
	a, err := New(ctx, Options{DataDir: dir, LogStderr: true, LogWriter: &bytes.Buffer{}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	for _, name := range []string{"state.db", "state.db-wal", "state.db-shm"} {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			if name == "state.db" {
				t.Fatal(err)
			}
			continue
		}
		if fi.Mode().Perm()&0o077 != 0 {
			t.Fatalf("%s mode: %v", name, fi.Mode().Perm())
		}
	}
}

// cronLimitsYAML sets each cron limit to a value that is not the default.
const cronLimitsYAML = "cron:\n  script_timeout_s: 900\n  agent_timeout_s: 1800\n  script_output_max_chars: 20000\n" +
	"  script_stderr_tail_lines: 40\n  tick_s: 10\n  grace_min_s: 60\n  grace_max_s: 3600\n" +
	"  run_history: 7\n  fail_streak_limit: 3\n" +
	"gateway:\n  housekeeping_interval_s: 3600\n"

func TestAppSetsCronLimitsFromConfig(t *testing.T) {
	a := gatewayApp(t, "", cronLimitsYAML)
	r := a.Sched.Runner
	if want := (cron.ScriptLimits{Timeout: 900 * time.Second, OutputMaxChars: 20000, StderrTailLines: 40}); r.Script != want {
		t.Fatalf("script limits %+v, want %+v", r.Script, want)
	}
	if r.AgentTimeout != 30*time.Minute {
		t.Fatalf("agent timeout %s", r.AgentTimeout)
	}
	if a.Sched.Tick != 10*time.Second || a.Sched.GraceMin != time.Minute || a.Sched.GraceMax != time.Hour {
		t.Fatalf("tick %s, grace %s to %s", a.Sched.Tick, a.Sched.GraceMin, a.Sched.GraceMax)
	}
	if a.Sched.LimitWaitMax != 691200*time.Second || a.Sched.EscapeName("a_b") != "a\\_b" || r.LimitText == nil {
		t.Fatalf("limit wait %s", a.Sched.LimitWaitMax)
	}
	if a.Cron.RunHistory != 7 || a.Cron.FailStreakLimit != 3 {
		t.Fatalf("cron store: run history %d, fail streak limit %d", a.Cron.RunHistory, a.Cron.FailStreakLimit)
	}
	ct, _ := a.Registry.Get("cronjob")
	tool := ct.(tools.CronJobTool)
	if tool.Tick != 10*time.Second || tool.GraceMin != time.Minute || tool.GraceMax != time.Hour {
		t.Fatalf("cronjob tool: tick %s, grace %s to %s", tool.Tick, tool.GraceMin, tool.GraceMax)
	}
	if got := a.housekeepingInterval(); got != time.Hour {
		t.Fatalf("housekeeping interval %s", got)
	}
}

func TestAppCronLimitsDefaults(t *testing.T) {
	a := gatewayApp(t, "", "")
	r := a.Sched.Runner
	if want := (cron.ScriptLimits{Timeout: 120 * time.Second, OutputMaxChars: 50000, StderrTailLines: 20}); r.Script != want {
		t.Fatalf("script limits %+v, want %+v", r.Script, want)
	}
	if r.AgentTimeout != 0 || a.Sched.Tick != 30*time.Second || a.Sched.GraceMin != 2*time.Minute || a.Sched.GraceMax != 2*time.Hour {
		t.Fatalf("agent %s, tick %s, grace %s to %s", r.AgentTimeout, a.Sched.Tick, a.Sched.GraceMin, a.Sched.GraceMax)
	}
	if a.Cron.RunHistory != 50 || a.Cron.FailStreakLimit != 10 {
		t.Fatalf("cron store: run history %d, fail streak limit %d", a.Cron.RunHistory, a.Cron.FailStreakLimit)
	}
	if a.Cron.Redact == nil {
		t.Fatal("cron store: no redactor, so cron_runs keeps secrets")
	}
	if got := a.housekeepingInterval(); got != 24*time.Hour {
		t.Fatalf("housekeeping interval %s", got)
	}
	// The chat role has no scheduler, but its cronjob tool and its store get the same values.
	chat := newApp(t)
	ct, _ := chat.Registry.Get("cronjob")
	tool := ct.(tools.CronJobTool)
	if tool.Tick != 30*time.Second || tool.GraceMin != 2*time.Minute || tool.GraceMax != 2*time.Hour {
		t.Fatalf("chat role cronjob tool: tick %s, grace %s to %s", tool.Tick, tool.GraceMin, tool.GraceMax)
	}
	if chat.Cron.RunHistory != 50 || chat.Cron.FailStreakLimit != 10 {
		t.Fatalf("chat role cron store: run history %d, fail streak limit %d", chat.Cron.RunHistory, chat.Cron.FailStreakLimit)
	}
}

// coreLimitsYAML sets each core limit to a value that is not the default.
const coreLimitsYAML = "provider:\n  failure_skip_s: 90\n  model_cache_ttl_s: 600\n  model_list_timeout_s: 20\n" +
	"memory:\n  entry_max_chars: 8000\n  lock_wait_s: 45\n  read_max_chars: 64000\n  search_max_hits: 12\n" +
	"goals:\n  gate_timeout_s: 600\n  gate_max_retries: 5\n" +
	"todo:\n  max_items: 100\n  max_item_chars: 2000\n" +
	"approvals:\n  smart_timeout_s: 45\n  smart_script_max_chars: 16000\n" +
	"agent:\n  tool_preview_chars: 10\n"

func TestAppSetsCoreLimitsFromConfig(t *testing.T) {
	a := gatewayApp(t, "", coreLimitsYAML)
	if a.Models.TTL != 10*time.Minute || a.Models.ListTimeout != 20*time.Second {
		t.Fatalf("model cache: ttl %s, list timeout %s", a.Models.TTL, a.Models.ListTimeout)
	}
	m := a.Memory
	if m.EntryMaxChars != 8000 || m.LockWait != 45*time.Second || m.ReadMaxChars != 64000 || m.SearchMaxHits != 12 {
		t.Fatalf("memory: %d %s %d %d", m.EntryMaxChars, m.LockWait, m.ReadMaxChars, m.SearchMaxHits)
	}
	d := a.goalDeps()
	if d.RetryDelay != 90*time.Second || d.Store.GateTimeoutS != 600 || d.Store.GateMaxRetries != 5 {
		t.Fatalf("goals: retry %s, gate %d s, %d retries", d.RetryDelay, d.Store.GateTimeoutS, d.Store.GateMaxRetries)
	}
	if env := a.NewEnv(nil, "cli"); env.Todo != (tools.TodoLimits{MaxItems: 100, MaxChars: 2000}) {
		t.Fatalf("todo: %+v", env.Todo)
	}
	j, ok := a.Gate.Judge.(security.ProviderJudge)
	if !ok || j.Timeout != 45*time.Second || a.Gate.SmartScriptMaxChars != 16000 {
		t.Fatalf("approvals: judge %+v, script cap %d", a.Gate.Judge, a.Gate.SmartScriptMaxChars)
	}
	if got := a.Deps().Cfg.Agent.ToolPreviewChars; got != 10 {
		t.Fatalf("tool preview chars %d, want 10", got)
	}
}

func TestAppCoreLimitsDefaults(t *testing.T) {
	a := newApp(t)
	if a.Models.TTL != time.Hour || a.Models.ListTimeout != 10*time.Second {
		t.Fatalf("model cache: ttl %s, list timeout %s", a.Models.TTL, a.Models.ListTimeout)
	}
	if m := a.Memory; m.EntryMaxChars != 4000 || m.LockWait != 30*time.Second || m.ReadMaxChars != 32000 || m.SearchMaxHits != 8 {
		t.Fatalf("memory: %d %s %d %d", m.EntryMaxChars, m.LockWait, m.ReadMaxChars, m.SearchMaxHits)
	}
	if d := a.goalDeps(); d.RetryDelay != time.Minute || d.Store.GateTimeoutS != 300 || d.Store.GateMaxRetries != 3 {
		t.Fatalf("goals: retry %s, gate %d s, %d retries", d.RetryDelay, d.Store.GateTimeoutS, d.Store.GateMaxRetries)
	}
	if env := a.NewEnv(nil, "cli"); env.Todo != (tools.TodoLimits{MaxItems: 256, MaxChars: 4000}) {
		t.Fatalf("todo: %+v", env.Todo)
	}
	if j, ok := a.Gate.Judge.(security.ProviderJudge); !ok || j.Timeout != 30*time.Second || a.Gate.SmartScriptMaxChars != 8000 {
		t.Fatalf("approvals: judge %+v, script cap %d", a.Gate.Judge, a.Gate.SmartScriptMaxChars)
	}
	if got := a.Deps().Cfg.Agent.ToolPreviewChars; got != 40 {
		t.Fatalf("tool preview chars %d, want 40", got)
	}
}

// limitsConfig sets a non-default value for each tool limit that registerTools wires.
const limitsConfig = "agent:\n  vision_provider: primary\n  tool_concurrency: 2\n" +
	"web:\n  http_timeout_s: 45\n  search_default_results: 4\n  search_max_results: 12\n" +
	"browser:\n  action_timeout_s: 40\n  navigate_excerpt_chars: 3000\n  settle_s: 0.25\n" +
	"files:\n  read_max_lines: 500\n  read_max_line_chars: 300\n  patch_context_lines: 5\n" +
	"skills:\n  skill_md_max_chars: 50000\n  support_file_max_bytes: 2048\n  view_max_linked_files: 7\n" +
	"sessions:\n  search_default_results: 3\n  search_max_results: 9\n  scroll_default_window: 4\n  scroll_max_window: 30\n" +
	"terminal:\n  process_keep_s: 900\n" +
	"code_execution:\n  max_stderr_chars: 2000\n  callable: all\n" +
	"media:\n  vision_max_bytes: 2048\n  image_download_timeout_s: 90\n"

func TestRegisterToolsUsesConfigLimits(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t), limitsConfig)
	a, err := New(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	get := func(name string) tools.Tool {
		t.Helper()
		tl, ok := a.Registry.Get(name)
		if !ok {
			t.Fatal("no tool", name)
		}
		return tl
	}
	if a.WebClient.Timeout != 45*time.Second {
		t.Fatalf("web client timeout %v", a.WebClient.Timeout)
	}
	if ws := get("web_search").(*tools.WebSearchTool); ws.DefaultResults != 4 || ws.MaxResults != 12 {
		t.Fatalf("web_search %+v", ws)
	}
	if ss := get("session_search").(tools.SessionSearchTool); ss.DefaultResults != 3 || ss.MaxResults != 9 ||
		ss.DefaultWindow != 4 || ss.MaxWindow != 30 {
		t.Fatalf("session_search %+v", ss)
	}
	if rf := get("read_file").(tools.ReadFileTool); rf.MaxLines != 500 || rf.MaxLineChars != 300 {
		t.Fatalf("read_file %+v", rf)
	}
	if p := get("patch").(tools.PatchTool); p.ContextLines != 5 {
		t.Fatalf("patch %+v", p)
	}
	if sv := get("skill_view").(tools.SkillViewTool); sv.MaxLinkedFiles != 7 {
		t.Fatalf("skill_view %+v", sv)
	}
	if m := get("skill_manage").(tools.SkillManageTool).Mgr; m.SkillMDMaxChars != 50000 || m.SupportFileMaxBytes != 2048 {
		t.Fatalf("skill_manage %+v", m)
	}
	// The browser tools are closures. The navigate description shows the excerpt length.
	if d := get("browser_navigate").Schema().Description; !strings.Contains(d, "the first 3000 characters") {
		t.Fatalf("browser_navigate description %q", d)
	}
	if a.Procs.Keep != 900*time.Second {
		t.Fatalf("process keep %v", a.Procs.Keep)
	}
	if code, ok := a.Registry.Get("execute_code"); ok {
		ec := code.(tools.ExecuteCodeTool)
		if ec.MaxStderrChars != 2000 || ec.Callable != tools.CallableAll || ec.Concurrency != 2 ||
			ec.MaxPauseS != 600 || ec.CodeCalls == nil || ec.Redactor != a.Gate.Redactor {
			t.Fatalf("execute_code %+v", ec)
		}
	}
	vt := get("view_image").(tools.VisionTool)
	if vt.MaxBytes != 2048 || vt.DownloadTimeout != 90*time.Second {
		t.Fatalf("view_image %+v", vt)
	}
	// view_image has its own client, so web.http_timeout_s does not cut the image download.
	if vt.Client == nil || vt.Client == a.WebClient || vt.Client.Timeout != 90*time.Second {
		t.Fatalf("view_image client %+v", vt.Client)
	}
	if a.Media.Download.Timeout != 90*time.Second {
		t.Fatalf("media download timeout %v", a.Media.Download.Timeout)
	}
}

func TestRegisterToolsKeepsDefaultLimits(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t), "agent:\n  vision_provider: primary\n")
	a, err := New(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if a.WebClient.Timeout != 30*time.Second || a.Media.Download.Timeout != 60*time.Second || a.Procs.Keep != time.Hour {
		t.Fatalf("web %v, download %v, keep %v", a.WebClient.Timeout, a.Media.Download.Timeout, a.Procs.Keep)
	}
	tl, _ := a.Registry.Get("view_image")
	if vt := tl.(tools.VisionTool); vt.MaxBytes != 10<<20 || vt.DownloadTimeout != 60*time.Second || vt.Client.Timeout != 60*time.Second {
		t.Fatalf("view_image %+v", vt)
	}
	tl, _ = a.Registry.Get("read_file")
	if rf := tl.(tools.ReadFileTool); rf.MaxLines != 2000 || rf.MaxLineChars != 2000 {
		t.Fatalf("read_file %+v", rf)
	}
	if _, err := exec.LookPath("python3"); err == nil {
		tl, _ = a.Registry.Get("execute_code")
		if tl.(tools.ExecuteCodeTool).MaxStderrChars != 10000 {
			t.Fatalf("execute_code %+v", tl)
		}
	}
}

// TestTodoRestoreFollowsConfig checks that a restore from history uses todo.max_items. A
// compaction can restore the list before the first todo_list call of the process.
func TestTodoRestoreFollowsConfig(t *testing.T) {
	a := newApp(t)
	a.Cfg.Todo.MaxItems = 300
	sess, err := a.Store.Create(ctx, sessions.Session{Key: "cli:todo", Source: "cli", Kind: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	todos := make([]tools.TodoItem, 300)
	for i := range todos {
		todos[i] = tools.TodoItem{ID: strconv.Itoa(i + 1), Content: "step " + strconv.Itoa(i+1), Status: "pending"}
	}
	body, err := json.Marshal(map[string]any{"todos": todos, "revision": 1})
	if err != nil {
		t.Fatal(err)
	}
	call := provider.Message{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "c1", Name: "todo_list", Args: "{}"}}}
	if _, err := a.Store.Append(ctx, sess.ID, call, sessions.MessageMeta{}); err != nil {
		t.Fatal(err)
	}
	res := provider.Message{Role: provider.RoleTool, ToolCallID: "c1", ToolName: "todo_list", Content: string(body)}
	if _, err := a.Store.Append(ctx, sess.ID, res, sessions.MessageMeta{}); err != nil {
		t.Fatal(err)
	}
	if got := a.todoItems(ctx, sess.ID); len(got) != 300 {
		t.Fatalf("the restore keeps the configured 300 items, got %d", len(got))
	}
}

func TestAddTelegramWiresOwnerOf(t *testing.T) {
	url, _, _ := fakeBotAPI(t, true)
	a := gatewayApp(t, url, "telegram:\n  enabled: true\n  bot_token: T\n  group_allowed_chats: [\"-100\"]\n")
	// Before AddTelegram, the hook has no channel, so the owner holds each session.
	if owner, shared := a.Deps().OwnerOf(&sessions.Session{Key: "telegram:group:-100:77", Source: "telegram", ChatID: "-100", ThreadID: "77"}); !owner || shared {
		t.Fatalf("before AddTelegram: owner=%v shared=%v", owner, shared)
	}
	if _, err := a.AddTelegram(ctx); err != nil {
		t.Fatal(err)
	}
	of := a.Gateway().Deps.OwnerOf
	if of == nil {
		t.Fatal("OwnerOf is nil after AddTelegram")
	}
	if owner, shared := of(&sessions.Session{Key: "telegram:group:-100:77", Source: "telegram", ChatID: "-100", ThreadID: "77"}); owner || !shared {
		t.Fatalf("topic: owner=%v shared=%v", owner, shared)
	}
	if owner, shared := of(&sessions.Session{Key: "telegram:dm:42", Source: "telegram", ChatID: "42"}); !owner || shared {
		t.Fatalf("DM: owner=%v shared=%v", owner, shared)
	}
}

func TestApprovalsCommandRegistered(t *testing.T) {
	keepCommandTable(t)
	a := newApp(t)
	cmd, ok := gateway.Commands()["approvals"]
	if !ok || cmd.MemberOK || !cmd.WhileBusy {
		t.Fatalf("/approvals: %+v %v", cmd, ok)
	}
	// The command reads the gate of the app.
	if _, err := a.DB.ExecContext(ctx, "INSERT INTO approval_grants(id, pattern_id, content_sha256, created_at) VALUES (?, 'recursive_delete', 'x', 1)", fmt.Sprintf("%x", sha256.Sum256([]byte("recursive_delete")))); err != nil {
		t.Fatal(err)
	}
	var out string
	if err := cmd.Run(ctx, &gateway.CommandCtx{Source: "cli", Reply: func(s string) { out = s }}, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "1. recursive delete · ") {
		t.Fatal(out)
	}
}

func TestAgentMediaInbox(t *testing.T) {
	a := newApp(t)
	if want := filepath.Join(a.DataDir, "cache", "media"); a.Agent.MediaInbox != want {
		t.Fatalf("%q, want %q", a.Agent.MediaInbox, want)
	}
}

func TestNewWiresRedactorAndLogsRemovedAlways(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t))
	d, err := db.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := d.KVSet(ctx, "approvals_always_removed", "4"); err != nil {
		t.Fatal(err)
	}
	d.Close()
	var logs bytes.Buffer
	a, err := New(ctx, Options{DataDir: dir, LogStderr: true, LogWriter: &logs})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if a.Gate.Redactor == nil || a.Gate.Redactor != a.Redactor {
		t.Fatal("the gate must use the app redactor")
	}
	if !strings.Contains(logs.String(), `"count":4`) {
		t.Fatal(logs.String())
	}
	// app.New keeps the key for /approvals and tether doctor.
	if n, err := a.Gate.RemovedAlwaysCount(ctx); err != nil || n != 4 {
		t.Fatal(n, err)
	}
}

func TestNewChecksHumanOnlyRules(t *testing.T) {
	t.Cleanup(security.ResetPolicy)
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t), "approvals:\n  human_only: [recursive_delete_root_filesystem]\n")
	if _, err := New(ctx, Options{DataDir: dir}); err == nil || !strings.Contains(err.Error(), "hardline rules are already blocked") {
		t.Fatal(err)
	}
	dir = t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t), "approvals:\n  human_only: [git_force_push]\n")
	a, err := New(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if !security.IsHumanOnlyRaised("git_force_push") {
		t.Fatal("app.New did not set the raise list")
	}
}

func TestHousekeepingPrunesApprovalLog(t *testing.T) {
	a := newApp(t)
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	a.clock = func() time.Time { return now }
	day := 24 * time.Hour
	for _, age := range []time.Duration{181 * day, 179 * day} {
		if _, err := a.DB.ExecContext(ctx, `INSERT INTO approval_log(at, decision, source) VALUES (?, 'blocked', 'hardline')`,
			now.Add(-age).UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}
	hctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.Housekeeping(hctx)
	var n int
	if err := a.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM approval_log`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the row older than 180 days must go, the other must stay: %d %v", n, err)
	}
}

func TestRegisterToolsClampsScriptConcurrency(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not on PATH, so app.New registers no execute_code")
	}
	for _, n := range []int{0, -1} {
		dir := t.TempDir()
		writeConfig(t, dir, fakeProviderURL(t), fmt.Sprintf("agent:\n  tool_concurrency: %d\n", n))
		a, err := New(ctx, Options{DataDir: dir})
		if err != nil {
			t.Fatal(err)
		}
		tl, _ := a.Registry.Get("execute_code")
		got := tl.(tools.ExecuteCodeTool).Concurrency
		a.Close()
		if got != 1 {
			t.Fatalf("tool_concurrency %d gives Concurrency %d, want 1", n, got)
		}
	}
}

func TestHousekeepingClearsOldCodeCallArgs(t *testing.T) {
	a := newApp(t)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	a.clock = func() time.Time { return now }
	day := 24 * time.Hour
	for i, age := range []time.Duration{181 * day, 179 * day} {
		if err := a.Store.RecordCodeCall(ctx, sessions.CodeCall{SessionID: "s1", ToolCallID: "call_0",
			Seq: i + 1, Tool: "web_fetch", ArgsHead: "https://example.com", At: now.Add(-age)}); err != nil {
			t.Fatal(err)
		}
	}
	hctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.Housekeeping(hctx)
	got, err := a.Store.CodeCalls(ctx, "s1", "call_0", 0, 0)
	if err != nil || len(got) != 2 {
		t.Fatalf("the rows must stay: %+v %v", got, err)
	}
	if got[0].ArgsHead != "" || got[1].ArgsHead != "https://example.com" {
		t.Fatalf("only the args older than 180 days must go: %q %q", got[0].ArgsHead, got[1].ArgsHead)
	}
}

func TestHousekeepingLogRetentionZeroKeepsAll(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t), "approvals:\n  log_retention_days: 0\n")
	a, err := New(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	if _, err := a.DB.ExecContext(ctx, `INSERT INTO approval_log(at, decision, source) VALUES (0, 'blocked', 'hardline')`); err != nil {
		t.Fatal(err)
	}
	if err := a.Store.RecordCodeCall(ctx, sessions.CodeCall{SessionID: "s1", ToolCallID: "call_0", Seq: 1,
		Tool: "web_fetch", ArgsHead: "https://example.com", At: time.UnixMilli(0)}); err != nil {
		t.Fatal(err)
	}
	hctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.Housekeeping(hctx)
	if cc, err := a.Store.CodeCalls(ctx, "s1", "call_0", 0, 0); err != nil || len(cc) != 1 || cc[0].ArgsHead != "https://example.com" {
		t.Fatalf("log_retention_days 0 must keep the args: %+v %v", cc, err)
	}
	var n int
	if err := a.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM approval_log`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("log_retention_days 0 must keep all rows: %d %v", n, err)
	}
}

func TestCronLogScope(t *testing.T) {
	a := gatewayApp(t, "", "")
	topic, err := a.Cron.Create(ctx, cron.Job{Schedule: "every 2h", Prompt: "p",
		Origin: cron.Origin{Source: "telegram", ChatID: "-100", ThreadID: "7"}})
	if err != nil {
		t.Fatal(err)
	}
	dm, err := a.Cron.Create(ctx, cron.Job{Schedule: "every 2h", Prompt: "p",
		Origin: cron.Origin{Source: "telegram", ChatID: "5"}})
	if err != nil {
		t.Fatal(err)
	}
	none, err := a.Cron.Create(ctx, cron.Job{Schedule: "every 2h", Prompt: "p"})
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"cron:" + topic.ID: "telegram:-100:7",
		"cron:" + dm.ID:    "telegram:5:0",
		"cron:" + none.ID:  "",
		"cron:no-such-job": "",
		"cli:t":            "",
	} {
		if got := a.cronLogScope(ctx, &sessions.Session{Key: key, Source: "cron", Kind: "cron"}); got != want {
			t.Errorf("cronLogScope(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestModeCommandRegistered(t *testing.T) {
	keepCommandTable(t)
	a := newApp(t)
	cmd, ok := gateway.Commands()["mode"]
	if !ok || cmd.MemberOK || !cmd.WhileBusy {
		t.Fatalf("/mode: %+v %v", cmd, ok)
	}
	d := a.Deps()
	if d.ModeOf == nil {
		t.Fatal("Deps.ModeOf is nil")
	}
	if got := a.Deps().SecurityGate.DefaultMode(ctx, "cli"); got != security.ModeAuto {
		t.Fatalf("DefaultMode(cli) = %q, want full", got)
	}
	if got := d.ModeOf(ctx, "cli"); got != security.ModeAuto {
		t.Fatalf("no row in cli must give the default full, got %q", got)
	}
	if err := a.Gate.SetMode(ctx, "cli", security.ModeAuto); err != nil {
		t.Fatal(err)
	}
	if got := d.ModeOf(ctx, "cli"); got != security.ModeAuto {
		t.Fatal(got)
	}
}

func TestCronTurnReturnsOutput(t *testing.T) {
	a := gatewayApp(t, "", "")
	sess, err := a.Store.Create(ctx, sessions.Session{Source: "cron", Kind: "cron", Key: "cron:j2"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.cronTurn(ctx, cron.CronTurn{Session: sess, Text: "report", JobName: "n", JobPurpose: "p",
		Outside: []string{"web_fetch"}})
	if err != nil || out.Final != "Hello, world." || !reflect.DeepEqual(out.Sources, []string{"web_fetch"}) {
		t.Fatalf("%+v %v", out, err)
	}
}

// Options.LogRing gets each line that the logger writes, also with the log file.
func TestNewWritesLogsToTheRing(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t))
	ring := obs.NewRing(10)
	a, err := New(ctx, Options{DataDir: dir, LogRing: ring})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	a.Log.Warn("ring check")
	if lines := ring.Lines("", "ring check", 10); len(lines) != 1 || lines[0].Msg != "ring check" {
		t.Fatalf("%+v", lines)
	}
}

func TestForgetSessionDropsTheState(t *testing.T) {
	a := newApp(t)
	sess := &sessions.Session{ID: "s1", Key: "cli:t", Kind: "chat"}
	s1 := a.NewEnv(sess, "cli").Session
	if a.NewEnv(sess, "cli").Session != s1 {
		t.Fatal("the state must stay the same across turns")
	}
	if len(a.states) != 1 {
		t.Fatal("states:", len(a.states))
	}
	a.ForgetSession(sess.ID)
	if len(a.states) != 0 {
		t.Fatal("ForgetSession must drop the state")
	}
	if a.NewEnv(sess, "cli").Session == s1 {
		t.Fatal("a new state must replace the dropped one")
	}
}

func TestForgetSessionDropsTheOwnerSteers(t *testing.T) {
	// The provider sends the steer while the turn runs, because the end of the turn starts a turn
	// for a steer that the model did not read.
	body, err := os.ReadFile("../provider/testdata/openai_text_stream.sse")
	if err != nil {
		t.Fatal(err)
	}
	var a *App
	var once sync.Once
	checked := false
	in := gateway.Inbound{Key: "telegram:42", Source: "telegram", ChatID: "42", UserID: "42", SenderID: "42", Owner: true}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		once.Do(func() {
			steer := in
			steer.Text = "/steer yes, delete it"
			if err := a.Gateway().Handle(ctx, steer, func() gateway.Renderer { return &ackRenderer{} }); err != nil {
				t.Error(err)
			}
			active, err := a.Store.Active(ctx, in.Key)
			if err != nil || active == nil {
				t.Error(active, err)
				return
			}
			if texts, _ := a.Gateway().OwnerSteers(active.ID); len(texts) != 1 {
				t.Error("the run must keep the steer", texts)
			}
			a.ForgetSession(active.ID)
			if texts, newest := a.Gateway().OwnerSteers(active.ID); len(texts) != 0 || newest != 0 {
				t.Errorf("after ForgetSession: %q %d", texts, newest)
			}
			checked = true
		})
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	keepCommandTable(t)
	t.Setenv("TELEGRAM_BOT_TOKEN", "")
	dir := t.TempDir()
	writeConfig(t, dir, srv.URL)
	if a, err = New(ctx, Options{DataDir: dir, Role: RoleGateway}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	in.Text = "clean the folder"
	if err := a.Gateway().Handle(ctx, in, func() gateway.Renderer { return &ackRenderer{} }); err != nil {
		t.Fatal(err)
	}
	if !a.Gateway().Wait(5*time.Second) || !checked {
		t.Fatal("the steer check did not run")
	}
}

func TestTodoItemsOfASubagentAddNoState(t *testing.T) {
	a := newApp(t)
	ctx := context.Background()
	parent, err := a.Store.Create(ctx, sessions.Session{Key: "cli:t", Source: "cli", Kind: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	child, err := a.Store.Create(ctx, sessions.Session{Key: "cli:t:c", Source: "cli", Kind: agent.KindSubagent, ParentID: parent.ID})
	if err != nil {
		t.Fatal(err)
	}
	a.todoItems(ctx, child.ID)
	if len(a.states) != 0 {
		t.Fatal("a subagent session must add no entry:", len(a.states))
	}
}

// The agent gets its chains from the provider set of the app.
func TestAgentUsesTheProviderSet(t *testing.T) {
	keepCommandTable(t)
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t))
	a, err := New(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if a.Agent.Chains != a.Set {
		t.Fatal("the agent must use the provider set of the app")
	}
	if ms := a.Agent.CurrentModel(nil); ms.Name != "primary" {
		t.Fatalf("the default chain starts at primary: %+v", ms)
	}
}

// The housekeeping runs every gateway.housekeeping_interval_s seconds.
func TestHousekeepingIntervalReadsConfig(t *testing.T) {
	a := &App{Cfg: &config.Config{Gateway: config.GatewayConfig{HousekeepingIntervalS: 600}}}
	if got := a.housekeepingInterval(); got != 10*time.Minute {
		t.Fatal(got)
	}
}

func TestHousekeepingZeroKeepsAll(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t), "sessions:\n  retention_days: 0\napprovals:\n  log_retention_days: 0\n")
	a, err := New(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	old := time.Now().Add(-400 * 24 * time.Hour).UnixMilli()
	s, err := a.Store.Create(ctx, sessions.Session{Source: "cron", Kind: "cron"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.DB.ExecContext(ctx, `UPDATE sessions SET last_active = ? WHERE id = ?`, old, s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.DB.ExecContext(ctx, `INSERT INTO approval_log(at, decision, source) VALUES (?, 'blocked', 'hardline')`, old); err != nil {
		t.Fatal(err)
	}
	a.pruneSessions(ctx)
	a.pruneLog(ctx)
	if _, err := a.Store.Get(ctx, s.ID); err != nil {
		t.Fatalf("retention_days 0 must keep all sessions: %v", err)
	}
	var n int
	if err := a.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM approval_log`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("log_retention_days 0 must keep all rows: %d %v", n, err)
	}
}

// Deps reads a.Doctor and a.Telegram when the hook runs, not when the gateway copies Deps.
func TestDepsReadsAppAtCallTime(t *testing.T) {
	keepCommandTable(t)
	dir := t.TempDir()
	writeConfig(t, dir, fakeProviderURL(t))
	a, err := New(ctx, Options{DataDir: dir, Role: RoleGateway})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	d := a.Deps()
	if d.Doctor == nil {
		t.Fatal("the gateway role must give the doctor hook")
	}
	if checks, at, _ := d.Doctor(ctx); checks != nil || !at.IsZero() {
		t.Fatal("with no doctor, the hook reports off")
	}
	want := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	a.Doctor = func(context.Context) ([]gateway.DoctorCheck, time.Time, bool) {
		return []gateway.DoctorCheck{{Name: "x"}}, want, false
	}
	if checks, at, _ := d.Doctor(ctx); len(checks) != 1 || !at.Equal(want) {
		t.Fatal("the hook must read a.Doctor when it runs")
	}
	if owner, shared := d.OwnerOf(&sessions.Session{Source: "telegram", ChatID: "-100"}); !owner || shared {
		t.Fatal("with no Telegram channel, OwnerOf gives owner, not shared")
	}
}

// The job.run event of a failed run has the status "error".
func TestJobRunEventErrorStatus(t *testing.T) {
	a := dashApp(t)
	ev := dashEvents(t, a)
	a.Sched.RunEnd("j1", cron.StatusError)
	if e := waitDashEvent(t, ev, "job.run"); e.data != `{"job_id":"j1","status":"error"}` {
		t.Fatal(e.data)
	}
}

// AddTelegram gives the channel the hook that moves the chat modes of a migrated chat.
func TestAddTelegramSetsMoveModes(t *testing.T) {
	url, _ := flakyBotAPI(t, 0, fail502)
	a := gatewayApp(t, url, "telegram:\n  enabled: true\n  bot_token: T\n")
	ch, err := a.AddTelegram(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ch.MoveModes == nil {
		t.Fatal("the channel has no MoveModes hook")
	}
}

// The cron store gets the scripts folder, so a resume can compute the hash of a script.
func TestAppSetsCronScriptsDir(t *testing.T) {
	a := newApp(t)
	if want := filepath.Join(a.DataDir, "scripts"); a.Cron.ScriptsDir != want {
		t.Fatalf("got %q, want %q", a.Cron.ScriptsDir, want)
	}
}
