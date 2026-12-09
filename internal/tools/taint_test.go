package tools

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/dnwandana/tether-agent/internal/provider"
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
