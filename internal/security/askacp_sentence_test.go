package security

import (
	"strings"
	"testing"
)

func TestAskACPSessionSentence(t *testing.T) {
	for _, c := range []struct{ pattern, kind, workdir, want string }{
		{"acp:claude-code:a1:edit", "edit", "/home/u/proj", "Session permits each later file edit of claude-code in proj."},
		{"acp:claude-code:a1:delete", "delete", "/home/u/proj", "Session permits each later file delete of claude-code in proj."},
		{"acp:claude-code:a1:move", "move", "/home/u/proj", "Session permits each later file move of claude-code in proj."},
		{"acp:claude-code:a1:read", "read", "/home/u/proj", "Session permits each later file read of claude-code in proj."},
		{"acp:claude-code:a1:edit", "edit", "", "Session permits each later file edit of claude-code."},
		{"acp:codex:a1:search", "search", "/home/u/proj", "Session permits each later file search of codex in proj."},
		{"acp:codex:a1:search", "search", "", "Session permits each later file search of codex."},
		{"acp:codex:a1:execute:go", "execute", "/home/u/proj", "Session permits each later go command of codex."},
		{"acp:codex:a1:fetch", "fetch", "/home/u/proj", "Session permits each later request of this kind of codex."},
		{"acp:codex:a1:other", "other", "", "Session permits each later request of this kind of codex."},
	} {
		g := newGate(t, "manual", "deny")
		p := &countingPrompter{answer: ScopeOnce}
		req := acpReq(c.pattern)
		req.ACPKind, req.Workdir, req.Tool = c.kind, c.workdir, "acp:"+strings.Split(c.pattern, ":")[1]
		req.Description = "the agent wants to do a thing"
		if _, err := g.AskACP(ctx, req, p); err != nil || p.n != 1 {
			t.Fatal(c.pattern, err, p.n)
		}
		if want := "the agent wants to do a thing. " + c.want; p.last.Description != want {
			t.Errorf("%s %q:\ngot  %q\nwant %q", c.pattern, c.workdir, p.last.Description, want)
		}
	}
}

func TestAskACPNoSessionSentence(t *testing.T) {
	const desc = "claude-code wants to run a command"
	ask := func(g *Gate, change func(*ApprovalRequest)) string {
		t.Helper()
		p := &countingPrompter{answer: ScopeOnce}
		req := acpReq("acp:claude-code:a1:execute:go")
		req.ACPKind, req.Workdir, req.Tool = "execute", "/home/u/proj", "acp:claude-code"
		change(&req)
		if _, err := g.AskACP(ctx, req, p); err != nil || p.n != 1 {
			t.Fatal(err, p.n)
		}
		return p.last.Description
	}
	if got := ask(newGate(t, "manual", "deny"), func(r *ApprovalRequest) { r.NoSession = true }); got != desc {
		t.Errorf("a request with no session answer: %q", got)
	}
	if got := ask(newGate(t, "manual", "deny"), func(r *ApprovalRequest) { r.Member = true }); got != desc {
		t.Errorf("a member request: %q", got)
	}
	off := newGate(t, "manual", "deny")
	off.setGrantsOff("test")
	if got := ask(off, func(*ApprovalRequest) {}); got != desc {
		t.Errorf("grants off: %q", got)
	}
	// A human-only request and a staged step have no session answer.
	if got := ask(newGate(t, "manual", "deny"), func(r *ApprovalRequest) {
		r.Command, r.HumanOnly = "gh auth login", true
	}); strings.Contains(got, "Session permits") {
		t.Errorf("a human-only request: %q", got)
	}
	if got := ask(newGate(t, "manual", "deny"), func(r *ApprovalRequest) { r.StagedCredentials = []string{".env"} }); strings.Contains(got, "Session permits") {
		t.Errorf("a staged step: %q", got)
	}
	// The folder name is one clean line.
	if got := ask(newGate(t, "manual", "deny"), func(r *ApprovalRequest) {
		r.PatternID, r.ACPKind, r.Workdir = "acp:claude-code:a1:edit", "edit", "/home/u/pro\nj"
	}); got != desc+". Session permits each later file edit of claude-code in pro j." {
		t.Errorf("%q", got)
	}
}
