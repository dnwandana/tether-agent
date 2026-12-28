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

func TestInlineSpellings(t *testing.T) {
	for _, cmd := range []string{
		"python3 -c 1", "python3 -u -c 1", "python3 -Bc 1", "python3 -Ic 1", "python3 -X dev -c 1", "python3 -c'print(1)'",
		"python3 -uc'print(1)' a", "python3.12 -c 1", "python3 <<EOF\n1\nEOF", "python3 - <<EOF\n1\nEOF",
		"node -e 1", "node --eval 1", "node --eval=1", "node -p 1", "node --print=1", "node -pe 1", "nodejs -e 1",
		"perl -ne 1 f", "perl -w -e 1", "perl -E 1", "ruby -ne 1 f", "php -r 1", "lua -e 1", "bun -e 1", "deno eval 1",
		"echo 1 | python3", "cat f | python3", "echo id | sh", "echo id | sh -v", "bash <<EOF\nid\nEOF", "bash /dev/stdin",
		"python3 -uX dev -c 1", "ruby -W2e 1", "ruby -Kue 1", "ruby -We 1", "deno run - <<EOF\n1\nEOF", "bun run - <<EOF\n1\nEOF", "echo 1 | deno run -",
		"uv run - <<EOF\n1\nEOF", "echo 1 | uv run -", "uv run python -u -c 1", "uv run --with requests python - <<EOF\n1\nEOF",
	} {
		if !runsInline(ReadCommand(cmd)) {
			t.Errorf("%q: no inline code", cmd)
		}
	}
	for _, cmd := range []string{
		"python3 run.py", "python3 run.py -c x -", "bash build.sh", "bash -e build.sh", "python3 -m json.tool", "python3 -mpytest",
		"python3 -mjson.tool < x.json", "python3 -mjson.tool <<EOF\n1\nEOF", "python3 -mcProfile run.py", "python3 -Wignore run.py",
		"ruby -rdate run.rb", "perl -MEncode run.pl", "python3 -VV", "node --test", "node --version", "php -m", "php -l a.php",
		"ls | xargs bash -n", "echo id | docker exec -i web sh", "source <(kubectl completion bash)", "deno run a.ts", "bun test",
		"perl -wc f.pl", "ruby -wc f.rb", "perl -V:version", "python3 --help-all", "php --modules", "bash /dev/shm/run.sh", "python3 /dev/shm/run.py",
		"bun run <<EOF\n1\nEOF", "uv run a.py", "uv run --with requests a.py", "uv run -m pytest", "uv run python run.py", "uv sync",
		// The reader reads the string of a shell as its own part.
		"bash -c id", "bash -x -c id",
	} {
		if runsInline(ReadCommand(cmd)) {
			t.Errorf("%q: inline code", cmd)
		}
	}
}

func TestRunsInline(t *testing.T) {
	for _, cmd := range []string{
		"echo 1 | python3 -X dev", "echo id | bash -o pipefail", "echo id | sh -v",
	} {
		if !runsInline(ReadCommand(cmd)) {
			t.Errorf("%q: no inline code", cmd)
		}
	}
	for _, cmd := range []string{
		"python3 -mjson.tool < x.json", "python3 -VV", "node --test", "php -m", "ls | xargs bash -n",
	} {
		if runsInline(ReadCommand(cmd)) {
			t.Errorf("%q: inline code", cmd)
		}
	}
}
