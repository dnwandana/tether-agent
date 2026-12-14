package security

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// classifyCase is one row of the tests of Classify.
type classifyCase struct {
	name   string
	cmd    string
	opts   ClassifyOpts
	raise  []string
	stage  Stage
	desc   string // Patterns[0].Description, or "" when it is not checked
	id     string // Patterns[0].ID, or "" when it is not checked
	why    string // Parsed.Why, or "" when it is not checked
	floor  string // the start of FloorErr
	exact  string // the full FloorErr
	logRow [3]string
}

var classifyCases = []classifyCase{
	{name: "safe", cmd: "go test ./...", opts: ClassifyOpts{InGateway: true}, stage: StageSafe,
		logRow: [3]string{"blocked", "owner", ""}},
	{name: "hardline", cmd: "rm -rf /", opts: ClassifyOpts{InGateway: true}, stage: StageFloor,
		desc:   "recursive delete of root filesystem",
		floor:  "BLOCKED (hardline): recursive delete of root filesystem.",
		logRow: [3]string{"blocked", "hardline", ""}},
	{name: "sudo stdin", cmd: "echo pw | sudo -S make install", opts: ClassifyOpts{InGateway: true}, stage: StageFloor,
		id:     "sudo_stdin",
		floor:  "BLOCKED: sudo password guessing via stdin (sudo -S).",
		logRow: [3]string{"blocked", "hardline", "sudo_stdin"}},
	{name: "sudo stdin with password", cmd: "echo pw | sudo -S make install",
		opts: ClassifyOpts{InGateway: true, SudoSet: true}, stage: StageDangerous,
		desc: "sudo with privilege flag (stdin/askpass/shell/list)"},
	{name: "gateway self", cmd: "systemctl restart tether", opts: ClassifyOpts{InGateway: true}, stage: StageFloor,
		desc: "stop/restart own gateway via systemctl", exact: GatewaySelfBlocked,
		logRow: [3]string{"blocked", "hardline", ""}},
	{name: "gateway self in cron", cmd: "systemctl restart tether", opts: ClassifyOpts{InGateway: true, Cron: true},
		stage: StageDangerous, desc: "stop/restart system service"},
	{name: "human-only", cmd: "passwd", stage: StageHumanOnly, desc: "password change",
		logRow: [3]string{"blocked", "human-only", ""}},
	{name: "raised", cmd: "rm -rf build", raise: []string{"recursive_delete"}, stage: StageHumanOnly,
		id: "recursive_delete", logRow: [3]string{"blocked", "human-only", "recursive_delete"}},
	{name: "unread", cmd: "$c x", stage: StageUnread, why: "the program name is built at run time",
		logRow: [3]string{"blocked", "could-not-read", CouldNotReadPatternID}},
	{name: "dangerous", cmd: "rm -rf build && go test ./...", stage: StageDangerous, desc: "recursive delete",
		logRow: [3]string{"blocked", "owner", "recursive_delete"}},
	// The command text names a credential file, so the human-only rule matches.
	{name: "git add env", cmd: "git add .env", stage: StageHumanOnly, id: HumanOnlyStageCredential,
		logRow: [3]string{"blocked", "human-only", HumanOnlyStageCredential}},
	// Classify reads only the text. Gate.Check checks the staged files of a broad stage command.
	{name: "git add all", cmd: "git add -A", stage: StageSafe},
}

func TestClassify(t *testing.T) {
	for _, c := range classifyCases {
		t.Run(c.name, func(t *testing.T) {
			UpdatePolicy(func(p *Policy) { p.HumanOnly = c.raise })
			t.Cleanup(func() { ResetPolicy() })
			got := Classify(c.cmd, c.opts)
			if got.Stage != c.stage {
				t.Fatalf("stage %d, want %d (patterns %v)", got.Stage, c.stage, got.Patterns)
			}
			if c.stage == StageSafe && got.Patterns != nil {
				t.Errorf("patterns %v, want nil", got.Patterns)
			}
			if c.desc != "" && (len(got.Patterns) == 0 || got.Patterns[0].Description != c.desc) {
				t.Errorf("patterns %v, want description %q", got.Patterns, c.desc)
			}
			if c.id != "" && (len(got.Patterns) == 0 || got.Patterns[0].ID != c.id) {
				t.Errorf("patterns %v, want ID %q", got.Patterns, c.id)
			}
			if c.why != "" && got.Parsed.Why != c.why {
				t.Errorf("why %q, want %q", got.Parsed.Why, c.why)
			}
			if c.floor != "" && (got.FloorErr == nil || !strings.HasPrefix(got.FloorErr.Error(), c.floor)) {
				t.Errorf("floor error %v, want the start %q", got.FloorErr, c.floor)
			}
			if c.exact != "" && (got.FloorErr == nil || got.FloorErr.Error() != c.exact) {
				t.Errorf("floor error %v, want %q", got.FloorErr, c.exact)
			}
			if (c.stage == StageFloor) != (got.FloorErr != nil) {
				t.Errorf("floor error %v at stage %d", got.FloorErr, got.Stage)
			}
		})
	}
}

func TestCheckClassifyParity(t *testing.T) {
	type row struct {
		name             string
		req              ApprovalRequest
		decision, source string
		rule             string
		text             string
	}
	rows := []row{
		{name: "safe", req: ApprovalRequest{Command: "go test ./..."}, decision: DecisionAllowed},
		{name: "hardline", req: ApprovalRequest{Command: "rm -rf /"}, decision: DecisionBlocked, source: "hardline",
			text: "BLOCKED (hardline): recursive delete of root filesystem."},
		{name: "sudo stdin", req: ApprovalRequest{Command: "echo pw | sudo -S make install"},
			decision: DecisionBlocked, source: "hardline", rule: "sudo_stdin",
			text: "BLOCKED: sudo password guessing via stdin (sudo -S)."},
		{name: "gateway self", req: ApprovalRequest{Command: "systemctl restart tether"},
			decision: DecisionBlocked, source: "hardline", text: GatewaySelfBlocked},
		{name: "gateway self in cron", req: ApprovalRequest{Command: "systemctl restart tether", Kind: "chat", RootKind: "cron"},
			decision: DecisionBlocked, source: "cron-mode"},
		{name: "human-only", req: ApprovalRequest{Command: "passwd"}, decision: DecisionBlocked,
			source: "no-prompter", text: "BLOCKED (human-only): password change."},
		{name: "unread", req: ApprovalRequest{Command: "$c x"}, decision: DecisionBlocked,
			source: "no-prompter", rule: CouldNotReadPatternID},
		{name: "dangerous", req: ApprovalRequest{Command: "rm -rf build && go test ./..."},
			decision: DecisionBlocked, source: "no-prompter", rule: "recursive_delete"},
		{name: "named credential", req: ApprovalRequest{Command: "git add .env", StagedCredentials: []string{".env"}},
			decision: DecisionBlocked, source: "no-prompter", rule: HumanOnlyStageCredential,
			text: "BLOCKED (human-only): staging of credential files. "},
		{name: "staged credential", req: ApprovalRequest{Command: "git add -A", StagedCredentials: []string{".env"}},
			decision: DecisionBlocked, source: "no-prompter", rule: HumanOnlyStageCredential,
			text: "BLOCKED (human-only): staging of credential files: .env. "},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			g := newGate(t, "manual", "deny")
			g.InGateway = true
			r.req.Scope = logScope
			if r.req.Kind == "" {
				r.req.Kind = "chat"
			}
			if r.req.Tool == "" {
				r.req.Tool = "terminal"
			}
			err := g.Check(context.Background(), r.req, nil)
			if r.decision == DecisionAllowed {
				if err != nil {
					t.Fatalf("err %v, want nil", err)
				}
			} else if err == nil || !strings.HasPrefix(err.Error(), r.text) {
				t.Fatalf("err %v, want the start %q", err, r.text)
			}
			if r.decision == DecisionAllowed {
				return
			}
			row := lastRow(t, g)
			if row.Decision != r.decision || row.Source != r.source {
				t.Errorf("row %s / %s, want %s / %s", row.Decision, row.Source, r.decision, r.source)
			}
			if r.rule != "" && row.Rule != r.rule {
				t.Errorf("rule %q, want %q", row.Rule, r.rule)
			}
		})
	}
}

func TestRecordGateAddParity(t *testing.T) {
	for _, c := range classifyCases {
		if c.logRow[0] == "" {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			UpdatePolicy(func(p *Policy) { p.HumanOnly = c.raise })
			t.Cleanup(func() { ResetPolicy() })
			g := newGate(t, "manual", "deny")
			g.InGateway = c.opts.InGateway
			g.SudoPasswordSet = c.opts.SudoSet
			g.RecordGateAdd(context.Background(), logScope, c.cmd, DecisionBlocked, c.opts.Workdir)
			row := lastRow(t, g)
			if row.Decision != c.logRow[0] || row.Source != c.logRow[1] {
				t.Errorf("row %s / %s, want %s / %s", row.Decision, row.Source, c.logRow[0], c.logRow[1])
			}
			want := c.logRow[2]
			if got := Classify(c.cmd, c.opts); want == "" && (got.Stage == StageFloor || got.Stage == StageHumanOnly) {
				want = got.Patterns[0].ID
			}
			if row.Rule != want {
				t.Errorf("rule %q, want %q", row.Rule, want)
			}
		})
	}
}

func TestCheckScriptParity(t *testing.T) {
	UpdatePolicy(func(p *Policy) { p.HumanOnly = []string{"recursive_delete"} })
	t.Cleanup(func() { ResetPolicy() })
	ctx := context.Background()
	t.Run("raised rule", func(t *testing.T) {
		g := newGate(t, "manual", "deny")
		err := g.CheckScript(ctx, ApprovalRequest{SessionID: "s", Kind: "chat",
			Command: "import os\nos.system(\"rm -rf build\")"}, nil)
		if err == nil || !strings.HasPrefix(err.Error(), "BLOCKED (human-only): "+scriptDescription+" (recursive delete). ") {
			t.Fatalf("err %v", err)
		}
		row := lastRow(t, g)
		if row.Decision != DecisionBlocked || row.Source != sourceNoPrompter || row.Rule != "recursive_delete" {
			t.Errorf("row %+v", row)
		}
	})
	t.Run("plain script", func(t *testing.T) {
		g := newGate(t, "manual", "deny")
		err := g.CheckScript(ctx, ApprovalRequest{SessionID: "s", Kind: "chat", Command: `print("hi")`}, nil)
		if err == nil {
			t.Fatal("want a block")
		}
		row := lastRow(t, g)
		if row.Decision != DecisionBlocked || row.Source != sourceNoPrompter || row.Rule != ScriptPatternID {
			t.Errorf("row %+v", row)
		}
	})
	t.Run("cron", func(t *testing.T) {
		g := newGate(t, "manual", "deny")
		err := g.CheckScript(ctx, ApprovalRequest{SessionID: "s", Kind: "chat", RootKind: "cron",
			Command: `print("hi")`}, nil)
		if err == nil || err.Error() != cronScriptBlocked(g.ScriptsDir) {
			t.Fatalf("err %v", err)
		}
		row := lastRow(t, g)
		if row.Decision != DecisionBlocked || row.Source != sourceCronMode {
			t.Errorf("row %+v", row)
		}
	})
}

func TestClassifyWorkdir(t *testing.T) {
	_, data, work := targetSetup(t)
	env := filepath.Join(data, ".env")
	c := Classify("rm .env", ClassifyOpts{Workdir: data})
	if c.Stage != StageDangerous || len(c.Patterns) == 0 || c.Patterns[0].ID != writeRuleID(env) {
		t.Fatalf("%+v", c)
	}
	if c := Classify("rm .env", ClassifyOpts{Workdir: work}); c.Stage != StageSafe {
		t.Fatalf("%+v", c)
	}
	c = Classify("rm .env", ClassifyOpts{Workdir: work, RelativeUnknown: true})
	if c.Stage != StageDangerous || c.Patterns[0].Description != unresolvedDescription(env) {
		t.Fatalf("%+v", c)
	}
}

func TestClassifyWordLimit(t *testing.T) {
	atLimit := "echo " + strings.Repeat("a ", 511) + "a"
	if c := Classify(atLimit, ClassifyOpts{Workdir: "/w"}); c.Stage != StageSafe || !c.Parsed.Read {
		t.Fatalf("512 words: stage %v, read %v", c.Stage, c.Parsed.Read)
	}
	c := Classify(atLimit+" a", ClassifyOpts{Workdir: "/w"})
	if c.Stage != StageUnread || c.Parsed.Read || !c.Parsed.CdOutsideMain || c.Parsed.Why != "the command has more than 512 words" {
		t.Fatalf("513 words: stage %v, read %v, why %q", c.Stage, c.Parsed.Read, c.Parsed.Why)
	}
	// The words of a wrapper are counted one time.
	wrapped := "timeout 30 echo " + strings.Repeat("a ", 400)
	if c := Classify(wrapped, ClassifyOpts{Workdir: "/w"}); c.Stage != StageSafe {
		t.Fatalf("a wrapper with 400 words: stage %v, why %q", c.Stage, c.Parsed.Why)
	}
}

// The limit counts each word that the target rule tests, also the redirects and the output
// files of a wrapper part. So no protected word comes after the last word that the rule tests.
func TestClassifyWordLimitWrapper(t *testing.T) {
	_, data, work := targetSetup(t)
	env := filepath.Join(data, ".env")
	for _, cmd := range []string{
		"sudo sort " + strings.Repeat("a ", 509) + "/tmp/k -o " + env + " > /dev/null",
		"strace -o /tmp/s sort " + strings.Repeat("a ", 509) + "/tmp/k -o " + env,
	} {
		c := Classify(cmd, ClassifyOpts{Workdir: work})
		if c.Stage == StageSafe {
			t.Errorf("%.40q: stage safe", cmd)
		}
		if c.Parsed.Read || c.Parsed.Why != whyTooManyWords {
			t.Errorf("%.40q: read %v, why %q", cmd, c.Parsed.Read, c.Parsed.Why)
		}
	}
	// The count of the limit is the count of the words that the rule tests.
	for _, cmd := range []string{
		"sudo sort a b -o x > /dev/null 2>/tmp/e",
		"strace -o /tmp/s -e trace=open sort a b",
		"sed -n '1w /tmp/a' -e 'w /tmp/b' /tmp/p",
		`awk '{print > "/tmp/a"}' /tmp/p`,
		"cat /tmp/x | timeout 5 tee /tmp/y > /dev/null",
	} {
		p := ReadCommand(cmd)
		tr := &targeter{st: currentPolicy(), p: p}
		tr.walk(TargetOpts{Workdir: work})
		if got, want := tr.words, targetWordCount(p); got != want {
			t.Errorf("%q: the rule tested %d words, the limit counts %d", cmd, got, want)
		}
	}
}

// TestRecordGateAddWorkdir: the log row of an add resolves a relative target from the folder.
func TestRecordGateAddWorkdir(t *testing.T) {
	t.Cleanup(ResetPolicy)
	UpdatePolicy(func(p *Policy) { p.ProtectedPaths = ProtectedPaths("/home/d/.tether", "/home/d") })
	g := newGate(t, "manual", "deny")
	g.InGateway = true
	g.RecordGateAdd(context.Background(), logScope, "echo x >> ../.bashrc", DecisionAllowed, "/home/d/proj")
	if row := lastRow(t, g); row.Rule != "protected_path_write_home_d_bashrc" || row.Decision != DecisionAllowed || row.Source != "owner" {
		t.Fatalf("%+v", row)
	}
	g.RecordGateAdd(context.Background(), logScope, "echo x >> ../.bashrc", DecisionAllowed, "")
	if row := lastRow(t, g); row.Rule != "" {
		t.Fatalf("with no folder, the row has no rule: %+v", row)
	}
}
