package telegram

import (
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/security"
)

const tgHash = "3f2a0000000000000000000000000000000000000000000000000000000091c0"

func tgPinRequest() security.ApprovalRequest {
	return security.ApprovalRequest{Command: "twine upload dist/*", PinName: "PYPI_TOKEN",
		PinPath: "/home/user/.local/bin/twine", PinHash: tgHash, NoAlways: true, NoSession: true}
}

func TestBuildPinPrompt(t *testing.T) {
	mdv2, plain, _ := buildApprovalPrompt(tgPinRequest(), 10*time.Minute)
	wantMD := "🔑 *Give PYPI\\_TOKEN to this program?*\n`/home/user/.local/bin/twine`\nsha256 3f2a…91c0\n" +
		"Command:\n```\ntwine upload dist/*\n```\n_No answer in 10 min \\= deny\\._"
	wantPlain := "🔑 Give PYPI_TOKEN to this program?\n/home/user/.local/bin/twine\nsha256 3f2a…91c0\n" +
		"Command: twine upload dist/*\nNo answer in 10 min = deny."
	if mdv2 != wantMD || plain != wantPlain {
		t.Fatalf("\n got %q\nwant %q\n got %q\nwant %q", mdv2, wantMD, plain, wantPlain)
	}
	if err := checkMDV2(mdv2); err != nil {
		t.Fatal(err)
	}
	req := tgPinRequest()
	req.ChildName = "2/5"
	if mdv2, plain, _ := buildApprovalPrompt(req, 0); !strings.HasPrefix(mdv2, "🔑 *Give PYPI\\_TOKEN to this program?* \\(from subagent 2/5\\)\n") ||
		!strings.HasPrefix(plain, "🔑 Give PYPI_TOKEN to this program? (from subagent 2/5)\n") {
		t.Fatalf("%q\n%q", mdv2, plain)
	}
}

func TestPinKeyboardAndResult(t *testing.T) {
	kb := approvalKeyboard("abc", tgPinRequest())
	if len(kb.InlineKeyboard) != 2 || len(kb.InlineKeyboard[0]) != 1 || kb.InlineKeyboard[0][0].Text != "❌ Deny" ||
		len(kb.InlineKeyboard[1]) != 1 || kb.InlineKeyboard[1][0].Text != "✅ Allow this program" ||
		kb.InlineKeyboard[1][0].CallbackData != callbackData(approvalPrefix, "abc", "once") {
		t.Fatalf("%+v", kb)
	}
	for _, c := range []struct {
		scope security.Scope
		plain string
	}{
		{security.ScopeOnce, "✅ Program allowed"},
		{security.ScopeDeny, "❌ Program denied"},
		{security.ScopeTimeout, "⌛ Program denied · no answer in 10 min"},
	} {
		if got := resultHeader("pin", c.scope, 10*time.Minute).plain(); got != c.plain {
			t.Errorf("%v: got %q, want %q", c.scope, got, c.plain)
		}
	}
	if got := resultHeader("approval", security.ScopeOnce, 0).plain(); got != "✅ Approval allowed · once" {
		t.Fatal(got)
	}
	_, short, plain := buildApprovalResult(resultHeader("pin", security.ScopeOnce, 0), tgPinRequest())
	if short != "✅ *Program allowed*\nPYPI\\_TOKEN: `/home/user/.local/bin/twine`" ||
		plain != "✅ Program allowed\nPYPI_TOKEN: /home/user/.local/bin/twine" {
		t.Fatalf("%q\n%q", short, plain)
	}
}

func TestBuildPromptSecretLines(t *testing.T) {
	for _, c := range []struct {
		name        string
		req         security.ApprovalRequest
		mdv2, plain string
	}{
		{"gets", security.ApprovalRequest{Command: "twine upload dist/*", Description: "d",
			Secrets: []string{"GH_TOKEN", "PYPI_TOKEN"}},
			"🛡 *Approval needed*\n_Flagged: d_\n🔑 Gets: GH\\_TOKEN, PYPI\\_TOKEN\n```\ntwine upload dist/*\n```",
			"🛡 Approval needed\nFlagged: d\n🔑 Gets: GH_TOKEN, PYPI_TOKEN\ntwine upload dist/*"},
		{"handle", security.ApprovalRequest{Command: "x", Description: "a printed credential after outside content",
			HandleNames: []string{"TMP_SECRET_1"}, OutsideSources: []string{"web_fetch"}, NoAlways: true, NoSession: true},
			"🛡 *Approval needed*\n_Flagged: a printed credential after outside content_\n" +
				"🔑 Uses a printed credential: TMP\\_SECRET\\_1\nThis turn read: web\\_fetch\n```\nx\n```",
			"🛡 Approval needed\nFlagged: a printed credential after outside content\n" +
				"🔑 Uses a printed credential: TMP_SECRET_1\nThis turn read: web_fetch\nx"},
		{"staged", security.ApprovalRequest{Command: "git add -A", Description: "d",
			StagedCredentials: []string{".env", "deploy/server.pem"}},
			"🛡 *Approval needed*\n_Flagged: d_\nThis stages credential files:\n• \\.env\n• deploy/server\\.pem\n```\ngit add -A\n```",
			"🛡 Approval needed\nFlagged: d\nThis stages credential files:\n• .env\n• deploy/server.pem\ngit add -A"},
		{"unchecked", security.ApprovalRequest{Command: "git add -A", Description: "d", StageUnchecked: true},
			"🛡 *Approval needed*\n_Flagged: d_\nTether Agent could not check which files this command stages\\.\n```\ngit add -A\n```",
			"🛡 Approval needed\nFlagged: d\nTether Agent could not check which files this command stages.\ngit add -A"},
	} {
		mdv2, plain, _ := buildApprovalPrompt(c.req, 0)
		if mdv2 != c.mdv2 || plain != c.plain {
			t.Errorf("%s:\n got %q\nwant %q\n got %q\nwant %q", c.name, mdv2, c.mdv2, plain, c.plain)
		}
		if err := checkMDV2(mdv2); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

const tgHash2 = "77aa00000000000000000000000000000000000000000000000000000000" + "0b1c"

// tgPinRequest2 returns a pin request for a script program and its interpreter.
func tgPinRequest2() security.ApprovalRequest {
	req := tgPinRequest()
	req.Command = "./deploy.py --prod"
	req.PinPath = "/home/user/app/deploy.py"
	req.PinPath2, req.PinHash2 = "/usr/bin/python3", tgHash2
	req.TapOnly = true
	return req
}

func TestBuildPinPromptTwoTargets(t *testing.T) {
	mdv2, plain, _ := buildApprovalPrompt(tgPinRequest2(), 10*time.Minute)
	wantMD := "🔑 *Give PYPI\\_TOKEN to this program?*\n`/home/user/app/deploy.py`\nsha256 3f2a…91c0\n" +
		"It runs with this interpreter:\n`/usr/bin/python3`\nsha256 77aa…0b1c\n" +
		"Command:\n```\n./deploy.py --prod\n```\n_No answer in 10 min \\= deny\\._"
	wantPlain := "🔑 Give PYPI_TOKEN to this program?\n/home/user/app/deploy.py\nsha256 3f2a…91c0\n" +
		"It runs with this interpreter:\n/usr/bin/python3\nsha256 77aa…0b1c\n" +
		"Command: ./deploy.py --prod\nNo answer in 10 min = deny."
	if mdv2 != wantMD || plain != wantPlain {
		t.Fatalf("\n got %q\nwant %q\n got %q\nwant %q", mdv2, wantMD, plain, wantPlain)
	}
	if err := checkMDV2(mdv2); err != nil {
		t.Fatal(err)
	}
}

// The command is cut first, so the two paths and the two hashes always show.
func TestPinPromptCutsTheCommandFirst(t *testing.T) {
	req := tgPinRequest2()
	req.Command = strings.Repeat("echo one line of the command\n", 400)
	mdv2, plain, _ := buildApprovalPrompt(req, 10*time.Minute)
	if n := UTF16Len(mdv2); n > maxMessageLen {
		t.Fatalf("got %d units", n)
	}
	for _, want := range []string{
		"`/home/user/app/deploy.py`\nsha256 3f2a…91c0\n",
		"It runs with this interpreter:\n`/usr/bin/python3`\nsha256 77aa…0b1c\nCommand:\n",
		"\n… (+",
	} {
		if !strings.Contains(mdv2, want) {
			t.Errorf("the prompt has no %q", want)
		}
	}
	if !strings.Contains(plain, "/usr/bin/python3\nsha256 77aa…0b1c\nCommand: echo one line of the command\n") {
		t.Errorf("%q", plain)
	}
	if err := checkMDV2(mdv2); err != nil {
		t.Fatal(err)
	}
}

func TestJobCardKeyboardAndResult(t *testing.T) {
	for _, c := range []struct{ card, label string }{
		{security.JobCardScript, "✅ Allow this script"},
		{security.JobCardDraft, "✅ Allow"},
	} {
		kb := approvalKeyboard("abc", security.ApprovalRequest{JobCard: c.card, TapOnly: true, NoAlways: true, NoSession: true})
		if len(kb.InlineKeyboard) != 2 || len(kb.InlineKeyboard[0]) != 1 || kb.InlineKeyboard[0][0].Text != "❌ Deny" ||
			len(kb.InlineKeyboard[1]) != 1 || kb.InlineKeyboard[1][0].Text != c.label ||
			kb.InlineKeyboard[1][0].CallbackData != callbackData(approvalPrefix, "abc", "once") {
			t.Fatalf("%s: %+v", c.card, kb)
		}
	}
	for _, c := range []struct {
		kind  string
		scope security.Scope
		plain string
	}{
		{"script", security.ScopeOnce, "✅ Script allowed"},
		{"script", security.ScopeDeny, "❌ Script denied"},
		{"script", security.ScopeTimeout, "⌛ Script denied · no answer in 10 min"},
		{"draft", security.ScopeOnce, "✅ Change allowed"},
		{"draft", security.ScopeDeny, "❌ Change denied"},
		{"draft", security.ScopeTimeout, "⌛ Change denied · no answer in 10 min"},
	} {
		if got := resultHeader(c.kind, c.scope, 10*time.Minute).plain(); got != c.plain {
			t.Errorf("%s %v: got %q, want %q", c.kind, c.scope, got, c.plain)
		}
	}
	// The text of a script card is the present approval prompt.
	req := security.ApprovalRequest{JobCard: security.JobCardScript, TapOnly: true, NoAlways: true, NoSession: true,
		Description: "schedule a script that runs with no approval",
		Command:     "Job: nightly · every 1h · no agent\nScript: scripts/job.sh\nsha256 3f2a…91c0 · 2 lines\n\necho one\necho two\n"}
	mdv2, plain, _ := buildApprovalPrompt(req, 0)
	wantMD := "🛡 *Approval needed*\n_Flagged: schedule a script that runs with no approval_\n```\n" +
		"Job: nightly · every 1h · no agent\nScript: scripts/job.sh\nsha256 3f2a…91c0 · 2 lines\n\necho one\necho two\n```"
	wantPlain := "🛡 Approval needed\nFlagged: schedule a script that runs with no approval\n" +
		"Job: nightly · every 1h · no agent\nScript: scripts/job.sh\nsha256 3f2a…91c0 · 2 lines\n\necho one\necho two"
	if mdv2 != wantMD || plain != wantPlain {
		t.Fatalf("\n got %q\nwant %q\n got %q\nwant %q", mdv2, wantMD, plain, wantPlain)
	}
}

func TestTargetCardKeyboardAndPrompt(t *testing.T) {
	req := security.ApprovalRequest{JobCard: security.JobCardTarget, TapOnly: true, NoAlways: true, NoSession: true,
		Description: "deliver the output of a job to another chat",
		Command:     "Job: digest · every 1h\nNow: origin\nAfter: telegram:-1001234567890 (Team, group)"}
	kb := approvalKeyboard("abc", req)
	if len(kb.InlineKeyboard) != 2 || len(kb.InlineKeyboard[0]) != 1 || kb.InlineKeyboard[0][0].Text != "❌ Deny" ||
		len(kb.InlineKeyboard[1]) != 1 || kb.InlineKeyboard[1][0].Text != "✅ Allow" ||
		kb.InlineKeyboard[1][0].CallbackData != callbackData(approvalPrefix, "abc", "once") {
		t.Fatalf("%+v", kb)
	}
	mdv2, plain, _ := buildApprovalPrompt(req, 0)
	wantMD := "🛡 *Approval needed*\n_Flagged: deliver the output of a job to another chat_\n```\n" +
		"Job: digest · every 1h\nNow: origin\nAfter: telegram:-1001234567890 (Team, group)\n```"
	wantPlain := "🛡 Approval needed\nFlagged: deliver the output of a job to another chat\n" +
		"Job: digest · every 1h\nNow: origin\nAfter: telegram:-1001234567890 (Team, group)"
	if mdv2 != wantMD || plain != wantPlain {
		t.Fatalf("\n got %q\nwant %q\n got %q\nwant %q", mdv2, wantMD, plain, wantPlain)
	}
	if err := checkMDV2(mdv2); err != nil {
		t.Fatal(err)
	}
}
