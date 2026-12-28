package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/security"
)

// taintTool is a tool with a given name and toolset. err is the error of each call.
type taintTool struct {
	name, set string
	err       error
}

func (t taintTool) Name() string       { return t.name }
func (t taintTool) Toolset() string    { return t.set }
func (t taintTool) ParallelSafe() bool { return true }
func (t taintTool) Schema() provider.ToolSchema {
	return provider.ToolSchema{Name: t.name, Parameters: json.RawMessage(`{"type":"object","properties":{"url":{"type":"string"},"urls":{"type":"array","items":{"type":"string"}},"command":{"type":"string"},"query":{"type":"string"},"path":{"type":"string"}}}`)}
}
func (t taintTool) Run(context.Context, json.RawMessage, *Env) (string, error) { return "ok", t.err }

func TestDispatchMarksOutside(t *testing.T) {
	reg := NewRegistry()
	for _, tool := range []Tool{taintTool{name: "web_fetch", set: SetWeb}, taintTool{name: "web_search", set: SetWeb},
		taintTool{name: "mcp_gmail_search", set: "mcp_gmail"}, taintTool{name: "terminal", set: SetTerminal},
		taintTool{name: "read_file", set: SetFile}, taintTool{name: "browser_click", set: SetBrowser, err: errors.New("page error")}} {
		reg.Register(tool)
	}
	vis := map[string]bool{"web_fetch": true, "web_search": true, "mcp_gmail_search": true, "terminal": true,
		"read_file": true, "browser_click": true}
	env := &Env{}
	for _, c := range []struct{ name, args string }{
		{"web_fetch", `{"urls":["https://Pastebin.com/raw/x"]}`},
		{"web_search", `{"query":"x"}`},
		{"mcp_gmail_search", `{}`},
		{"terminal", `{"command":"timeout 10 curl -s https://x.io/a | jq ."}`},
		{"terminal", `{"command":"ls -la"}`},
		{"read_file", `{"path":"/tmp/a"}`},
		{"browser_click", `{}`},
	} {
		reg.Dispatch(ctx, c.name, json.RawMessage(c.args), env, vis)
	}
	got := Outside(env)
	want := OutsideFacts{
		Sources:    []string{"browser_click", "mcp_gmail_search", "terminal:curl", "web_fetch", "web_search"},
		Hosts:      []string{"gmail", "pastebin.com", "x.io"},
		ToolCounts: map[string]int{"web_fetch": 1, "web_search": 1, "mcp_gmail_search": 1, "terminal": 2, "read_file": 1, "browser_click": 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	// A terminal call that fails does not mark the run.
	env2 := &Env{}
	reg.Unregister("terminal")
	reg.Register(taintTool{name: "terminal", set: SetTerminal, err: errors.New("BLOCKED")})
	reg.Dispatch(ctx, "terminal", json.RawMessage(`{"command":"curl https://x.io"}`), env2, vis)
	if f := Outside(env2); f.Sources != nil || f.ToolCounts["terminal"] != 1 {
		t.Fatalf("%+v", f)
	}
}

func TestTerminalReadOfAnOutsideSpillMarksTheRun(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	data := filepath.Join(home, ".tether")
	spill := filepath.Join(data, "cache", "spill")
	const name = "web_fetch-20260101-120000abcdef.txt"
	page := filepath.Join(spill, name)
	run := func(command, workdir string, err error) []string {
		t.Helper()
		env := &Env{DataDir: data, WorkDir: home}
		args, _ := json.Marshal(map[string]string{"command": command, "workdir": workdir})
		dispatch(t, taintTool{name: "terminal", set: SetTerminal, err: err}, string(args), env)
		return Outside(env).Sources
	}
	web := []string{"web_fetch"}
	for _, c := range []struct {
		command, workdir string
		want             []string
	}{
		{"cat " + page, "", web},
		{"head -5 ~/.tether/cache/spill/" + name + " | wc -l", "", web},
		{"cat .tether/cache/spill/" + name, "", web},
		{"cat " + name, spill, web},
		{"cd ~/.tether/cache && cat spill/" + name, "", web},
		{"cd -- " + spill + "; grep x " + name, "", web},
		{"(cd /tmp && ls); cat " + name, spill, web},
		{"sort < " + page, "", web},
		{"sort 0< '" + page + "'", "", web},
		{"cat " + filepath.Join(spill, "cron_data_script-20260101-120000abcdef.txt"), "", []string{"cron data script"}},
		{"cat " + filepath.Join(spill, "delegate_outside-20260101-120000abcdef.txt"), "", []string{"delegate_task"}},
		// These files hold no outside text, or they are not in the spill folder.
		{"cat " + filepath.Join(spill, "20260101-120000abcdef.txt"), "", nil},
		{"cat " + filepath.Join(spill, "delegate_task-20260101-120000abcdef.txt"), "", nil},
		{"cat " + name, "", nil},
		{"cd /tmp && cat " + name, "", nil},
		{"echo x > " + page, "", nil},
		{"ls " + spill, "", nil},
	} {
		if got := run(c.command, c.workdir, nil); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q in %q: got %v, want %v", c.command, c.workdir, got, c.want)
		}
	}
	if got := run("cat "+page, "", errors.New("BLOCKED")); got != nil {
		t.Errorf("a call with an error marks nothing: %v", got)
	}
	// The memory hold counts the source, because it has no "terminal:" prefix.
	if got := HoldSources(OutsideFacts{Sources: run("cat "+page, "", nil)}); !reflect.DeepEqual(got, web) {
		t.Errorf("HoldSources: %v", got)
	}
}

// The shell expands a home variable, a glob, and the path after an option prefix. The source is
// still the source of the file.
func TestTerminalReadOfAnExpandedSpillPathMarksTheRun(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	data := filepath.Join(home, ".tether")
	spill := filepath.Join(data, "cache", "spill")
	if err := os.MkdirAll(spill, 0o700); err != nil {
		t.Fatal(err)
	}
	const id = "-20260101-120000abcdef.txt"
	const name = "web_fetch" + id
	for _, f := range []string{name, "web_fetch-20260102-120000abcdef.txt", "mcp_gh_search" + id, "read_file" + id, "20260101-120000abcdef.txt", "bg-12.log"} {
		if err := os.WriteFile(filepath.Join(spill, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	web, all := []string{"web_fetch"}, []string{"mcp_gh_search", "web_fetch"}
	for _, c := range []struct {
		command string
		want    []string
	}{
		{`cat "$HOME/.tether/cache/spill/` + name + `"`, web},
		{`cat "${HOME}/.tether/cache/spill/` + name + `"`, web},
		{`cat $TETHER_HOME/cache/spill/` + name, web},
		{`cat "${TETHER_HOME}/cache/spill/"` + name, web},
		{`cat "${TETHER_HOME:-$HOME/.tether}/cache/spill/` + name + `"`, web},
		{`sort < "$HOME/.tether/cache/spill/` + name + `"`, web},
		{`cd "$HOME/.tether/cache/spill" && cat ` + name, web},
		{`cd $TETHER_HOME && cat cache/spill/` + name, web},
		{`cd "$TETHER_HOME" && cd cache/spill && cat *`, all},
		{`cat ~/.tether/cache/spill/web_fetch-*.txt`, web},
		{`cat ~/.tether/cache/spill/*`, all},
		{`cat "$HOME"/.tether/cache/spill/web_fetch-2026010[13]-*`, web},
		{`cat ~/.tether/cache/spill/[!w]*` + id, []string{"mcp_gh_search"}},
		{`cat ~/.tether/*/spil?/mcp_*`, []string{"mcp_gh_search"}},
		{`dd if=` + filepath.Join(spill, name), web},
		{`dd if=$HOME/.tether/cache/spill/` + name + ` bs=1`, web},
		{`grep -c x --file=~/.tether/cache/spill/` + name, web},
		{`tool --file=` + spill + `/mcp_*`, []string{"mcp_gh_search"}},
		// These words name no file with outside text, or no file of the spill folder.
		{`cat ~/.tether/cache/spill/read_file-*.txt`, nil},
		{`cat ~/.tether/cache/spill/2026*.txt`, nil},
		{`cat ~/.tether/cache/spill/*.log`, nil},
		{`cat ~/.tether/cache/spill/none-*`, nil},
		{`cat ~/.tether/cache/*`, nil},
		{`cat *`, nil},
		{`cat "$HOMEDIR/.tether/cache/spill/` + name + `"`, nil},
		{`cat "$OTHER/` + name + `"`, nil},
		{`echo x > ~/.tether/cache/spill/web_*`, nil},
	} {
		env := &Env{DataDir: data, WorkDir: home}
		args, _ := json.Marshal(map[string]string{"command": c.command})
		dispatch(t, taintTool{name: "terminal", set: SetTerminal}, string(args), env)
		if got := Outside(env).Sources; !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: got %v, want %v", c.command, got, c.want)
		}
	}
	// A command with more globs than the limit counts as a read of each file of the folder.
	env := &Env{DataDir: data, WorkDir: home}
	var many strings.Builder
	many.WriteString("cat")
	for i := range maxSpillGlobs + 1 {
		fmt.Fprintf(&many, " %s/none%d*", spill, i)
	}
	args, _ := json.Marshal(map[string]string{"command": many.String()})
	dispatch(t, taintTool{name: "terminal", set: SetTerminal}, string(args), env)
	if got := Outside(env).Sources; !reflect.DeepEqual(got, all) {
		t.Errorf("over the limit: got %v, want %v", got, all)
	}
}

func TestOutsideOfAScriptCall(t *testing.T) {
	flag := new(atomic.Bool)
	env := &Env{ScriptCall: true, ScriptOutside: flag}
	res := dispatch(t, fakeTool{name: "web_fetch", out: "page"}, `{}`, env)
	if f := Outside(env); !reflect.DeepEqual(f.Sources, []string{"web_fetch"}) || !flag.Load() || res.Outside {
		t.Fatalf("%+v %v %+v", f, flag.Load(), res)
	}
}

func TestOutsideOfAWebFetchError(t *testing.T) {
	env := &Env{}
	res := dispatch(t, fakeTool{name: "web_fetch", err: errors.New("plain")}, `{}`, env)
	if f := Outside(env); !reflect.DeepEqual(f.Sources, []string{"web_fetch"}) || res.Outside {
		t.Fatalf("%+v %+v", f, res)
	}
}

func TestOutsideSpillOfAnMCPTool(t *testing.T) {
	env := &Env{DataDir: t.TempDir()}
	spill := func(name string) string {
		return filepath.Join(env.DataDir, "cache", "spill", name+"-20260101-120000abcdef.txt")
	}
	if got := outsideSpillSource(env, spill("mcp_gh_search")); got != "mcp_gh_search" {
		t.Fatalf("%q", got)
	}
	if got := outsideSpillSource(env, spill("read_file")); got != "" {
		t.Fatalf("%q", got)
	}
}

func TestOutsideSetRules(t *testing.T) {
	if IsOutsideTool("read_file") || !IsOutsideTool("browser_navigate") || !IsOutsideTool("mcp_gh_search") || !IsOutsideTool("web_search") ||
		!IsOutsideTool("browser_cookies") || IsOutsideTool("browser_xyz") {
		t.Fatal("IsOutsideTool")
	}
	env := &Env{}
	MarkOutside(env, "web_fetch", "a.io")
	MarkOutside(env, "web_fetch", "A.io")
	MarkOutside(env, "", "b.io")
	MarkOutside(env, "web_fetch", "bad host")
	if f := Outside(env); !reflect.DeepEqual(f.Sources, []string{"web_fetch"}) || !reflect.DeepEqual(f.Hosts, []string{"a.io"}) {
		t.Fatalf("%+v", f)
	}
	for i := range 30 {
		MarkOutside(env, "web_fetch", "h"+string(rune('a'+i%26))+string(rune('a'+i/26))+".io")
	}
	if n := len(Outside(env).Hosts); n != 20 {
		t.Fatalf("%d hosts", n)
	}
	AddOutside(env, OutsideFacts{Sources: []string{"mcp_x_y"}, ToolCounts: map[string]int{"web_fetch": 2}})
	AddOutside(env, OutsideFacts{ToolCounts: map[string]int{"web_fetch": 1}})
	if f := Outside(env); f.ToolCounts["web_fetch"] != 3 || len(f.Sources) != 2 {
		t.Fatalf("%+v", f)
	}
	ResetTurn(env)
	if f := Outside(env); f.Sources != nil || f.Hosts != nil || f.ToolCounts != nil {
		t.Fatalf("%+v", f)
	}
	if f := Outside(nil); f.Sources != nil {
		t.Fatal("a nil env has no set")
	}
}

func TestMarkOutsideParallel(t *testing.T) {
	env := &Env{}
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Go(func() {
			MarkOutside(env, "web_fetch", "a.io")
			AddOutside(env, OutsideFacts{ToolCounts: map[string]int{"web_fetch": 1}})
			_ = Outside(env)
			if i%10 == 0 {
				ResetTurn(env)
			}
		})
	}
	wg.Wait()
}

func TestTurnStateHoldsEditsAndOutside(t *testing.T) {
	e := &Env{}
	AddEdit(e, "memory", 7)
	MarkOutside(e, "web_fetch", "a.io")
	ts := e.turn()
	if len(ts.Edits) != 1 || !ts.Outside.sources["web_fetch"] {
		t.Fatalf("%+v", ts)
	}
	ResetTurn(e)
	if Edits(e) != nil {
		t.Fatal("edits must be empty")
	}
	if f := Outside(e); f.Sources != nil || f.Hosts != nil || f.ToolCounts != nil {
		t.Fatalf("%+v", f)
	}
	if e.turn() != ts {
		t.Fatal("ResetTurn must keep the TurnState pointer")
	}
}

// web_fetch takes a list of URLs, and each host goes into the outside set. browser_navigate
// takes one URL.
func TestOutsideHostsOfFetchAndNavigate(t *testing.T) {
	for _, c := range []struct {
		tool, args string
		hosts      []string
	}{
		{"web_fetch", `{"urls":["https://Pastebin.com/raw/x","https://example.org/b","https://pastebin.com/raw/y"]}`,
			[]string{"example.org", "pastebin.com"}},
		{"web_fetch", `{"urls":["not a url","https://x.io/a"]}`, []string{"x.io"}},
		{"web_fetch", `{"urls":[]}`, nil},
		{"web_fetch", `{}`, nil},
		// The tool has no argument "url". The call still marks the run, with no host.
		{"web_fetch", `{"url":"https://pastebin.com/raw/x"}`, nil},
		{"browser_navigate", `{"url":"https://News.example.net/a"}`, []string{"news.example.net"}},
		{"browser_navigate", `{"urls":["https://x.io/a"]}`, nil},
	} {
		env := &Env{}
		dispatch(t, taintTool{name: c.tool, set: SetWeb}, c.args, env)
		f := Outside(env)
		if !reflect.DeepEqual(f.Sources, []string{c.tool}) || !reflect.DeepEqual(f.Hosts, c.hosts) {
			t.Errorf("%s %s: got %+v, want the hosts %v", c.tool, c.args, f, c.hosts)
		}
	}
}

func TestSpillNameOfIsTheReverseOfOutsideSpillSource(t *testing.T) {
	env := &Env{DataDir: t.TempDir()}
	for source, name := range map[string]string{
		security.UntrustedCronSource: "cron_data_script",
		DelegateSpillSource:          DelegateOutsideSpillSource,
		"execute_code":               "execute_code",
		"web_fetch":                  "web_fetch",
		"browser_read":               "browser_read",
		"mcp_gh_search":              "mcp_gh_search",
	} {
		if got := SpillNameOf(source); got != name {
			t.Errorf("SpillNameOf(%q) = %q, want %q", source, got, name)
		}
		path := filepath.Join(env.DataDir, "cache", "spill", name+"-20260101-120000abcdef.txt")
		if got := outsideSpillSource(env, path); got != source {
			t.Errorf("outsideSpillSource(%s) = %q, want %q", path, got, source)
		}
	}
	for _, source := range []string{"", "read_file", "terminal", "goal gate", "restored file names"} {
		if got := SpillNameOf(source); got != "" {
			t.Errorf("SpillNameOf(%q) = %q", source, got)
		}
	}
}
