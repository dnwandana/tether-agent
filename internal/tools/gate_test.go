package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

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
