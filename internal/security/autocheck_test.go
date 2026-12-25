package security

import (
	"context"
	"slices"
	"testing"
)

func TestAutoRuns(t *testing.T) {
	run := []string{
		"shell_command_via_c_lc_flag",
		"script_execution_via_e_c_flag",
		"script_execution_via_heredoc",
		"chmod_x_followed_by_immediate_execution",
		ScriptPatternID,
	}
	if ScriptPatternID != "execute_code" {
		t.Fatal(ScriptPatternID)
	}
	for _, id := range run {
		if !autoRuns(id) {
			t.Errorf("autoRuns(%q) is false", id)
		}
	}
	// Each of the first four IDs is a rule of the general list. Each other general rule is a
	// check rule.
	found := 0
	for _, list := range [][]Pattern{DangerousPatterns, TetherDangerousPatterns} {
		for _, p := range list {
			if slices.Contains(run, p.ID) {
				found++
				continue
			}
			if autoRuns(p.ID) {
				t.Errorf("autoRuns(%q) is true", p.ID)
			}
		}
	}
	if found != 4 {
		t.Fatalf("%d of the 4 rule IDs are in the rule lists", found)
	}
	for _, id := range []string{"", "recursive_delete", "sql_delete_without_where", "sqlite_client_state_db",
		"protected_path_write_x", CouldNotReadPatternID, "a_rule_of_a_later_change"} {
		if autoRuns(id) {
			t.Errorf("autoRuns(%q) is true", id)
		}
	}
}

// typesChecker keeps the input of its last call.
type typesChecker struct{ in AutoInput }

func (c *typesChecker) Check(_ context.Context, in AutoInput) (allow bool, reason string, ok bool, cause string) {
	c.in = in
	return false, "the owner did not ask for it", true, ""
}

// typesNoticer is a prompter with the optional interface.
type typesNoticer struct {
	alwaysApprove
	got AutoBlock
}

func (n *typesNoticer) NoticeBlock(_ context.Context, b AutoBlock) { n.got = b }

// The new types and fields exist with the names and the types of the design.
func TestAutoTypes(t *testing.T) {
	c := &typesChecker{}
	g := &Gate{
		AutoCheck: c,
		OwnerWords: func(_ context.Context, root string) ([]string, int64, error) {
			return []string{"audit " + root}, 7, nil
		},
	}
	req := ApprovalRequest{SessionID: "child9", RootSessionID: "chat1", ChildGoal: "list the files", Kind: "subagent"}
	words, newest, err := g.OwnerWords(ctx, req.RootSessionID)
	if err != nil || newest != 7 || len(words) != 1 || words[0] != "audit chat1" {
		t.Fatal(words, newest, err)
	}
	in := AutoInput{RootSessionID: req.RootSessionID, OwnerWords: words, Blocked: []string{"rm -rf dist"},
		ChildGoal: req.ChildGoal, Workdir: "/w", Tool: "terminal", Command: "rm -rf build", Rules: []string{"recursive delete"}}
	allow, reason, ok, cause := g.AutoCheck.Check(ctx, in)
	if allow || reason != "the owner did not ask for it" || !ok || cause != "" || c.in.Command != "rm -rf build" {
		t.Fatal(allow, reason, ok, cause, c.in)
	}
	var p Prompter = &typesNoticer{}
	bn, isNoticer := p.(BlockNoticer)
	if !isNoticer {
		t.Fatal("typesNoticer must be a BlockNoticer")
	}
	bn.NoticeBlock(ctx, AutoBlock{Req: req, Reason: reason, Preview: "rm -rf build", Last: true})
	if got := p.(*typesNoticer).got; got.Req.RootSessionID != "chat1" || got.Reason != reason || got.Preview != "rm -rf build" || !got.Last {
		t.Fatalf("%+v", got)
	}
	if _, plain := Prompter(alwaysApprove{}).(BlockNoticer); plain {
		t.Fatal("a plain prompter is not a BlockNoticer")
	}
	if (&Gate{}).AutoCheck != nil || (&Gate{}).OwnerWords != nil {
		t.Fatal("the zero gate has no checker and no owner words function")
	}
}
