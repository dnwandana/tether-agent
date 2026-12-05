package tools

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/dnwandana/tether-agent/internal/dbtest"
	"github.com/dnwandana/tether-agent/internal/security"
)

// reqFields holds the fields of an ApprovalRequest that come from the Env.
type reqFields struct {
	SessionID, SessionKey, Kind, RootKind, ChildName, Scope, LogScope, Tool string
	Member                                                                  bool
	JobName, JobPurpose                                                     string
	OutsideSources                                                          []string
}

func fieldsOf(q security.ApprovalRequest) reqFields {
	return reqFields{q.SessionID, q.SessionKey, q.Kind, q.RootKind, q.ChildName, q.Scope, q.LogScope,
		q.Tool, q.Member, q.JobName, q.JobPurpose, q.OutsideSources}
}

// TestGateApproverFields records the request of each GateApprover method for a member env.
func TestGateApproverFields(t *testing.T) {
	env := func() *Env {
		e := &Env{SessionID: "s1", SessionKey: "telegram:5:7", Kind: "subagent", RootKind: "chat",
			Member: true, ModeScope: "telegram:5:7", LogScope: "telegram:5:0",
			JobName: "prices", JobPurpose: "Check the prices.",
			Values: map[string]any{"child_name": "2/3"}}
		MarkOutside(e, "web_fetch", "pastebin.com")
		return e
	}
	base := reqFields{SessionID: "s1", SessionKey: "telegram:5:7", Kind: "subagent", RootKind: "chat",
		ChildName: "2/3", Scope: "telegram:5:7", LogScope: "telegram:5:0", Member: true}
	with := func(f func(*reqFields)) reqFields { r := base; f(&r); return r }
	cases := []struct {
		name string
		run  func(g GateApprover, e *Env)
		want reqFields
	}{
		{"CheckCommand", func(g GateApprover, e *Env) {
			_ = g.CheckCommand(ctx, e, CommandCheck{Command: "rm -rf /tmp/x"})
		}, with(func(r *reqFields) { r.Tool = "terminal" })},
		{"CheckScript", func(g GateApprover, e *Env) {
			_ = g.CheckScript(ctx, e, "import os\nos.system('rm -rf /tmp/x')", "")
		}, with(func(r *reqFields) { r.Tool = "execute_code" })},
		{"AskPermission", func(g GateApprover, e *Env) {
			_, _ = g.AskPermission(ctx, e, acpRequest())
		}, with(func(r *reqFields) { r.Tool, r.ChildName = "acp:claude-code", "" })},
		{"CheckMCP", func(g GateApprover, e *Env) {
			_, _ = g.CheckMCP(ctx, e, security.MCPCall{Server: "gmail", Tool: "send_email", Class: "send",
				ConfigHash: "0123456789abcdef", Args: json.RawMessage(`{"to":"x@y.io"}`)})
		}, with(func(r *reqFields) {
			r.Tool, r.JobName, r.JobPurpose = "mcp:gmail.send_email", "prices", "Check the prices."
			r.OutsideSources = []string{"web_fetch"}
		})},
		// Gate.AskPin blocks a member with no prompt, so this case asks for the owner.
		{"AskPin", func(g GateApprover, e *Env) {
			e.Member = false
			_, _ = g.AskPin(ctx, e, PinRequest{Name: "PYPI_TOKEN", Path: "/usr/bin/twine", SHA256: "3f2a91c0",
				Command: "twine upload dist/*", Sources: []string{"web_fetch"}})
		}, with(func(r *reqFields) {
			r.Member, r.Tool, r.OutsideSources = false, "exec_secret_pin", []string{"web_fetch"}
		})},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := &recPrompter{scope: security.ScopeDeny}
			g := GateApprover{Gate: &security.Gate{Mode: "manual", DB: dbtest.Open(t)}, Prompter: p}
			c.run(g, env())
			if len(p.reqs) != 1 {
				t.Fatalf("%s gave %d prompts, want 1", c.name, len(p.reqs))
			}
			if got := fieldsOf(p.reqs[0]); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("%s request fields\n got %+v\nwant %+v", c.name, got, c.want)
			}
		})
	}
	// ACPFloor asks no one. Its request shows in the approval log.
	t.Run("ACPFloor", func(t *testing.T) {
		g := &security.Gate{Mode: "manual", DB: dbtest.Open(t)}
		if _, err := (GateApprover{Gate: g}).ACPFloor(env(), "rm -rf /"); err == nil {
			t.Fatal("the floor must block rm -rf /")
		}
		rows, err := g.ListLog(ctx, "telegram:5:0", false, 15)
		if err != nil || len(rows) != 1 {
			t.Fatalf("%+v %v", rows, err)
		}
		r := rows[0]
		if r.SessionID != "s1" || r.Scope != "telegram:5:0" || r.Kind != "subagent" || r.Tool != "acp" {
			t.Fatalf("%+v", r)
		}
	})
}
