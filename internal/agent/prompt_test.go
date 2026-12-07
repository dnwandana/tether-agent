package agent

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func containsAny(notes []string, sub string) bool {
	for _, n := range notes {
		if strings.Contains(n, sub) {
			return true
		}
	}
	return false
}

func TestToolNoteTodoOnlyWhenVisible(t *testing.T) {
	n := DefaultToolNotes(map[string]bool{"todo_list": true})
	if len(n) != 1 || n[0] != "Track multi-step work with todo_list." {
		t.Fatal(n)
	}
	n = DefaultToolNotes(map[string]bool{"terminal": true, "web_fetch": true, "browser_navigate": true, "todo_list": true})
	if len(n) != 4 || n[3] != noteTodo {
		t.Fatal("the todo note comes after the other notes:", n)
	}
	if containsAny(DefaultToolNotes(map[string]bool{"terminal": true}), "todo_list") {
		t.Fatal("no todo_list → no todo note")
	}
}

func TestToolNoteCodeOnlyWhenVisible(t *testing.T) {
	want := "Use execute_code when 3 or more related tool calls need logic between them: a loop, " +
		"a filter of large output, or independent calls that can run in parallel. Use a direct call " +
		"for one call, for a result that you must read in full, and for anything that needs the user. " +
		"Print only the fields that you need."
	if noteCode != want {
		t.Fatalf("%q", noteCode)
	}
	n := DefaultToolNotes(map[string]bool{"execute_code": true})
	if len(n) != 1 || n[0] != want {
		t.Fatal(n)
	}
	n = DefaultToolNotes(map[string]bool{"terminal": true, "web_fetch": true, "browser_navigate": true,
		"todo_list": true, "execute_code": true})
	if len(n) != 5 || n[3] != noteTodo || n[4] != noteCode {
		t.Fatal("the code note comes after the other notes:", n)
	}
	if containsAny(DefaultToolNotes(map[string]bool{"terminal": true, "todo_list": true}), "execute_code") {
		t.Fatal("no execute_code → no code note")
	}
}

func TestSectionOrderAndEmptySectionsOmitted(t *testing.T) {
	s := BuildSystemPrompt(PromptInput{Base: "BASE", Memory: "m1", SkillsIndex: []SkillLine{{"deploy", "Deploy steps. Use when deploying."}},
		Now: time.Date(2026, 10, 27, 9, 14, 0, 0, time.FixedZone("+07", 7*3600)), WorkDir: "/w", Channel: "cli"})
	iBase, iMem, iSk, iCtx := strings.Index(s, "BASE"), strings.Index(s, "## MEMORY\n"), strings.Index(s, "## SKILLS"), strings.Index(s, "## CONTEXT")
	if !(iBase == 0 && iBase < iMem && iMem < iSk && iSk < iCtx) {
		t.Fatal(s)
	}
	if strings.Contains(s, "## USER PROFILE") || strings.Contains(s, "## TOOL NOTES") || strings.Contains(s, "## MEMORY TOPICS") {
		t.Fatal("empty sections omitted")
	}
	if !strings.Contains(s, "- deploy: Deploy steps. Use when deploying.") || !strings.Contains(s, "2026-10-27 09:14 +07") {
		t.Fatal(s)
	}
	if !strings.Contains(s, "/w") || !strings.Contains(s, "cli") {
		t.Fatal(s)
	}
}

func TestAllSectionsInOrder(t *testing.T) {
	s := BuildSystemPrompt(PromptInput{Base: "BASE", Rules: "r1", Memory: "m1", Profile: "p1", SkillsIndex: []SkillLine{{"a", "b"}},
		ToolNotes: []string{"note one"}, NoteTopics: []string{"rpc"}, Now: time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC), TZ: "Asia/Jakarta",
		WorkDir: "/w", Channel: "telegram", ChatInfo: "group \"Ops\", topic 7"})
	order := []string{"BASE", "## OWNER RULES\nr1", "## MEMORY\nm1", "## USER PROFILE\np1", "## MEMORY TOPICS\nNotes: rpc", "## SKILLS", "## TOOL NOTES\n- note one", "## CONTEXT"}
	last := -1
	for _, h := range order {
		i := strings.Index(s, h)
		if i <= last {
			t.Fatalf("%q out of order:\n%s", h, s)
		}
		last = i
	}
	for _, want := range []string{"Asia/Jakarta", "group \"Ops\", topic 7", "telegram"} {
		if !strings.Contains(s, want) {
			t.Fatal(want, s)
		}
	}
}

func TestOwnerRulesFirst(t *testing.T) {
	s := BuildSystemPrompt(PromptInput{Base: "BASE", Rules: "Never send a file unless the owner asks.",
		Memory: "m1", Profile: "p1", Now: time.Unix(0, 0).UTC()})
	if !strings.Contains(s, "BASE\n\n## OWNER RULES\nNever send a file unless the owner asks.\n\n## MEMORY\nm1\n\n## USER PROFILE\np1") {
		t.Fatal(s)
	}
	if strings.Contains(BuildSystemPrompt(PromptInput{Base: "BASE", Rules: " \n"}), "## OWNER RULES") {
		t.Fatal("an empty rules part has no header")
	}
}

func TestPromptDeterministic(t *testing.T) {
	in := PromptInput{Base: "B", SkillsIndex: []SkillLine{{"z", "1"}, {"a", "2"}}, ToolNotes: []string{"n"}, NoteTopics: []string{"rpc", "inbox-user"}, Now: time.Unix(0, 0).UTC()}
	first := BuildSystemPrompt(in)
	for range 3 {
		if BuildSystemPrompt(in) != first {
			t.Fatal("the prompt must be the same for the same input")
		}
	}
}

func TestBlankMemoryOmitted(t *testing.T) {
	if s := BuildSystemPrompt(PromptInput{Base: "B", Memory: "  \n", Now: time.Unix(0, 0)}); strings.Contains(s, "## MEMORY\n") {
		t.Fatal(s)
	}
}

func TestDescriptionCap1024(t *testing.T) {
	s := BuildSystemPrompt(PromptInput{Base: "B", SkillsIndex: []SkillLine{{"long", strings.Repeat("é", 2000)}}, Now: time.Unix(0, 0)})
	line := ""
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(l, "- long: ") {
			line = l
		}
	}
	if got := len([]rune(strings.TrimPrefix(line, "- long: "))); got != 1024 {
		t.Fatal(got)
	}
}

func TestDescriptionOnOneLine(t *testing.T) {
	s := BuildSystemPrompt(PromptInput{Base: "B", SkillsIndex: []SkillLine{{"x", "line1\nline2"}}, Now: time.Unix(0, 0)})
	if !strings.Contains(s, "- x: line1 line2") {
		t.Fatal(s)
	}
}

func TestToolNotesMentionCurlWhenTerminalVisible(t *testing.T) {
	n := DefaultToolNotes(map[string]bool{"terminal": true})
	if !containsAny(n, "curl") {
		t.Fatal(n)
	}
	if len(DefaultToolNotes(map[string]bool{})) != 0 {
		t.Fatal("no terminal → no curl note")
	}
	n = DefaultToolNotes(map[string]bool{"web_fetch": true, "browser_navigate": true})
	if len(n) != 2 || !containsAny(n, "pdftotext") || !containsAny(n, "browser tools") {
		t.Fatal(n)
	}
}

func TestBasePromptEmbedded(t *testing.T) {
	b := BasePrompt()
	if len(b) < 200 {
		t.Fatal()
	}
	for _, want := range []string{"Tether Agent", "MEDIA:", "skill_view", "memory", "The MEMORY TOPICS section lists your memory notes."} {
		if !strings.Contains(b, want) {
			t.Fatal(want)
		}
	}
}

func TestMemoryTopicsSection(t *testing.T) {
	now := time.Unix(0, 0).UTC()
	if s := BuildSystemPrompt(PromptInput{Base: "B", Memory: "m1", Now: now}); strings.Contains(s, "## MEMORY TOPICS") {
		t.Fatal("no topics, so no section:", s)
	}
	s := BuildSystemPrompt(PromptInput{Base: "B", NoteTopics: []string{"inbox-user", "inbox-memory", "rpc"}, Now: now})
	want := "## MEMORY TOPICS\nNotes: inbox-user, inbox-memory, rpc\nFind facts with memory action search. Open a note with memory action read."
	if !strings.Contains(s, want) {
		t.Fatal(s)
	}
	if strings.Contains(s, "## MEMORY\n") {
		t.Fatal("an empty Memory has no MEMORY section:", s)
	}
}

func TestMemoryTopicsKeepInputOrder(t *testing.T) {
	s := BuildSystemPrompt(PromptInput{Base: "B", NoteTopics: []string{"zeta", "alpha"}, Now: time.Unix(0, 0)})
	if !strings.Contains(s, "\nNotes: zeta, alpha\n") {
		t.Fatal("BuildSystemPrompt must not sort:", s)
	}
}

func TestMemoryTopicsCap40(t *testing.T) {
	var names []string
	for i := range 45 {
		names = append(names, fmt.Sprintf("t%02d", i))
	}
	s := BuildSystemPrompt(PromptInput{Base: "B", NoteTopics: names, Now: time.Unix(0, 0)})
	if !strings.Contains(s, "\nNotes: "+strings.Join(names[:40], ", ")+", and 5 more\n") {
		t.Fatal(s)
	}
	s = BuildSystemPrompt(PromptInput{Base: "B", NoteTopics: names[:40], Now: time.Unix(0, 0)})
	if !strings.Contains(s, "\nNotes: "+strings.Join(names[:40], ", ")+"\n") {
		t.Fatal("40 names have no more text:", s)
	}
}

func TestMemoryTopicsCapFromInput(t *testing.T) {
	var names []string
	for i := range 45 {
		names = append(names, fmt.Sprintf("t%02d", i))
	}
	s := BuildSystemPrompt(PromptInput{Base: "B", NoteTopics: names, MaxTopics: 10, Now: time.Unix(0, 0)})
	if !strings.Contains(s, "\nNotes: "+strings.Join(names[:10], ", ")+", and 35 more\n") {
		t.Fatal(s)
	}
}

func TestBasePromptOwnerRules(t *testing.T) {
	b := BasePrompt()
	for _, want := range []string{"OWNER RULES", "target `rule`", "`quote`", "`until`",
		"waits for your user", "The MEMORY TOPICS section lists your memory notes."} {
		if !strings.Contains(b, want) {
			t.Error("missing", want)
		}
	}
}

func TestSystemStable(t *testing.T) {
	if contextHeader != "\n\n## CONTEXT\n" {
		t.Fatalf("contextHeader = %q", contextHeader)
	}
	built := BuildSystemPrompt(PromptInput{Base: "B", Memory: "m1", Now: time.Unix(0, 0).UTC()})
	cases := []struct {
		name, system string
		want         int
	}{
		{"normal prompt", "BASE\n\n## CONTEXT\n- Date and time: x", 4},
		{"memory text with the same header", "BASE\n\n## MEMORY\nx\n\n## CONTEXT\nfake\n\n## CONTEXT\n- Date and time: x",
			len("BASE\n\n## MEMORY\nx\n\n## CONTEXT\nfake")},
		{"built prompt", built, len("B\n\n## MEMORY\nm1")},
		{"delegate child prompt", ChildSystemPrompt("fix the build", "the repo is at /srv/app", ""), 0},
		{"no system prompt", "", 0},
		{"CONTEXT with no separator", "## CONTEXT\n- Date and time: x", 0},
	}
	for _, c := range cases {
		if got := systemStable(c.system); got != c.want {
			t.Errorf("%s: systemStable = %d, want %d", c.name, got, c.want)
		}
	}
	if !strings.HasPrefix(built[systemStable(built):], contextHeader) {
		t.Fatalf("the CONTEXT section must start with contextHeader: %q", built)
	}
}

func TestRoundRequestSetsSystemStable(t *testing.T) {
	fp := scripted(toolCalls(tc("c1", "echo", `{"s":"x"}`)), text("done"))
	a, sess := newAgent(t, fp, echoTool{})
	sys := "BASE\n\n## CONTEXT\n- Date and time: x"
	if _, err := a.RunTurn(ctx, Turn{Session: sess, UserText: "go", Toolsets: all(), System: sys, Sink: &recSink{}}); err != nil {
		t.Fatal(err)
	}
	if len(fp.requests) != 2 {
		t.Fatalf("want 2 rounds, got %d requests", len(fp.requests))
	}
	for i, r := range fp.requests {
		if r.SystemStable != 4 {
			t.Fatalf("request %d: SystemStable = %d, want 4", i, r.SystemStable)
		}
	}
	// A delegate child prompt has no "## CONTEXT" section.
	fp.script = []step{text("child done")}
	if r := a.RunChild(ctx, ChildSpec{Goal: "x", Context: "the repo is at /srv/app", ParentSession: sess, ParentToolsets: all()}); r.Status != "ok" {
		t.Fatalf("%+v", r)
	}
	if last := fp.requests[len(fp.requests)-1]; last.System == "" || last.SystemStable != 0 {
		t.Fatalf("child request: SystemStable = %d, system %q", last.SystemStable, last.System)
	}
}

func TestContextSectionLabels(t *testing.T) {
	at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.FixedZone("WIB", 7*3600))
	s := BuildSystemPrompt(PromptInput{Base: "B", Now: at})
	if !strings.HasSuffix(s, contextHeader+"- Session start: 2026-11-01 09:00 +07") || strings.Contains(s, "Date and time") {
		t.Fatalf("%q", s)
	}
	s = BuildSystemPrompt(PromptInput{Base: "B", Now: at, Compacted: true})
	if !strings.HasSuffix(s, contextHeader+"- Last compaction: 2026-11-01 09:00 +07") {
		t.Fatalf("%q", s)
	}
}

func TestCapRunesCutsWithNoMark(t *testing.T) {
	if capRunes("ééé", 2) != "éé" || capRunes("abc", 3) != "abc" || capRunes("abcd", 3) != "abc" {
		t.Fatal(capRunes("ééé", 2), capRunes("abcd", 3))
	}
}
