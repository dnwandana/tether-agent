package tools

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/dbtest"
	"github.com/dnwandana/tether-agent/internal/security"
)

func TestNopGateRefuses(t *testing.T) {
	var g Gate = NopGate{}
	ctx := context.Background()
	if err := g.CheckCommand(ctx, nil, CommandCheck{}); !errors.Is(err, errNoGate) {
		t.Fatalf("CheckCommand = %v", err)
	}
	if err := g.CheckScript(ctx, nil, "", ""); !errors.Is(err, errNoGate) {
		t.Fatalf("CheckScript = %v", err)
	}
	if sc, err := g.AskPermission(ctx, nil, security.ApprovalRequest{}); sc != security.ScopeDeny || !errors.Is(err, errNoGate) {
		t.Fatalf("AskPermission = %v, %v", sc, err)
	}
	if raw, err := g.CheckMCP(ctx, nil, security.MCPCall{}); raw != nil || !errors.Is(err, errNoGate) {
		t.Fatalf("CheckMCP = %v, %v", raw, err)
	}
	if ok, err := g.AskPin(ctx, nil, PinRequest{}); ok || !errors.Is(err, security.ErrNoPrompter) {
		t.Fatalf("AskPin = %v, %v", ok, err)
	}
	if ok, err := g.AskJobChange(ctx, nil, JobChangeRequest{}); ok || !errors.Is(err, security.ErrNoPrompter) {
		t.Fatalf("AskJobChange = %v, %v", ok, err)
	}
	if label, err := g.ACPFloor(nil, "ls"); label != "approval gate missing" || !errors.Is(err, errNoGate) {
		t.Fatalf("ACPFloor = %q, %v", label, err)
	}
	if mode, err := g.ModeCheck(ctx, "s"); mode != "" || !errors.Is(err, errNoGate) {
		t.Fatalf("ModeCheck = %q, %v", mode, err)
	}
	g.ResetSession("s")
}

func TestGateOf(t *testing.T) {
	if g := GateOf(nil); g != (NopGate{}) {
		t.Fatalf("GateOf(nil) = %#v", g)
	}
	if g := GateOf(&Env{}); g != (NopGate{}) {
		t.Fatalf("GateOf(empty env) = %#v", g)
	}
	if g := GateOf(&Env{Gate: GateApprover{}}); g != (GateApprover{}) {
		t.Fatalf("GateOf(approver) = %#v", g)
	}
}

func TestScriptWithNoGateKeepsItsText(t *testing.T) {
	_, _, err := ExecuteCodeTool{Python: "python3"}.RunOutside(context.Background(), json.RawMessage(`{"code":"print(1)"}`), &Env{})
	if err == nil || !strings.Contains(err.Error(), "approval gate missing: execute_code cannot run a script without the approval gate") {
		t.Fatalf("err = %v", err)
	}
}

func TestApplyEnvUserID(t *testing.T) {
	var req security.ApprovalRequest
	applyEnv(&req, &Env{SessionID: "s", UserID: "42"}, false)
	if req.UserID != "42" {
		t.Fatalf("UserID = %q", req.UserID)
	}
	// A nil env changes nothing.
	applyEnv(&req, nil, true)
	if req.UserID != "42" {
		t.Fatalf("UserID after a nil env = %q", req.UserID)
	}
}

func TestApplyEnvRootSessionAndGoal(t *testing.T) {
	// A top-level run: the root is the session of the run, and there is no goal.
	var top security.ApprovalRequest
	applyEnv(&top, &Env{SessionID: "s"}, false)
	if top.RootSessionID != "s" || top.ChildGoal != "" {
		t.Fatalf("%+v", top)
	}
	// A child run: the root is the session of the top-level run.
	var child security.ApprovalRequest
	applyEnv(&child, &Env{SessionID: "c1", Kind: "subagent", RootSessionID: "s", ChildGoal: "audit the api"}, true)
	if child.SessionID != "c1" || child.RootSessionID != "s" || child.ChildGoal != "audit the api" {
		t.Fatalf("%+v", child)
	}
	// A nil env changes nothing.
	applyEnv(&child, nil, true)
	if child.RootSessionID != "s" || child.ChildGoal != "audit the api" {
		t.Fatalf("%+v", child)
	}
}

func TestApplyEnvOutsideMark(t *testing.T) {
	cases := []struct {
		name    string
		sources []string
		want    []string
	}{
		{"no source", nil, nil},
		{"a web source", []string{"web_fetch"}, []string{"web_fetch"}},
		{"curl", []string{"terminal:curl"}, []string{"terminal:curl"}},
		{"git", []string{"terminal:git"}, nil},
		{"ssh", []string{"terminal:ssh"}, nil},
		{"git and a web source", []string{"web_search", "terminal:git", "mcp_docs_search"}, []string{"mcp_docs_search", "web_search"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := &Env{SessionID: "s"}
			for _, s := range c.sources {
				MarkOutside(env, s, "")
			}
			for _, child := range []bool{false, true} {
				var req security.ApprovalRequest
				applyEnv(&req, env, child)
				if req.Outside != (len(c.want) > 0) || !reflect.DeepEqual(req.OutsideFrom, c.want) {
					t.Fatalf("child %v: Outside = %v, OutsideFrom = %v, want %v", child, req.Outside, req.OutsideFrom, c.want)
				}
			}
		})
	}
	// A request with no env has no run facts.
	req := security.ApprovalRequest{}
	applyEnv(&req, nil, true)
	if req.Outside || req.OutsideFrom != nil {
		t.Fatalf("a nil env: %+v", req)
	}
	// A child run starts with the sources of its parent.
	parent := &Env{SessionID: "s"}
	MarkOutside(parent, "web_fetch", "x.io")
	child := &Env{SessionID: "c1", Kind: "subagent", RootSessionID: "s"}
	for _, s := range Outside(parent).Sources {
		MarkOutside(child, s, "")
	}
	var creq security.ApprovalRequest
	applyEnv(&creq, child, true)
	if !creq.Outside || !reflect.DeepEqual(creq.OutsideFrom, []string{"web_fetch"}) {
		t.Fatalf("a child env: %+v", creq)
	}
}

// Each request kind of the approver carries the mark.
func TestGateApproverOutsideMark(t *testing.T) {
	runs := map[string]func(g GateApprover, e *Env){
		"CheckCommand": func(g GateApprover, e *Env) { _ = g.CheckCommand(ctx, e, CommandCheck{Command: "rm -rf /tmp/x"}) },
		"CheckScript": func(g GateApprover, e *Env) {
			_ = g.CheckScript(ctx, e, "import os\nos.system('rm -rf /tmp/x')", "")
		},
		"AskPermission": func(g GateApprover, e *Env) { _, _ = g.AskPermission(ctx, e, acpRequest()) },
	}
	for name, run := range runs {
		for _, src := range []string{"terminal:curl", "terminal:git"} {
			p := &recPrompter{scope: security.ScopeDeny}
			g := GateApprover{Gate: &security.Gate{Mode: "manual", DB: dbtest.Open(t)}, Prompter: p}
			env := &Env{SessionID: "s1", SessionKey: "cli:ana", Kind: "chat"}
			MarkOutside(env, src, "")
			run(g, env)
			if len(p.reqs) != 1 {
				t.Fatalf("%s gave %d prompts, want 1", name, len(p.reqs))
			}
			if want := src == "terminal:curl"; p.reqs[0].Outside != want {
				t.Fatalf("%s with %s: Outside = %v, want %v", name, src, p.reqs[0].Outside, want)
			}
		}
		// A nil env does not panic, and the mark is false.
		p := &recPrompter{scope: security.ScopeDeny}
		run(GateApprover{Gate: &security.Gate{Mode: "manual", DB: dbtest.Open(t)}, Prompter: p}, nil)
		if len(p.reqs) != 1 || p.reqs[0].Outside || p.reqs[0].OutsideFrom != nil {
			t.Fatalf("%s with a nil env: %+v", name, p.reqs)
		}
	}
}

func TestScriptSources(t *testing.T) {
	cases := []struct {
		code string
		want []string
	}{
		{"print(1)", nil},
		{"import os\nos.system('rm -rf /tmp/x')", nil},
		{"import requests\nprint(requests.get('https://x.io').text)", []string{"execute_code:network"}},
		{"import subprocess\nsubprocess.run(['curl', 'https://x.io'])", []string{"execute_code:network"}},
		{"from tether_tools import web_fetch\nprint(web_fetch(urls=['https://x.io']))", []string{"web_fetch"}},
		{"import tether_tools as t\nt.web_search(query='x')\nt.web_search(query='y')", []string{"web_search"}},
		{"from tether_tools import mcp_docs_search, read_file\nimport socket", []string{"execute_code:network", "mcp_docs_search"}},
		{"from tether_tools import read_file, write_file\nprint(read_file(path='a.txt'))", nil},
		// A script that does not import the module cannot call a tool.
		{"web_fetch = 1\nprint(web_fetch)", nil},
		{"import httplib2\nhttplib2.Http().request('https://x.io')", []string{"execute_code:network"}},
		{"import pycurl", []string{"execute_code:network"}},
		{"import xmlrpc.client", []string{"execute_code:network"}},
		{"from http import client\nclient.HTTPSConnection('x.io')", []string{"execute_code:network"}},
		{"import asyncio\nasyncio.run(asyncio.open_connection('x.io', 443))", []string{"execute_code:network"}},
		{"from http import HTTPStatus\nreopen_connections = 1", nil},
	}
	for _, c := range cases {
		if got := scriptSources(c.code); !reflect.DeepEqual(got, c.want) {
			t.Errorf("scriptSources(%q) = %v, want %v", c.code, got, c.want)
		}
	}
}

func TestCheckScriptOutsideMark(t *testing.T) {
	cases := []struct {
		name, code string
		marked     []string
		outside    bool
		from       []string
	}{
		{"a plain script", "import os\nos.system('rm -rf /tmp/x')", nil, false, nil},
		{"a network module", "import os, requests\nos.system('rm -rf /tmp/x')", nil, true, []string{"execute_code:network"}},
		{"an outside tool", "from tether_tools import web_fetch\nimport os\nos.system('rm -rf /tmp/x')", nil, true, []string{"web_fetch"}},
		{"the run and the script", "import os, requests\nos.system('rm -rf /tmp/x')", []string{"web_search", "terminal:git"}, true,
			[]string{"execute_code:network", "web_search"}},
		{"only the run", "import os\nos.system('rm -rf /tmp/x')", []string{"terminal:curl"}, true, []string{"terminal:curl"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := &recPrompter{scope: security.ScopeDeny}
			g := GateApprover{Gate: &security.Gate{Mode: "manual", DB: dbtest.Open(t)}, Prompter: p}
			env := &Env{SessionID: "s1", SessionKey: "cli:ana", Kind: "chat"}
			for _, s := range c.marked {
				MarkOutside(env, s, "")
			}
			_ = g.CheckScript(ctx, env, c.code, "")
			if len(p.reqs) != 1 {
				t.Fatalf("got %d prompts, want 1", len(p.reqs))
			}
			if r := p.reqs[0]; r.Outside != c.outside || !reflect.DeepEqual(r.OutsideFrom, c.from) {
				t.Fatalf("Outside = %v, OutsideFrom = %v", r.Outside, r.OutsideFrom)
			}
			// The check of the script does not mark the run.
			if got := Outside(env).Sources; len(got) != len(c.marked) {
				t.Fatalf("the run has the sources %v", got)
			}
		})
	}
	// A script with no env gets the mark from its text.
	p := &recPrompter{scope: security.ScopeDeny}
	g := GateApprover{Gate: &security.Gate{Mode: "manual", DB: dbtest.Open(t)}, Prompter: p}
	_ = g.CheckScript(ctx, nil, "import os, requests\nos.system('rm -rf /tmp/x')", "")
	if len(p.reqs) != 1 || !p.reqs[0].Outside {
		t.Fatalf("%+v", p.reqs)
	}
}
