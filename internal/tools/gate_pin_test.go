package tools

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/dnwandana/tether-agent/internal/security"
)

var _ Gate = GateApprover{}

func TestGateApproverAskPinBuildsRequest(t *testing.T) {
	p := &recPrompter{scope: security.ScopeOnce}
	g := GateApprover{Gate: &security.Gate{Mode: "manual"}, Prompter: p}
	env := &Env{SessionID: "s1", SessionKey: "telegram:42", Kind: "subagent", RootKind: "chat",
		ModeScope: "telegram:42:0", ChildName: "2/5"}
	r := PinRequest{Name: "PYPI_TOKEN", Path: "/home/user/.local/bin/twine", SHA256: "3f2a91c0",
		Command: "twine upload dist/*", Handles: []string{"TMP_SECRET_1"}, Sources: []string{"web_fetch"}}
	ok, err := g.AskPin(context.Background(), env, r)
	if !ok || err != nil || len(p.reqs) != 1 {
		t.Fatalf("got %v %v %+v", ok, err, p.reqs)
	}
	q := p.reqs[0]
	if q.PinName != r.Name || q.PinPath != r.Path || q.PinHash != r.SHA256 || q.Command != r.Command ||
		!reflect.DeepEqual(q.HandleNames, r.Handles) || !reflect.DeepEqual(q.OutsideSources, r.Sources) ||
		q.SessionID != "s1" || q.Kind != "subagent" || q.RootKind != "chat" || q.ChildName != "2/5" || q.Scope != "telegram:42:0" {
		t.Fatalf("%+v", q)
	}
}

func TestGateApproverAskPinNoGateOrPrompter(t *testing.T) {
	if ok, err := (GateApprover{}).AskPin(context.Background(), &Env{}, PinRequest{Name: "X"}); ok || err == nil {
		t.Fatalf("a nil gate must fail closed: %v %v", ok, err)
	}
	g := GateApprover{Gate: &security.Gate{Mode: "manual"}}
	if ok, err := g.AskPin(context.Background(), &Env{}, PinRequest{Name: "X"}); ok || !errors.Is(err, security.ErrNoPrompter) {
		t.Fatalf("got %v %v", ok, err)
	}
}

func TestGateApproverAskPinCopiesTheInterpreter(t *testing.T) {
	p := &recPrompter{scope: security.ScopeOnce}
	g := GateApprover{Gate: &security.Gate{Mode: "manual"}, Prompter: p}
	r := PinRequest{Name: "PYPI_TOKEN", Path: "/home/user/.local/bin/twine", SHA256: "3f2a91c0",
		InterpPath: "/usr/bin/python3", InterpSHA256: "aa1122bb", Command: "twine upload dist/*"}
	ok, err := g.AskPin(context.Background(), &Env{SessionID: "s1"}, r)
	if !ok || err != nil || len(p.reqs) != 1 {
		t.Fatalf("got %v %v %+v", ok, err, p.reqs)
	}
	q := p.reqs[0]
	if q.PinPath != r.Path || q.PinHash != r.SHA256 || q.PinPath2 != r.InterpPath || q.PinHash2 != r.InterpSHA256 || !q.TapOnly {
		t.Fatalf("%+v", q)
	}
	// A request with one target has no second target.
	r.InterpPath, r.InterpSHA256 = "", ""
	if _, err := g.AskPin(context.Background(), &Env{SessionID: "s1"}, r); err != nil || len(p.reqs) != 2 {
		t.Fatal(err, len(p.reqs))
	}
	if q := p.reqs[1]; q.PinPath2 != "" || q.PinHash2 != "" {
		t.Fatalf("%+v", q)
	}
}

func TestGateApproverAskJobChangeBuildsRequest(t *testing.T) {
	chat := &recPrompter{scope: security.ScopeOnce}
	owner := &recPrompter{scope: security.ScopeOnce}
	g := GateApprover{Gate: &security.Gate{Mode: "manual"}, Prompter: chat, OwnerPrompter: owner}
	env := &Env{SessionID: "s1", SessionKey: "telegram:group:-100", Kind: "chat", ModeScope: "telegram:-100:0"}
	r := JobChangeRequest{Card: security.JobCardScript, Body: "Job: nightly · every 1h · no agent\n\necho hi\n"}
	ok, err := g.AskJobChange(context.Background(), env, r)
	if !ok || err != nil || len(owner.reqs) != 1 || len(chat.reqs) != 0 {
		t.Fatalf("the card goes to the owner: %v %v %+v %+v", ok, err, owner.reqs, chat.reqs)
	}
	q := owner.reqs[0]
	if q.JobCard != security.JobCardScript || q.Command != r.Body || !q.TapOnly || !q.NoSession || !q.NoAlways ||
		q.Description != "schedule a script that runs with no approval" || q.SessionID != "s1" || q.Scope != "telegram:-100:0" {
		t.Fatalf("%+v", q)
	}
	// A deny is no error.
	owner.scope = security.ScopeDeny
	if ok, err := g.AskJobChange(context.Background(), env, r); ok || err != nil {
		t.Fatalf("got %v %v", ok, err)
	}
	// A member turn gets no card.
	member := &Env{SessionID: "s2", Member: true}
	if ok, err := g.AskJobChange(context.Background(), member, r); ok || err != nil || len(owner.reqs) != 2 {
		t.Fatalf("got %v %v %d", ok, err, len(owner.reqs))
	}
}

func TestGateApproverAskJobChangeNoGateOrPrompter(t *testing.T) {
	r := JobChangeRequest{Card: security.JobCardDraft, Body: "Job: nightly · every 1h"}
	if ok, err := (GateApprover{}).AskJobChange(context.Background(), &Env{}, r); ok || err == nil {
		t.Fatalf("a nil gate must fail closed: %v %v", ok, err)
	}
	g := GateApprover{Gate: &security.Gate{Mode: "manual"}}
	if ok, err := g.AskJobChange(context.Background(), &Env{}, r); ok || !errors.Is(err, security.ErrNoPrompter) {
		t.Fatalf("got %v %v", ok, err)
	}
	if (&Env{}).OwnerForm {
		t.Fatal("the zero value of OwnerForm is false")
	}
}
