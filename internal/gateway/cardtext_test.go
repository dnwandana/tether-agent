package gateway

import (
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/security"
)

func TestCardResultHeader(t *testing.T) {
	for _, c := range []struct {
		r    CardResult
		want string
	}{
		{CardResult{Kind: "approval", Scope: "once"}, "✅ Approval allowed · once"},
		{CardResult{Kind: "script", Scope: "once"}, "✅ Script allowed"},
		{CardResult{Kind: "script", Scope: "session"}, "✅ Script allowed"},
		{CardResult{Kind: "script", Scope: "deny"}, "❌ Script denied"},
		{CardResult{Kind: "script", Scope: "timeout", Wait: 10 * time.Minute}, "⌛ Script denied · no answer in 10 min"},
		{CardResult{Kind: "script", Scope: "timeout"}, "⌛ Script denied · no answer"},
		{CardResult{Kind: "draft", Scope: "once"}, "✅ Change allowed"},
		{CardResult{Kind: "draft", Scope: "deny"}, "❌ Change denied"},
		{CardResult{Kind: "draft", Scope: "timeout", Wait: 45 * time.Second}, "⌛ Change denied · no answer in 45 s"},
		{CardResult{Kind: "draft", Scope: "timeout"}, "⌛ Change denied · no answer"},
		{CardResult{Kind: "script", Scope: "once", Stopped: true}, "⏹ No answer · the turn stopped"},
		{CardResult{Kind: "draft", Scope: "deny", Stopped: true}, "⏹ No answer · the turn stopped"},
		{CardResult{Kind: "approval", Scope: "session"}, "✅ Approval allowed · this session"},
		{CardResult{Kind: "approval", Scope: "always"}, "✅ Approval allowed · always"},
		{CardResult{Kind: "send", Scope: "once"}, "✅ Approval allowed · once"},
		{CardResult{Kind: "send", Scope: "redacted"}, "✅ Sent redacted"},
		{CardResult{Kind: "approval", Scope: "deny"}, "❌ Approval denied"},
		{CardResult{Kind: "approval", Scope: "unknown"}, "❌ Approval denied"},
		{CardResult{Kind: "approval", Scope: "timeout", Wait: 10 * time.Minute}, "⌛ Approval denied · no answer in 10 min"},
		{CardResult{Kind: "approval", Scope: "timeout"}, "⌛ Approval denied · no answer"},
		{CardResult{Kind: "approval", Scope: "timeout", Wait: 45 * time.Second}, "⌛ Approval denied · no answer in 45 s"},
		{CardResult{Kind: "pin", Scope: "once"}, "✅ Program allowed"},
		{CardResult{Kind: "pin", Scope: "session"}, "✅ Program allowed"},
		{CardResult{Kind: "pin", Scope: "deny"}, "❌ Program denied"},
		{CardResult{Kind: "pin", Scope: "timeout", Wait: 10 * time.Minute}, "⌛ Program denied · no answer in 10 min"},
		{CardResult{Kind: "pin", Scope: "timeout"}, "⌛ Program denied · no answer"},
		{CardResult{Kind: "approval", Scope: "deny", Stopped: true}, "⏹ No answer · the turn stopped"},
		{CardResult{Kind: "pin", Scope: "timeout", Wait: 10 * time.Minute, Stopped: true}, "⏹ No answer · the turn stopped"},
		{CardResult{Kind: "send", Scope: "once", Stopped: true}, "⏹ No answer · the turn stopped"},
	} {
		if got := CardResultHeader(c.r); got != c.want {
			t.Errorf("%+v: got %q, want %q", c.r, got, c.want)
		}
	}
}

func TestCardKind(t *testing.T) {
	for _, c := range []struct {
		req  security.ApprovalRequest
		want string
	}{
		{security.ApprovalRequest{Command: "rm -rf build/"}, "approval"},
		{security.ApprovalRequest{PinName: "PYPI_TOKEN", PinPath: "/home/user/.local/bin/twine"}, "pin"},
		// A printed-credential request has no pin name. It keeps the approval kind.
		{security.ApprovalRequest{HandleNames: []string{"TMP_SECRET_1"}, TapOnly: true}, "approval"},
		{security.ApprovalRequest{JobCard: security.JobCardScript}, "script"},
		{security.ApprovalRequest{JobCard: security.JobCardDraft}, "draft"},
		{security.ApprovalRequest{JobCard: "other"}, "approval"},
	} {
		if got := CardKind(c.req); got != c.want {
			t.Errorf("%+v: got %q, want %q", c.req, got, c.want)
		}
	}
}

func TestCardKindOfATargetCard(t *testing.T) {
	req := security.ApprovalRequest{JobCard: security.JobCardTarget}
	if got := CardKind(req); got != "draft" {
		t.Fatalf("got %q", got)
	}
	for scope, want := range map[string]string{"once": "✅ Change allowed", "deny": "❌ Change denied"} {
		if got := CardResultHeader(CardResult{Kind: CardKind(req), Scope: scope}); got != want {
			t.Errorf("%s: got %q, want %q", scope, got, want)
		}
	}
}
