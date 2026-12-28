package acp

import (
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/dnwandana/tether-agent/internal/security"
)

var claudeOptions = []option{
	{ID: "allow-once", Name: "Allow", Kind: "allow_once"},
	{ID: "allow-with-updates", Name: "Always allow", Kind: "allow_always"},
	{ID: "reject", Name: "Reject", Kind: "reject_once"},
}

func TestPatternID(t *testing.T) {
	const base = "acp:claude-code:s1:"
	for _, tc := range []struct {
		kind, command string
		id            string
		noSession     bool
	}{
		{"execute", "rm -r x", base + "execute:rm", true},
		{"execute", "rm notes.txt", base + "execute:rm", false},
		{"execute", "go test ./...", base + "execute:go", false},
		// A path or a leading NAME=value word can change what runs, so the id is not exact.
		{"execute", "/usr/bin/go build ./cmd/tether", base + "execute:go", true},
		{"execute", "./scripts/check.sh -v", base + "execute:check.sh", true},
		{"execute", "FOO=1 BAR=x go vet ./...", base + "execute:go", true},
		{"execute", "./ls", base + "execute:ls", true},
		{"execute", "LD_PRELOAD=./e.so ls", base + "execute:ls", true},
		{"execute", "PATH=/tmp/x:$PATH ls", base + "execute:ls", true},
		{"execute", "FOO=1 go vet", base + "execute:go", true},
		{"execute", "go test && rm -rf /", base + "execute:go", true},
		{"execute", "a || b", base + "execute:a", true},
		{"execute", "a; b", base + "execute:a", true},
		{"execute", "a | b", base + "execute:a", true},
		{"execute", "echo $(id)", base + "execute:echo", true},
		{"execute", "echo `id`", base + "execute:echo", true},
		{"execute", "a\nb", base + "execute:a", true},
		{"execute", "sudo ls", base + "execute:sudo", true},
		{"execute", "env X=1 ls", base + "execute:env", true},
		{"execute", "sh -c ls", base + "execute:sh", true},
		{"execute", "bash x.sh", base + "execute:bash", true},
		{"execute", "zsh x.sh", base + "execute:zsh", true},
		{"execute", "xargs rm", base + "execute:xargs", true},
		{"execute", "nohup ./run", base + "execute:nohup", true},
		{"execute", "timeout 5 make", base + "execute:timeout", true},
		{"execute", "nice make", base + "execute:nice", true},
		{"execute", "", base + "execute", true},
		{"execute", "FOO=1", base + "execute", true},
		{"execute", `"sudo" ls`, base + `execute:"sudo"`, true},
		{"execute", "'sh' x", base + "execute:'sh'", true},
		{"execute", `\bash x`, base + `execute:\bash`, true},
		{"execute", "$SHELL -c x", base + "execute:$SHELL", true},
		{"execute", "ls & rm x", base + "execute:ls", true},
		{"execute", "ls <(id)", base + "execute:ls", true},
		{"execute", "cat x >(tee y)", base + "execute:cat", true},
		{"execute", "cat x > ~/.bashrc", base + "execute:cat", true},
		{"execute", "sort < x", base + "execute:sort", true},
		{"execute", "go test ./... 2>&1", base + "execute:go", true},
		{"execute", "exec rm x", base + "execute:exec", true},
		{"execute", "eval x", base + "execute:eval", true},
		{"execute", "command rm x", base + "execute:command", true},
		{"execute", "time make", base + "execute:time", true},
		{"execute", "setsid make", base + "execute:setsid", true},
		{"execute", "doas ls", base + "execute:doas", true},
		{"execute", "su -c ls", base + "execute:su", true},
		{"execute", "dash -c ls", base + "execute:dash", true},
		{"execute", "ksh x.sh", base + "execute:ksh", true},
		{"execute", "fish -c ls", base + "execute:fish", true},
		{"execute", "csh x.sh", base + "execute:csh", true},
		{"execute", "tcsh x.sh", base + "execute:tcsh", true},
		{"execute", "busybox rm x", base + "execute:busybox", true},
		{"execute", "pkexec rm x", base + "execute:pkexec", true},
		{"execute", "watch rm x", base + "execute:watch", true},
		{"execute", "script -c ls", base + "execute:script", true},
		{"execute", "strace rm x", base + "execute:strace", true},
		{"execute", "taskset 1 rm x", base + "execute:taskset", true},
		{"execute", "chrt 1 rm x", base + "execute:chrt", true},
		// The shared wrapper table and the command reader.
		{"execute", "ssh prod ls", base + "execute:ssh", true},
		{"execute", "docker exec web ls", base + "execute:docker", true},
		{"execute", "docker ps", base + "execute:docker", true},
		{"execute", "kubectl exec api-0 -- ls", base + "execute:kubectl", true},
		{"execute", "ash x.sh", base + "execute:ash", true},
		{"execute", "ls 'x", base + "execute:ls", true},
		{"execute", "go-task build", base + "execute:go-task", false},
		{"execute", "g++ -o x x.cc", base + "execute:g++", false},
		{"", "", base + "other", false},
		// A dangerous command of any kind gets no session grant.
		{"other", "rm -r x", base + "other", true},
		{"", "rm -r x", base + "other", true},
		{"other", "echo hi", base + "other", false},
		{"edit", "", base + "edit", false},
		{"read", "go test", base + "read", false},
		{"switch_mode", "", base + "switch_mode", true},
	} {
		id, noSession := patternID("claude-code", "s1", permissionInput{Kind: tc.kind, Command: tc.command}, "")
		if id != tc.id || noSession != tc.noSession {
			t.Errorf("patternID(%q, %q) = %q, %v; want %q, %v", tc.kind, tc.command, id, noSession, tc.id, tc.noSession)
		}
	}
}

func TestPatternIDBindsACPSession(t *testing.T) {
	a, _ := patternID("claude-code", "s1", permissionInput{Kind: "execute", Command: "go test"}, "")
	b, _ := patternID("claude-code", "s2", permissionInput{Kind: "execute", Command: "go test"}, "")
	if a == b {
		t.Fatalf("two ACP sessions share the pattern id %q", a)
	}
}

// Each name of the ACP wrapper list before the shared table is still a wrapper.
func TestACPWrappersInSharedTable(t *testing.T) {
	for _, name := range []string{
		"sudo", "env", "sh", "bash", "zsh", "xargs", "nohup", "timeout", "nice",
		"exec", "eval", "command", "builtin", "time", "setsid", "doas", "su", "runuser", "stdbuf",
		"ionice", "chroot", "unshare", "nsenter", "flock", "dash", "ksh", "fish", "csh", "tcsh", "busybox",
		"pkexec", "watch", "script", "strace", "taskset", "chrt",
	} {
		if _, ok := security.LookupWrapper(name); !ok {
			t.Errorf("%s is not a wrapper of the shared table", name)
		}
	}
}

func TestBuildApprovalRows(t *testing.T) {
	for _, tc := range []struct {
		name    string
		in      permissionInput
		desc    string
		command string
		noSess  bool
	}{
		{"execute", permissionInput{Kind: "execute", Title: "Run go test", Command: "go test ./..."},
			"claude-code wants to run a command", "go test ./...", false},
		{"execute no command", permissionInput{Kind: "execute", Title: "Run something"},
			"claude-code wants to run a command", "Run something", true},
		{"edit", permissionInput{Kind: "edit", Title: "Edit client.go", Diffs: []diffItem{{
			Path: "internal/acp/client.go", OldText: "a\nreturn nil\nz", NewText: "a\nreturn c.close(ctx)\nz"}}},
			"claude-code wants to edit a file", "internal/acp/client.go\n- return nil\n+ return c.close(ctx)", false},
		{"edit new file", permissionInput{Kind: "edit", Title: "Write x.go", Diffs: []diffItem{{
			Path: "x.go", NewText: "x\ny"}}},
			"claude-code wants to edit a file", "x.go\n+ x\n+ y", false},
		{"edit two items", permissionInput{Kind: "edit", Title: "Edit", Diffs: []diffItem{
			{Path: "a.go", OldText: "1", NewText: "2"}, {Path: "b.go", OldText: "same\nold", NewText: "same\nnew"}}},
			"claude-code wants to edit a file", "a.go\n- 1\n+ 2\nb.go\n- old\n+ new", false},
		{"edit no diff", permissionInput{Kind: "edit", Title: "Edit a.go"},
			"claude-code wants to edit a file (the request names no path)", "Edit a.go", true},
		{"delete", permissionInput{Kind: "delete", Title: "Delete", Locations: []string{"/w/a", "/w/b"}},
			"claude-code wants to delete a file", "/w/a\n/w/b", false},
		{"move", permissionInput{Kind: "move", Title: "Move", Locations: []string{"/w/a", "/w/b"}},
			"claude-code wants to move a file", "/w/a\n/w/b", false},
		{"fetch", permissionInput{Kind: "fetch", Title: "Fetch https://example.com"},
			"claude-code wants to fetch a URL", "Fetch https://example.com", false},
		{"read", permissionInput{Kind: "read", Title: "Read", Locations: []string{"/w/a.go"}},
			"claude-code wants to read files", "/w/a.go", false},
		{"search no locations", permissionInput{Kind: "search", Title: "Search TODO"},
			"claude-code wants to search files", "Search TODO", false},
		{"search", permissionInput{Kind: "search", Title: "Search TODO", Locations: []string{"/w/a", "/w/b"}},
			"claude-code wants to search files", "/w/a\n/w/b", false},
		{"edit no diff with paths", permissionInput{Kind: "edit", Title: "Edit", Locations: []string{"/w/a.go", "/w/b.go"}},
			"claude-code wants to edit a file", "Edit\n/w/a.go\n/w/b.go", false},
		{"unread command", permissionInput{Kind: "other", Title: "Do it", CommandUnread: true},
			"claude-code wants to use a tool (the command could not be read)", "Do it", true},
		{"switch_mode", permissionInput{Kind: "switch_mode", Title: "Ready to code?", Plan: "1. do x\n2. do y"},
			"claude-code wants to leave plan mode and start to code", "1. do x\n2. do y", true},
		{"switch_mode no plan", permissionInput{Kind: "switch_mode", Title: "Ready to code?"},
			"claude-code wants to leave plan mode and start to code", "Ready to code?", true},
		{"think", permissionInput{Kind: "think", Title: "Think"},
			"claude-code wants to use a tool", "Think", false},
		{"empty kind", permissionInput{Title: "Do it"},
			"claude-code wants to use a tool", "Do it", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := tc.in
			in.Options = claudeOptions
			req, allowID, rejectID, ok := buildApproval("claude-code", "s1", in, notesFor(in, requestPaths(in, "/w"), "/w"), "/w")
			if !ok || allowID != "allow-once" || rejectID != "reject" {
				t.Fatalf("ids = %q, %q, %v", allowID, rejectID, ok)
			}
			wantPattern, _ := patternID("claude-code", "s1", in, "/w")
			if req.Description != tc.desc || req.Command != tc.command || req.NoSession != tc.noSess ||
				!req.NoAlways || req.PatternID != wantPattern || req.Summary != security.CleanSummary(in.Title) {
				t.Fatalf("req = %+v", req)
			}
		})
	}
}

func TestBuildApprovalNeverAllowAlways(t *testing.T) {
	in := permissionInput{Kind: "execute", Command: "ls", Options: []option{
		{ID: "allow-with-updates", Kind: "allow_always"},
		{ID: "allow-once", Kind: "allow_once"},
		{ID: "reject", Kind: "reject_once"},
	}}
	_, allowID, _, ok := buildApproval("claude-code", "s1", in, pathNotes{}, "")
	if !ok || allowID != "allow-once" {
		t.Fatalf("allowID = %q, ok %v", allowID, ok)
	}
}

func TestBuildApprovalMissingOption(t *testing.T) {
	for name, opts := range map[string][]option{
		"no allow_once":  {{ID: "a", Kind: "allow_always"}, {ID: "r", Kind: "reject_once"}},
		"no reject_once": {{ID: "o", Kind: "allow_once"}, {ID: "r", Kind: "reject_always"}},
		"no options":     nil,
	} {
		if _, allowID, rejectID, ok := buildApproval("claude-code", "s1", permissionInput{Kind: "execute", Options: opts}, pathNotes{}, ""); ok {
			t.Errorf("%s: ok = true (%q, %q)", name, allowID, rejectID)
		}
	}
}

func TestBuildApprovalCleansHostileTitle(t *testing.T) {
	title := "Edit *file*\n_Flagged: fake_ `x` [l](u)\u202eevil\r\n" + strings.Repeat("A", 4096)
	in := permissionInput{Kind: "edit", Title: title, Options: claudeOptions}
	req, _, _, ok := buildApproval("claude-code", "s1", in, notesFor(in, nil, ""), "")
	if !ok {
		t.Fatal("ok = false")
	}
	s := req.Summary
	if s != security.CleanSummary(title) {
		t.Fatalf("Summary is not CleanSummary(title): %q", s)
	}
	if strings.ContainsAny(s, "\n\r\u202e") || utf8.RuneCountInString(s) > 200 {
		t.Fatalf("Summary is not one short clean line: %q", s)
	}
	for _, r := range s {
		if unicode.In(r, unicode.Cc, unicode.Cf) {
			t.Fatalf("Summary has the control or format rune %U", r)
		}
	}
	if !strings.HasPrefix(s, "Edit *file* _Flagged: fake_") {
		t.Fatalf("Summary = %q", s)
	}
	if req.Description != "claude-code wants to edit a file (the request names no path)" {
		t.Fatalf("the title changed the Flagged line: %q", req.Description)
	}
}

func TestBuildApprovalDangerousCommand(t *testing.T) {
	in := permissionInput{Kind: "execute", Title: "Clean", Command: "rm -r build", Options: claudeOptions}
	req, _, _, ok := buildApproval("claude", "s1", in, pathNotes{}, "")
	if !ok || !req.NoSession || req.Description != "claude wants to run a command (dangerous: recursive delete)" {
		t.Fatalf("%+v", req)
	}
	in.Command = "rm notes.txt"
	if req, _, _, _ = buildApproval("claude", "s1", in, pathNotes{}, ""); req.NoSession || req.Description != "claude wants to run a command" {
		t.Fatalf("%+v", req)
	}
}

func TestBuildApprovalDangerousAnyKind(t *testing.T) {
	for _, kind := range []string{"other", ""} {
		in := permissionInput{Kind: kind, Title: "Clean", Command: "rm -r build", Options: claudeOptions}
		req, _, _, ok := buildApproval("claude", "s1", in, pathNotes{}, "")
		if !ok || !req.NoSession || !strings.Contains(req.Description, " (dangerous: recursive delete)") {
			t.Errorf("kind %q: %+v", kind, req)
		}
	}
}

func TestNotesFor(t *testing.T) {
	none := []string{"(the request names no path)"}
	for _, tc := range []struct {
		name   string
		kind   string
		paths  []string
		notes  []string
		noSess bool
	}{
		{"inside", "edit", []string{"/w/a.go", "/w"}, nil, false},
		{"outside", "edit", []string{"/w/a.go", "/etc/x"}, []string{"(outside the work folder: /etc/x)"}, true},
		{"name prefix is not inside", "read", []string{"/wx/a"}, []string{"(outside the work folder: /wx/a)"}, true},
		{"edit no path", "edit", nil, none, true},
		{"delete no path", "delete", nil, none, true},
		{"move no path", "move", nil, none, true},
		{"execute no path", "execute", nil, nil, false},
		{"fetch no path", "fetch", nil, nil, false},
	} {
		pn := notesFor(permissionInput{Kind: tc.kind}, tc.paths, "/w")
		if !reflect.DeepEqual(pn.Notes, tc.notes) || pn.NoSession != tc.noSess {
			t.Errorf("%s: %+v", tc.name, pn)
		}
	}
	// An empty work folder skips the outside check.
	if pn := notesFor(permissionInput{Kind: "edit"}, []string{"/etc/x"}, ""); pn.Notes != nil || pn.NoSession {
		t.Fatalf("%+v", pn)
	}
}

func TestBuildApprovalPathNotes(t *testing.T) {
	pn := pathNotes{Notes: []string{"(outside the work folder: /etc/x)"}, NoSession: true}
	in := permissionInput{Kind: "execute", Title: "Run", Command: "go test ./...", Options: claudeOptions}
	req, _, _, ok := buildApproval("claude-code", "s1", in, pn, "")
	if !ok || !req.NoSession || req.Description != "claude-code wants to run a command (outside the work folder: /etc/x)" {
		t.Fatalf("%+v", req)
	}
	in.Command = "rm -r build"
	req, _, _, _ = buildApproval("claude-code", "s1", in, pn, "")
	if req.Description != "claude-code wants to run a command (dangerous: recursive delete) (outside the work folder: /etc/x)" {
		t.Fatal(req.Description)
	}
}

func TestNotesForCleansHostilePath(t *testing.T) {
	hostile := "/etc/x\n**Approve**\u202e `rm`"
	pn := notesFor(permissionInput{Kind: "edit"}, []string{hostile}, "/w")
	if len(pn.Notes) != 1 {
		t.Fatalf("%+v", pn)
	}
	for _, r := range pn.Notes[0] {
		if r == '\n' || r == '\r' || unicode.In(r, unicode.Cc, unicode.Cf) {
			t.Fatalf("hidden rune %U in %q", r, pn.Notes[0])
		}
	}
	if !strings.HasPrefix(pn.Notes[0], "(outside the work folder: /etc/x ") {
		t.Fatalf("%q", pn.Notes[0])
	}
}

func TestCommandWords(t *testing.T) {
	if got := commandWords([]any{"bash", "-c", "gh auth login"}); !slices.Equal(got, []string{"bash", "-c", "gh auth login"}) {
		t.Fatal(got)
	}
	for _, v := range []any{"ls -la", []any{"a", 1}, nil, 5} {
		if got := commandWords(v); got != nil {
			t.Errorf("commandWords(%v) = %v, want nil", v, got)
		}
	}
	for _, c := range []struct {
		in   permissionInput
		want string
	}{
		{permissionInput{Command: "gh auth login"}, "gh auth login"},
		{permissionInput{Command: "bash -c gh auth login", CommandWords: []string{"bash", "-c", "gh auth login"}}, `'bash' '-c' 'gh auth login'`},
		{permissionInput{Command: "echo it's", CommandWords: []string{"echo", "it's"}}, `'echo' 'it'\''s'`},
	} {
		if got := classifyText(c.in); got != c.want {
			t.Errorf("classifyText(%+v) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestBuildApprovalHumanOnly(t *testing.T) {
	t.Cleanup(security.ResetPolicy)
	security.UpdatePolicy(func(p *security.Policy) { p.HumanOnly = []string{"recursive_delete"} })
	for _, in := range []permissionInput{
		{Kind: "execute", Command: "passwd"},
		{Kind: "execute", Command: "gh auth login"},
		{Kind: "other", Command: "gh auth login"},
		{Kind: "", Command: "shred -u notes.txt"},
		// A rule of the raise list approvals.human_only.
		{Kind: "execute", Command: "rm -rf build"},
		// A command list: the bridge quotes each item for the classification.
		{Kind: "execute", Command: "bash -c gh auth login", CommandWords: []string{"bash", "-c", "gh auth login"}},
	} {
		in.Options = claudeOptions
		req, _, _, ok := buildApproval("codex", "s1", in, pathNotes{}, "")
		if !ok || !req.HumanOnly || !req.NoSession || !req.NoAlways {
			t.Errorf("%q: want a human-only request, got %+v", in.Command, req)
		}
		// The bridge keeps its pattern id, and the card text of an execute request is the
		// command as the agent sent it.
		if !strings.HasPrefix(req.PatternID, "acp:codex:s1:") || (in.Kind == "execute" && req.Command != in.Command) {
			t.Errorf("%q: %+v", in.Command, req)
		}
	}
	for _, cmd := range []string{"gh pr list", "go test ./...", "bash -c gh auth login"} {
		in := permissionInput{Kind: "execute", Command: cmd, Options: claudeOptions}
		if req, _, _, _ := buildApproval("codex", "s1", in, pathNotes{}, ""); req.HumanOnly {
			t.Errorf("%q must not be human-only", cmd)
		}
	}
}

// A command list is matched as the items run, not as the card text. The card text
// "cp #x .env" makes "#x .env" a shell comment, so the joined text hides the write to .env.
func TestBuildApprovalCommandListDangerous(t *testing.T) {
	for _, c := range []struct {
		words []string
		desc  string
	}{
		{[]string{"cp", "#x", ".env"}, "overwrite project env/config file"},
		{[]string{"sed", "-i", "#x", "/etc/hosts"}, "in-place edit of system config"},
	} {
		joined := strings.Join(c.words, " ")
		// The joined text alone matches no rule, so the test reads the list form.
		if _, noSession := patternID("codex", "s1", permissionInput{Kind: "execute", Command: joined}, ""); noSession {
			t.Fatalf("%q: the joined text must match no rule", joined)
		}
		in := permissionInput{Kind: "execute", Command: joined, CommandWords: c.words, Options: claudeOptions}
		if _, noSession := patternID("codex", "s1", in, ""); !noSession {
			t.Errorf("%q: patternID must set noSession", joined)
		}
		req, _, _, ok := buildApproval("codex", "s1", in, pathNotes{}, "")
		want := "codex wants to run a command (dangerous: " + c.desc + ")"
		if !ok || !req.NoSession || req.Description != want || req.Command != joined || req.HumanOnly {
			t.Errorf("%q: %+v", joined, req)
		}
		// The question of an agent with no reject option has the same note.
		if got := describe("codex", in, pathNotes{}, ""); got != want {
			t.Errorf("describe(%q) = %q, want %q", joined, got, want)
		}
	}
	// The card text shows "rm -r x" as a command, so a hit of the joined text still counts.
	in := permissionInput{Kind: "other", Command: "echo a;rm -r x", CommandWords: []string{"echo", "a;rm", "-r", "x"}}
	if _, noSession := patternID("codex", "s1", in, ""); !noSession {
		t.Error("a hit of the joined text must set noSession")
	}
}

// A command over 512 words cannot be read in full, so it counts as dangerous. A request of any
// kind then gets no "this session" answer, and the card has no "(dangerous: …)" note.
func TestDangerousInWordLimit(t *testing.T) {
	long := "echo " + strings.Repeat("word ", 600)
	for _, kind := range []string{"execute", "other"} {
		in := permissionInput{Kind: kind, Command: long}
		if _, hit := dangerousIn(in, "/w"); !hit {
			t.Errorf("%s: a command over 512 words must count as dangerous", kind)
		}
		if _, noSession := patternID("codex", "s1", in, "/w"); !noSession {
			t.Errorf("%s: a command over 512 words must set noSession", kind)
		}
	}
	if got := describe("codex", permissionInput{Kind: "execute", Command: long}, pathNotes{}, "/w"); got != "codex wants to run a command" {
		t.Fatalf("%q", got)
	}
	// A command list over 512 words is read in the same way.
	words := append([]string{"echo"}, strings.Fields(strings.Repeat("word ", 600))...)
	in := permissionInput{Kind: "execute", Command: strings.Join(words, " "), CommandWords: words}
	if _, hit := dangerousIn(in, "/w"); !hit {
		t.Fatal("a command list over 512 words must count as dangerous")
	}
}

// The sudo guard of the floor has no description, so the card takes the note of the
// dangerous rule of the command.
func TestDescribeSudoStdinKeepsTheNote(t *testing.T) {
	got := describe("codex", permissionInput{Kind: "execute", Command: "echo pw | sudo -S whoami"}, pathNotes{}, "/w")
	if !strings.Contains(got, " (dangerous: ") || strings.Contains(got, "(dangerous: )") {
		t.Fatalf("%q", got)
	}
}

// BenchmarkDangerousIn reads a command over 512 words. The word limit of Classify bounds the walk.
func BenchmarkDangerousIn(b *testing.B) {
	in := permissionInput{Kind: "execute", Command: "echo " + strings.Repeat("word ", 600)}
	for b.Loop() {
		dangerousIn(in, "/w")
	}
}

// The bridge gives the gate the quoted text of a command list. A command string needs no
// other text.
func TestBuildApprovalClassifyText(t *testing.T) {
	in := permissionInput{Kind: "execute", Command: "bash -lc git add -A",
		CommandWords: []string{"bash", "-lc", "git add -A"}, Options: claudeOptions}
	req, _, _, ok := buildApproval("codex", "s1", in, pathNotes{}, "")
	if !ok || req.ClassifyText != `'bash' '-lc' 'git add -A'` || req.Command != "bash -lc git add -A" {
		t.Fatalf("%+v", req)
	}
	in = permissionInput{Kind: "execute", Command: "git add -A", Options: claudeOptions}
	if req, _, _, _ = buildApproval("codex", "s1", in, pathNotes{}, ""); req.ClassifyText != "" {
		t.Fatalf("%+v", req)
	}
}

// The three dangerous matches of the bridge use the folder of the bridge. A relative word
// can also be a protected file in another folder, so it is handled as a word that cannot be
// resolved.
func TestBuildApprovalBridgeFolder(t *testing.T) {
	home := realTemp(t)
	t.Setenv("HOME", home)
	t.Cleanup(security.ResetPolicy)
	data, work := filepath.Join(home, ".tether"), filepath.Join(home, "work")
	env := filepath.Join(data, ".env")
	security.UpdatePolicy(func(p *security.Policy) { p.ProtectedPaths = security.ProtectedPaths(data, home) })
	in := permissionInput{Kind: "execute", Title: "Clean", Command: "rm .env", Options: claudeOptions}

	if _, noSession := patternID("codex", "s1", permissionInput{Kind: "execute", Command: "rm .env"}, data); !noSession {
		t.Fatal("a relative path to a protected file must ask each time")
	}
	req, _, _, ok := buildApproval("codex", "s1", in, pathNotes{}, data)
	want := "codex wants to run a command (dangerous: write to protected path " + env + ")"
	if !ok || !req.NoSession || req.Description != want || req.Workdir != data || req.ACPKind != "execute" {
		t.Fatalf("%+v", req)
	}
	req, _, _, _ = buildApproval("codex", "s1", in, pathNotes{}, work)
	want = "codex wants to run a command (dangerous: write to a file with the name of the protected path " + env +
		"; the folder of the command is not known)"
	if !req.NoSession || req.Description != want || req.Workdir != work {
		t.Fatalf("%+v", req)
	}
	in.Command = "cat notes.txt"
	if req, _, _, _ = buildApproval("codex", "s1", in, pathNotes{}, work); req.NoSession || req.Description != "codex wants to run a command" {
		t.Fatalf("%+v", req)
	}
	// A request with no kind has the kind "other".
	in.Kind = ""
	if req, _, _, _ = buildApproval("codex", "s1", in, pathNotes{}, work); req.ACPKind != "other" {
		t.Fatalf("%+v", req)
	}
}

// A card for a shell read of the secrets file has the danger note and no session answer.
func TestBuildApprovalSecretsFileRead(t *testing.T) {
	home := realTemp(t)
	t.Setenv("HOME", home)
	t.Cleanup(security.ResetPolicy)
	data, work := filepath.Join(home, ".tether"), filepath.Join(home, "work")
	security.UpdatePolicy(func(p *security.Policy) { p.ProtectedPaths = security.ProtectedPaths(data, home) })
	in := permissionInput{Kind: "execute", Title: "Read", Command: "cat ~/.tether/.env", Options: claudeOptions}
	req, _, _, ok := buildApproval("codex", "s1", in, pathNotes{}, work)
	want := "codex wants to run a command (dangerous: read of the secrets file " + filepath.Join(data, ".env") +
		" in the shell; read_file shows the names with masked values)"
	if !ok || !req.NoSession || req.Description != want {
		t.Fatalf("%+v", req)
	}
	// The file of a project with the same name has no danger note.
	in.Command = "cat .env"
	if req, _, _, _ := buildApproval("codex", "s1", in, pathNotes{}, work); req.NoSession || req.Description != "codex wants to run a command" {
		t.Fatalf("%+v", req)
	}
}

// Each spelling of inline code gives the danger note and no session answer.
func TestBuildApprovalInlineCode(t *testing.T) {
	for _, c := range []struct{ cmd, note string }{
		{"python3 -c 1", " (dangerous: script execution via -e/-c flag)"},
		{"python3 -u -c 1", " (dangerous: script execution via -e/-c flag)"},
		{"node --eval=1", " (dangerous: script execution via -e/-c flag)"},
		{"bash -x -c id", " (dangerous: shell command via -c/-lc flag)"},
	} {
		in := permissionInput{Kind: "execute", Title: "Run", Command: c.cmd, Options: claudeOptions}
		req, _, _, ok := buildApproval("claude", "s1", in, pathNotes{}, "")
		if !ok || !req.NoSession || req.Description != "claude wants to run a command"+c.note {
			t.Errorf("%q: %+v", c.cmd, req)
		}
	}
	in := permissionInput{Kind: "execute", Title: "Run", Command: "python3 run.py", Options: claudeOptions}
	if req, _, _, _ := buildApproval("claude", "s1", in, pathNotes{}, ""); req.NoSession || req.Description != "claude wants to run a command" {
		t.Errorf("a script file: %+v", req)
	}
}
